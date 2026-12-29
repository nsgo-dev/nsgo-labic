package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Postgres struct {
	pool *pgxpool.Pool
}

func OpenPostgres(ctx context.Context, dsn string) (*Postgres, error) {
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return nil, err
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	return &Postgres{pool: pool}, nil
}

func (p *Postgres) Ping(ctx context.Context) error { return p.pool.Ping(ctx) }

// Migrate applies the embedded schema files.
func (p *Postgres) Migrate(ctx context.Context) error { return Migrate(ctx, p.pool) }

// Schema reads which migrations the database has. It changes nothing.
func (p *Postgres) Schema(ctx context.Context) (Schema, error) { return readSchema(ctx, p.pool) }

// Encrypted reports whether the connection uses TLS or stays on this computer.
func (p *Postgres) Encrypted(ctx context.Context) (bool, error) {
	encrypted := false
	err := p.pool.QueryRow(ctx, `select ssl or inet_server_addr() is null from pg_stat_ssl where pid = pg_backend_pid()`).Scan(&encrypted)
	return encrypted, err
}

func (p *Postgres) Close() { p.pool.Close() }

func (p *Postgres) UpsertUser(ctx context.Context, githubID int64, login, name, avatarURL string) (User, error) {
	var u User
	err := p.pool.QueryRow(ctx, `
		insert into users (github_id, login, name, avatar_url)
		values ($1, $2, $3, $4)
		on conflict (github_id) do update
		set login = excluded.login, name = excluded.name, avatar_url = excluded.avatar_url
		returning id, github_id, login, name, avatar_url, created_at`,
		githubID, login, name, avatarURL).
		Scan(&u.ID, &u.GitHubID, &u.Login, &u.Name, &u.AvatarURL, &u.CreatedAt)
	return u, err
}

func (p *Postgres) SetGitHubCreatedAt(ctx context.Context, userID int64, at time.Time) error {
	_, err := p.pool.Exec(ctx, `update users set github_created_at = $2 where id = $1`, userID, at)
	return err
}

func (p *Postgres) UserByID(ctx context.Context, id int64) (User, error) {
	var u User
	err := p.pool.QueryRow(ctx, `
		select id, github_id, login, name, avatar_url, created_at, github_created_at from users where id = $1`, id).
		Scan(&u.ID, &u.GitHubID, &u.Login, &u.Name, &u.AvatarURL, &u.CreatedAt, &u.GitHubCreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, ErrNotFound
	}
	return u, err
}

func (p *Postgres) CreateSession(ctx context.Context, userID int64, tokenHash string, expiresAt time.Time) (Session, error) {
	var s Session
	err := p.pool.QueryRow(ctx, `
		insert into sessions (user_id, token_hash, expires_at)
		values ($1, $2, $3)
		returning id, user_id, token_hash, expires_at, created_at`,
		userID, tokenHash, expiresAt).
		Scan(&s.ID, &s.UserID, &s.TokenHash, &s.ExpiresAt, &s.CreatedAt)
	return s, err
}

func (p *Postgres) SessionByHash(ctx context.Context, tokenHash string) (Session, error) {
	var s Session
	err := p.pool.QueryRow(ctx, `
		select id, user_id, token_hash, expires_at, created_at
		from sessions where token_hash = $1`, tokenHash).
		Scan(&s.ID, &s.UserID, &s.TokenHash, &s.ExpiresAt, &s.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Session{}, ErrNotFound
	}
	return s, err
}

func (p *Postgres) DeleteSession(ctx context.Context, tokenHash string) error {
	_, err := p.pool.Exec(ctx, `delete from sessions where token_hash = $1`, tokenHash)
	return err
}

func (p *Postgres) DeleteExpiredSessions(ctx context.Context, now time.Time) error {
	_, err := p.pool.Exec(ctx, `delete from sessions where expires_at <= $1`, now)
	return err
}

func (p *Postgres) UpsertInstallation(ctx context.Context, userID, githubID int64, accountLogin string) (Installation, error) {
	var i Installation
	err := p.pool.QueryRow(ctx, `
		insert into installations (user_id, github_id, account_login)
		values ($1, $2, $3)
		on conflict (github_id) do update
		set user_id = excluded.user_id, account_login = excluded.account_login
		returning id, user_id, github_id, account_login, created_at`,
		userID, githubID, accountLogin).
		Scan(&i.ID, &i.UserID, &i.GitHubID, &i.AccountLogin, &i.CreatedAt)
	return i, err
}

func (p *Postgres) InstallationsByUser(ctx context.Context, userID int64) ([]Installation, error) {
	rows, err := p.pool.Query(ctx, `
		select id, user_id, github_id, account_login, created_at
		from installations where user_id = $1 order by id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Installation{}
	for rows.Next() {
		var i Installation
		if err := rows.Scan(&i.ID, &i.UserID, &i.GitHubID, &i.AccountLogin, &i.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, i)
	}
	return out, rows.Err()
}

func (p *Postgres) ReplaceRepositories(ctx context.Context, installationID int64, repos []Repository) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	active := map[int64]bool{}
	rows, err := tx.Query(ctx, `select github_id, active from repositories where installation_id = $1`, installationID)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id int64
		var on bool
		if err := rows.Scan(&id, &on); err != nil {
			rows.Close()
			return err
		}
		active[id] = on
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	if _, err := tx.Exec(ctx, `delete from repositories where installation_id = $1`, installationID); err != nil {
		return err
	}
	for _, repo := range repos {
		on, known := active[repo.GitHubID]
		if !known {
			on = true
		}
		if _, err := tx.Exec(ctx, `
			insert into repositories (installation_id, github_id, full_name, private, active)
			values ($1, $2, $3, $4, $5)
			on conflict (github_id) do update
			set installation_id = excluded.installation_id,
			    full_name = excluded.full_name,
			    private = excluded.private,
			    active = excluded.active`,
			installationID, repo.GitHubID, repo.FullName, repo.Private, on); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func (p *Postgres) RepositoriesByUser(ctx context.Context, userID int64) ([]Repository, error) {
	rows, err := p.pool.Query(ctx, `
		select r.id, r.installation_id, r.github_id, r.full_name, r.private, r.active
		from repositories r
		join installations i on i.id = r.installation_id
		where i.user_id = $1
		order by r.full_name`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Repository{}
	for rows.Next() {
		var r Repository
		if err := rows.Scan(&r.ID, &r.InstallationID, &r.GitHubID, &r.FullName, &r.Private, &r.Active); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (p *Postgres) RepositoryByGitHubID(ctx context.Context, userID, githubID int64) (Repository, error) {
	var r Repository
	err := p.pool.QueryRow(ctx, `
		select r.id, r.installation_id, r.github_id, r.full_name, r.private, r.active
		from repositories r
		join installations i on i.id = r.installation_id
		where i.user_id = $1 and r.github_id = $2`, userID, githubID).
		Scan(&r.ID, &r.InstallationID, &r.GitHubID, &r.FullName, &r.Private, &r.Active)
	if errors.Is(err, pgx.ErrNoRows) {
		return Repository{}, ErrNotFound
	}
	return r, err
}

func (p *Postgres) SetRepositoryActive(ctx context.Context, userID, githubID int64, active bool) (Repository, error) {
	var r Repository
	err := p.pool.QueryRow(ctx, `
		update repositories r set active = $3
		from installations i
		where i.id = r.installation_id and i.user_id = $1 and r.github_id = $2
		returning r.id, r.installation_id, r.github_id, r.full_name, r.private, r.active`,
		userID, githubID, active).
		Scan(&r.ID, &r.InstallationID, &r.GitHubID, &r.FullName, &r.Private, &r.Active)
	if errors.Is(err, pgx.ErrNoRows) {
		return Repository{}, ErrNotFound
	}
	return r, err
}

func (p *Postgres) SaveGitHubToken(ctx context.Context, userID int64, ciphertext []byte) error {
	_, err := p.pool.Exec(ctx, `update users set github_token_ciphertext = $2 where id = $1`, userID, ciphertext)
	return err
}

func (p *Postgres) GitHubToken(ctx context.Context, userID int64) ([]byte, error) {
	var ciphertext []byte
	err := p.pool.QueryRow(ctx, `select github_token_ciphertext from users where id = $1`, userID).Scan(&ciphertext)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if len(ciphertext) == 0 {
		return nil, ErrNotFound
	}
	return ciphertext, nil
}

func (p *Postgres) AddAudit(ctx context.Context, userID int64, action, subject string) error {
	_, err := p.pool.Exec(ctx,
		`insert into audit_events (user_id, action, subject) values ($1, $2, $3)`, userID, action, subject)
	return err
}

func (p *Postgres) AuditByUser(ctx context.Context, userID int64, limit int) ([]AuditEvent, error) {
	rows, err := p.pool.Query(ctx, `
		select id, user_id, action, subject, created_at
		from audit_events where user_id = $1 order by id desc limit $2`, userID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AuditEvent{}
	for rows.Next() {
		var e AuditEvent
		if err := rows.Scan(&e.ID, &e.UserID, &e.Action, &e.Subject, &e.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
