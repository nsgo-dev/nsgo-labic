package store

import (
	"context"
	"errors"
	"net"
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

// WaitForPostgres is OpenPostgres that tries again for a while when nothing answers at the address yet, such as on a cluster that lets a new container reach the database only after its first seconds.
func WaitForPostgres(ctx context.Context, dsn string, patience time.Duration) (*Postgres, error) {
	deadline := time.Now().Add(patience)
	for {
		db, err := OpenPostgres(ctx, dsn)
		if err == nil || !errors.As(err, new(*net.OpError)) || time.Now().After(deadline) {
			return db, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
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
	_, err := p.pool.Exec(ctx, `update users set github_created_at = $2 where id = $1 and deleted_at is null`, userID, at)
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
		select id, $2, $3 from users where id = $1 and deleted_at is null for share
		returning id, user_id, token_hash, expires_at, created_at`,
		userID, tokenHash, expiresAt).
		Scan(&s.ID, &s.UserID, &s.TokenHash, &s.ExpiresAt, &s.CreatedAt)
	return s, notFound(err)
}

func (p *Postgres) SessionByHash(ctx context.Context, tokenHash string) (Session, error) {
	var s Session
	err := p.pool.QueryRow(ctx, `
		select s.id, s.user_id, s.token_hash, s.expires_at, s.created_at
		from sessions s join users u on u.id = s.user_id
		where s.token_hash = $1 and not exists (select 1 from access_grants g where g.github_id = u.github_id and g.revoked_at is not null)`, tokenHash).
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
		values (nullif($1::bigint, 0), $2, $3)
		on conflict (github_id) do update
		set user_id = coalesce(installations.user_id, excluded.user_id), account_login = excluded.account_login
		returning id, coalesce(user_id, 0), github_id, account_login, created_at`,
		userID, githubID, accountLogin).
		Scan(&i.ID, &i.UserID, &i.GitHubID, &i.AccountLogin, &i.CreatedAt)
	return i, err
}

func (p *Postgres) InstallationsByUser(ctx context.Context, userID int64) ([]Installation, error) {
	rows, err := p.pool.Query(ctx, `
		select i.id, coalesce(i.user_id, 0), i.github_id, i.account_login, i.created_at
		from installations i
		where i.user_id = $1 or exists (
			select 1 from repositories r
			join user_repositories u on u.repository_id = r.id
			where r.installation_id = i.id and u.user_id = $1)
		order by i.id`, userID)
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

func (p *Postgres) ReplaceRepositories(ctx context.Context, userID, installationID int64, repos []Repository) error {
	githubIDs, names, private, branches := make([]int64, len(repos)), make([]string, len(repos)), make([]bool, len(repos)), make([]string, len(repos))
	for i, repo := range repos {
		githubIDs[i], names[i], private[i], branches[i] = repo.GitHubID, repo.FullName, repo.Private, repo.DefaultBranch
	}
	waitingIDs := []int64{}
	for _, repo := range repos {
		if repo.Waiting {
			waitingIDs = append(waitingIDs, repo.GitHubID)
		}
	}
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	// Members of one organization can sync at the same time, and it can be
	// uninstalled meanwhile.
	err = tx.QueryRow(ctx, `select id from installations where id = $1 for no key update`, installationID).Scan(&installationID)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		insert into repositories (installation_id, github_id, full_name, private, default_branch)
		select distinct on (r.github_id) $1::bigint, r.github_id, r.full_name, r.private, r.default_branch
		from unnest($2::bigint[], $3::text[], $4::boolean[], $5::text[]) as r (github_id, full_name, private, default_branch)
		on conflict (github_id) do update
		set installation_id = excluded.installation_id, full_name = excluded.full_name, private = excluded.private, default_branch = excluded.default_branch`,
		installationID, githubIDs, names, private, branches); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		delete from user_repositories u using repositories r
		where u.repository_id = r.id and u.user_id = $1 and r.installation_id = $2 and r.github_id <> all($3::bigint[])`,
		userID, installationID, githubIDs); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		insert into user_repositories (user_id, repository_id, active, waiting)
		select u.id, r.id, not r.github_id = any($3::bigint[]), r.github_id = any($3::bigint[])
		from repositories r, users u where r.github_id = any($2::bigint[]) and u.id = $1 and u.deleted_at is null for share of u
		on conflict (user_id, repository_id) do update set active = true, waiting = false
		where user_repositories.waiting and not excluded.waiting`, userID, githubIDs, waitingIDs); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (p *Postgres) KeepInstallations(ctx context.Context, userID int64, installationGitHubIDs []int64) error {
	_, err := p.pool.Exec(ctx, `
		delete from user_repositories u using repositories r, installations i
		where u.repository_id = r.id and i.id = r.installation_id and u.user_id = $1 and i.github_id <> all(coalesce($2::bigint[], '{}'))`,
		userID, installationGitHubIDs)
	return err
}

func (p *Postgres) RemoveInstallation(ctx context.Context, installationGitHubID int64) error {
	return p.removeFromInstallation(ctx, installationGitHubID, func(tx pgx.Tx, id int64) error {
		if _, err := tx.Exec(ctx, `
			delete from user_repositories u using repositories r
			where u.repository_id = r.id and r.installation_id = $1`, id); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `delete from installations where id = $1`, id)
		return err
	})
}

func (p *Postgres) RemoveRepositories(ctx context.Context, installationGitHubID int64, githubIDs []int64) error {
	return p.removeFromInstallation(ctx, installationGitHubID, func(tx pgx.Tx, id int64) error {
		if _, err := tx.Exec(ctx, `
			delete from user_repositories u using repositories r
			where u.repository_id = r.id and r.installation_id = $1 and r.github_id = any($2::bigint[])`, id, githubIDs); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			update repositories set installation_id = null
			where installation_id = $1 and github_id = any($2::bigint[])`, id, githubIDs)
		return err
	})
}

// removeFromInstallation runs work while no sync can change the installation.
// It does nothing for an installation that is not known.
func (p *Postgres) removeFromInstallation(ctx context.Context, githubID int64, work func(tx pgx.Tx, id int64) error) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var id int64
	err = tx.QueryRow(ctx, `select id from installations where github_id = $1 for update`, githubID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := work(tx, id); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (p *Postgres) UpdateRepository(ctx context.Context, githubID int64, fullName string, private bool) error {
	if _, err := p.pool.Exec(ctx, `
		update repositories set full_name = $2, private = $3 where github_id = $1`, githubID, fullName, private); err != nil {
		return err
	}
	if _, err := p.pool.Exec(ctx, `
		update workspace_repositories set full_name = $2, private = $3 where repository_github_id = $1`, githubID, fullName, private); err != nil {
		return err
	}
	_, err := p.pool.Exec(ctx, `update source_repositories set full_name = $2 where source_github_id = $1`, githubID, fullName)
	return err
}

func (p *Postgres) RepositoriesByUser(ctx context.Context, userID int64) ([]Repository, error) {
	rows, err := p.pool.Query(ctx, `
		select r.id, r.installation_id, r.github_id, r.full_name, r.private, r.default_branch, u.active, u.waiting
		from repositories r
		join user_repositories u on u.repository_id = r.id
		where u.user_id = $1 and r.installation_id is not null
		order by r.full_name`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Repository{}
	for rows.Next() {
		var r Repository
		if err := rows.Scan(&r.ID, &r.InstallationID, &r.GitHubID, &r.FullName, &r.Private, &r.DefaultBranch, &r.Active, &r.Waiting); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (p *Postgres) RepositoryByGitHubID(ctx context.Context, userID, githubID int64) (Repository, error) {
	var r Repository
	err := p.pool.QueryRow(ctx, `
		select r.id, r.installation_id, r.github_id, r.full_name, r.private, r.default_branch, u.active, u.waiting
		from repositories r
		join user_repositories u on u.repository_id = r.id
		where u.user_id = $1 and r.github_id = $2 and r.installation_id is not null`, userID, githubID).
		Scan(&r.ID, &r.InstallationID, &r.GitHubID, &r.FullName, &r.Private, &r.DefaultBranch, &r.Active, &r.Waiting)
	if errors.Is(err, pgx.ErrNoRows) {
		return Repository{}, ErrNotFound
	}
	return r, err
}

func (p *Postgres) SetRepositoryActive(ctx context.Context, userID, githubID int64, active bool) (Repository, error) {
	var r Repository
	err := p.pool.QueryRow(ctx, `
		update user_repositories u set active = $3, waiting = false
		from repositories r
		where u.repository_id = r.id and u.user_id = $1 and r.github_id = $2 and r.installation_id is not null
		returning r.id, r.installation_id, r.github_id, r.full_name, r.private, r.default_branch, u.active, u.waiting`,
		userID, githubID, active).
		Scan(&r.ID, &r.InstallationID, &r.GitHubID, &r.FullName, &r.Private, &r.DefaultBranch, &r.Active, &r.Waiting)
	if errors.Is(err, pgx.ErrNoRows) {
		return Repository{}, ErrNotFound
	}
	return r, err
}

func (p *Postgres) SaveGitHubToken(ctx context.Context, userID int64, ciphertext []byte) error {
	return p.execOne(ctx, `update users set github_token_ciphertext = $2 where id = $1 and deleted_at is null`, userID, ciphertext)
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

func (p *Postgres) UpdateGitHubToken(ctx context.Context, userID int64, update func(ciphertext []byte) ([]byte, error)) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var ciphertext []byte
	err = tx.QueryRow(ctx, `select github_token_ciphertext from users where id = $1 for no key update`, userID).Scan(&ciphertext)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && len(ciphertext) == 0 {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if ciphertext, err = update(ciphertext); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `update users set github_token_ciphertext = $2 where id = $1`, userID, ciphertext); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (p *Postgres) AddAudit(ctx context.Context, userID int64, action, subject string) error {
	_, err := p.pool.Exec(ctx,
		`insert into audit_events (user_id, action, subject) select id, $2, $3 from users where id = $1 and deleted_at is null for share`, userID, action, subject)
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
