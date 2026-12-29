package store

import (
	"context"
	"embed"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/*.sql
var migrations embed.FS

// Schema compares a database with the migrations of this program.
type Schema struct {
	// Pending migrations are not applied yet.
	Pending []string
	// Unknown migrations were applied by a newer program.
	Unknown []string
}

func (s Schema) known() error {
	if len(s.Unknown) > 0 {
		return fmt.Errorf("the database schema is newer than this program (%s): run the version that made it, or a later one", strings.Join(s.Unknown, ", "))
	}
	return nil
}

// Current returns an error unless the schema is exactly what this program needs.
func (s Schema) Current() error {
	if err := s.known(); err != nil {
		return err
	}
	if len(s.Pending) > 0 {
		return fmt.Errorf("the database schema is older than this program (%d migrations pending): use the version of the running control plane, or stop it and run the migrate command", len(s.Pending))
	}
	return nil
}

func migrationNames() ([]string, error) {
	// ReadDir sorts by name.
	entries, err := migrations.ReadDir("migrations")
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names, nil
}

func readSchema(ctx context.Context, pool *pgxpool.Pool) (Schema, error) {
	names, err := migrationNames()
	if err != nil {
		return Schema{}, err
	}
	exists := false
	if err := pool.QueryRow(ctx, `select to_regclass('schema_migrations') is not null`).Scan(&exists); err != nil {
		return Schema{}, err
	}
	applied := []string{}
	if exists {
		rows, err := pool.Query(ctx, `select version from schema_migrations order by version`)
		if err != nil {
			return Schema{}, err
		}
		if applied, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
			return Schema{}, err
		}
	}
	return compareSchema(names, applied), nil
}

func compareSchema(names, applied []string) Schema {
	schema := Schema{}
	for _, name := range names {
		if !slices.Contains(applied, name) {
			schema.Pending = append(schema.Pending, name)
		}
	}
	for _, name := range applied {
		if !slices.Contains(names, name) {
			schema.Unknown = append(schema.Unknown, name)
		}
	}
	return schema
}

// Migrate applies the embedded SQL files in name order. Each file runs once, inside its own transaction, so repeated runs are safe. It refuses a schema that a newer program made.
func Migrate(ctx context.Context, pool *pgxpool.Pool) error {
	if _, err := pool.Exec(ctx, `
		create table if not exists schema_migrations (
			version text primary key,
			applied_at timestamptz not null default now()
		)`); err != nil {
		return fmt.Errorf("create schema_migrations: %w", err)
	}

	// The lock is session-scoped, so hold one connection for it while the
	// migration statements run on the pool.
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("acquire migration lock connection: %w", err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, `select pg_advisory_lock(727001)`); err != nil {
		return fmt.Errorf("lock migrations: %w", err)
	}
	defer conn.Exec(ctx, `select pg_advisory_unlock(727001)`)

	schema, err := readSchema(ctx, pool)
	if err != nil {
		return err
	}
	if err := schema.known(); err != nil {
		return err
	}
	for _, name := range schema.Pending {
		body, err := migrations.ReadFile("migrations/" + name)
		if err != nil {
			return err
		}
		tx, err := pool.Begin(ctx)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, string(body)); err != nil {
			tx.Rollback(ctx)
			return fmt.Errorf("apply %s: %w", name, err)
		}
		if _, err := tx.Exec(ctx, `insert into schema_migrations (version) values ($1)`, name); err != nil {
			tx.Rollback(ctx)
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			return err
		}
	}
	return nil
}
