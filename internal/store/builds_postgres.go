package store

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// launchLock serialises launches so the platform-wide cap holds.
const launchLock = 727002

const buildColumns = `id, user_id, repository_github_id, repository, installation_github_id, private,
	git_ref, commit_sha, app_dir, target, status, reason, credits_per_minute, max_minutes,
	billed_minutes, billed_credits, retention_days, runner_id, runner_released,
	created_at, launched_at, claimed_at, last_seen_at, finished_at`

func scanBuild(row pgx.Row) (Build, error) {
	var b Build
	err := row.Scan(&b.ID, &b.UserID, &b.RepositoryGitHubID, &b.Repository, &b.InstallationGitHubID, &b.Private,
		&b.Ref, &b.CommitSHA, &b.AppDir, &b.Target, &b.Status, &b.Reason, &b.CreditsPerMinute, &b.MaxMinutes,
		&b.BilledMinutes, &b.BilledCredits, &b.RetentionDays, &b.RunnerID, &b.RunnerReleased,
		&b.CreatedAt, &b.LaunchedAt, &b.ClaimedAt, &b.LastSeenAt, &b.FinishedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Build{}, ErrNotFound
	}
	return b, err
}

func (p *Postgres) queryBuilds(ctx context.Context, query string, args ...any) ([]Build, error) {
	rows, err := p.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Build{}
	for rows.Next() {
		b, err := scanBuild(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

func (p *Postgres) AccountPlan(ctx context.Context, userID int64) (string, error) {
	var plan string
	err := p.pool.QueryRow(ctx, `select plan from account_plans where user_id = $1`, userID).Scan(&plan)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return plan, err
}

func (p *Postgres) SetAccountPlan(ctx context.Context, userID int64, plan string, now time.Time) error {
	_, err := p.pool.Exec(ctx, `
		insert into account_plans (user_id, plan, updated_at) values ($1, $2, $3)
		on conflict (user_id) do update set plan = excluded.plan, updated_at = excluded.updated_at`,
		userID, plan, now)
	return err
}

type rowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// buildUsage counts builds created in the period. A platform fault before the
// runner started does not use up a build.
func buildUsage(ctx context.Context, q rowQuerier, userID int64, periodStart time.Time) (BuildUsage, error) {
	var u BuildUsage
	err := q.QueryRow(ctx, `
		select count(*) filter (where created_at >= $2 and not (status = 'error' and claimed_at is null)),
		       coalesce(sum(billed_credits) filter (where created_at >= $2), 0)::bigint,
		       coalesce(sum(max_minutes * credits_per_minute) filter (where status in ('queued', 'launching', 'running')), 0)::bigint
		from builds where user_id = $1`, userID, periodStart).Scan(&u.Builds, &u.Credits, &u.Reserved)
	return u, err
}

func (p *Postgres) BuildUsage(ctx context.Context, userID int64, periodStart time.Time) (BuildUsage, error) {
	return buildUsage(ctx, p.pool, userID, periodStart)
}

func (p *Postgres) CreateBuild(ctx context.Context, b Build, limits BuildLimits, periodStart, now time.Time) (Build, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return Build{}, err
	}
	defer tx.Rollback(ctx)
	// The row lock makes concurrent requests of one account take turns.
	var locked int64
	if err := tx.QueryRow(ctx, `select id from users where id = $1 for update`, b.UserID).Scan(&locked); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Build{}, ErrNotFound
		}
		return Build{}, err
	}
	usage, err := buildUsage(ctx, tx, b.UserID, periodStart)
	if err != nil {
		return Build{}, err
	}
	minutes, err := admitBuild(limits, usage, b.CreditsPerMinute)
	if err != nil {
		return Build{}, err
	}
	created, err := scanBuild(tx.QueryRow(ctx, `
		insert into builds (user_id, repository_github_id, repository, installation_github_id, private,
			git_ref, commit_sha, app_dir, target, credits_per_minute, max_minutes, retention_days, created_at)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
		returning `+buildColumns,
		b.UserID, b.RepositoryGitHubID, b.Repository, b.InstallationGitHubID, b.Private,
		b.Ref, b.CommitSHA, b.AppDir, b.Target, b.CreditsPerMinute, minutes, b.RetentionDays, now))
	if err != nil {
		return Build{}, err
	}
	return created, tx.Commit(ctx)
}

func (p *Postgres) LaunchNextBuild(ctx context.Context, userID int64, userMax, platformMax int, launchTokenHash, runnerSuffix string, now time.Time) (Build, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return Build{}, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock($1)`, launchLock); err != nil {
		return Build{}, err
	}
	b, err := scanBuild(tx.QueryRow(ctx, `
		update builds set status = 'launching', launch_token_hash = $4, launched_at = $6,
			runner_id = 'labic-build-' || id || '-' || $5::text
		where id = (select id from builds where user_id = $1 and status = 'queued' order by id limit 1)
		  and (select count(*) from builds where user_id = $1 and status in ('launching', 'running')) < $2
		  and (select count(*) from builds where status in ('launching', 'running')) < $3
		returning `+buildColumns, userID, userMax, platformMax, launchTokenHash, runnerSuffix, now))
	if err != nil {
		return Build{}, err
	}
	return b, tx.Commit(ctx)
}

func (p *Postgres) ClaimBuild(ctx context.Context, launchTokenHash, sessionTokenHash string, now time.Time) (Build, error) {
	return scanBuild(p.pool.QueryRow(ctx, `
		update builds set status = 'running', launch_token_hash = null, session_token_hash = $2,
			claimed_at = $3, last_seen_at = $3
		where launch_token_hash = $1 and status = 'launching'
		returning `+buildColumns, launchTokenHash, sessionTokenHash, now))
}

func (p *Postgres) TouchBuild(ctx context.Context, sessionTokenHash string, now time.Time) (Build, error) {
	return scanBuild(p.pool.QueryRow(ctx, `
		update builds set last_seen_at = $2
		where session_token_hash = $1 and status = 'running'
		returning `+buildColumns, sessionTokenHash, now))
}

func (p *Postgres) FinishBuild(ctx context.Context, id int64, status BuildStatus, reason string, now time.Time) (Build, bool, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return Build{}, false, err
	}
	defer tx.Rollback(ctx)
	b, err := scanBuild(tx.QueryRow(ctx, `select `+buildColumns+` from builds where id = $1 for update`, id))
	if err != nil {
		return Build{}, false, err
	}
	if b.Status.Terminal() {
		return b, false, nil
	}
	minutes := buildCharge(b, status, now)
	b, err = scanBuild(tx.QueryRow(ctx, `
		update builds set status = $2, reason = $3, finished_at = $4, billed_minutes = $5,
			billed_credits = $5 * credits_per_minute, launch_token_hash = null, session_token_hash = null
		where id = $1 returning `+buildColumns, id, string(status), reason, now, minutes))
	if err != nil {
		return Build{}, false, err
	}
	return b, true, tx.Commit(ctx)
}

func (p *Postgres) BuildByID(ctx context.Context, userID, id int64) (Build, error) {
	return scanBuild(p.pool.QueryRow(ctx, `select `+buildColumns+` from builds where id = $1 and user_id = $2`, id, userID))
}

func (p *Postgres) BuildsByUser(ctx context.Context, userID int64, limit int) ([]Build, error) {
	return p.queryBuilds(ctx, `select `+buildColumns+` from builds where user_id = $1 order by id desc limit $2`, userID, limit)
}

func (p *Postgres) OpenBuilds(ctx context.Context) ([]Build, error) {
	return p.queryBuilds(ctx, `select `+buildColumns+` from builds where status in ('queued', 'launching', 'running') order by id`)
}

func (p *Postgres) UnreleasedBuilds(ctx context.Context) ([]Build, error) {
	return p.queryBuilds(ctx, `select `+buildColumns+` from builds
		where runner_id <> '' and not runner_released and status not in ('queued', 'launching', 'running')
		order by id limit 100`)
}

func (p *Postgres) MarkBuildReleased(ctx context.Context, id int64) error {
	_, err := p.pool.Exec(ctx, `update builds set runner_released = true where id = $1`, id)
	return err
}

func (p *Postgres) AppendBuildLogs(ctx context.Context, buildID int64, lines []string, maxLines int) error {
	if _, err := p.pool.Exec(ctx, `
		insert into build_logs (build_id, line)
		select $1, line from unnest($2::text[]) with ordinality as t (line, n) order by n`, buildID, lines); err != nil {
		return err
	}
	_, err := p.pool.Exec(ctx, `
		delete from build_logs where build_id = $1 and id <= (
			select id from build_logs where build_id = $1 order by id desc offset $2 limit 1)`, buildID, maxLines)
	return err
}

func (p *Postgres) BuildLogsAfter(ctx context.Context, buildID, afterID int64, limit int) ([]BuildLogLine, error) {
	rows, err := p.pool.Query(ctx, `
		select id, line from build_logs where build_id = $1 and id > $2 order by id limit $3`, buildID, afterID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []BuildLogLine{}
	for rows.Next() {
		var line BuildLogLine
		if err := rows.Scan(&line.ID, &line.Text); err != nil {
			return nil, err
		}
		out = append(out, line)
	}
	return out, rows.Err()
}

func (p *Postgres) PruneBuildLogs(ctx context.Context, now time.Time) error {
	_, err := p.pool.Exec(ctx, `
		delete from build_logs l using builds b
		where b.id = l.build_id and b.finished_at + make_interval(days => b.retention_days) < $1`, now)
	return err
}

const artifactColumns = `id, build_id, name, size, sha256, storage_key, expires_at`

func (p *Postgres) AddBuildArtifact(ctx context.Context, a BuildArtifact) (BuildArtifact, error) {
	err := p.pool.QueryRow(ctx, `
		insert into build_artifacts (build_id, name, size, sha256, storage_key, expires_at)
		values ($1, $2, $3, $4, $5, $6) returning id`,
		a.BuildID, a.Name, a.Size, a.SHA256, a.StorageKey, a.ExpiresAt).Scan(&a.ID)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return BuildArtifact{}, ErrConflict
	}
	return a, err
}

func (p *Postgres) queryArtifacts(ctx context.Context, query string, arg any) ([]BuildArtifact, error) {
	rows, err := p.pool.Query(ctx, query, arg)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []BuildArtifact{}
	for rows.Next() {
		var a BuildArtifact
		if err := rows.Scan(&a.ID, &a.BuildID, &a.Name, &a.Size, &a.SHA256, &a.StorageKey, &a.ExpiresAt); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (p *Postgres) BuildArtifacts(ctx context.Context, buildID int64) ([]BuildArtifact, error) {
	return p.queryArtifacts(ctx, `select `+artifactColumns+` from build_artifacts where build_id = $1 order by name`, buildID)
}

func (p *Postgres) ExpiredBuildArtifacts(ctx context.Context, now time.Time) ([]BuildArtifact, error) {
	return p.queryArtifacts(ctx, `select `+artifactColumns+` from build_artifacts where expires_at <= $1 order by id limit 500`, now)
}

func (p *Postgres) DeleteBuildArtifact(ctx context.Context, id int64) error {
	_, err := p.pool.Exec(ctx, `delete from build_artifacts where id = $1`, id)
	return err
}

func (p *Postgres) SetBuildSecret(ctx context.Context, s BuildSecret) error {
	_, err := p.pool.Exec(ctx, `
		insert into build_secrets (user_id, repository_github_id, kind, name, ciphertext, updated_at)
		values ($1, $2, $3, $4, $5, $6)
		on conflict (user_id, repository_github_id, kind, name) do update
		set ciphertext = excluded.ciphertext, updated_at = excluded.updated_at`,
		s.UserID, s.RepositoryGitHubID, s.Kind, s.Name, s.Ciphertext, s.UpdatedAt)
	return err
}

const secretColumns = `id, user_id, repository_github_id, kind, name, ciphertext, updated_at`

func (p *Postgres) BuildSecrets(ctx context.Context, userID, repositoryGitHubID int64) ([]BuildSecret, error) {
	rows, err := p.pool.Query(ctx, `select `+secretColumns+` from build_secrets
		where user_id = $1 and repository_github_id = $2 order by kind, name`, userID, repositoryGitHubID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []BuildSecret{}
	for rows.Next() {
		var s BuildSecret
		if err := rows.Scan(&s.ID, &s.UserID, &s.RepositoryGitHubID, &s.Kind, &s.Name, &s.Ciphertext, &s.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func (p *Postgres) DeleteBuildSecret(ctx context.Context, userID, id int64) (BuildSecret, error) {
	var s BuildSecret
	err := p.pool.QueryRow(ctx, `delete from build_secrets where id = $1 and user_id = $2 returning `+secretColumns, id, userID).
		Scan(&s.ID, &s.UserID, &s.RepositoryGitHubID, &s.Kind, &s.Name, &s.Ciphertext, &s.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return BuildSecret{}, ErrNotFound
	}
	return s, err
}

// buildRunnerID names the machine of a build. It matches the SQL in
// LaunchNextBuild.
func buildRunnerID(id int64, suffix string) string {
	return "labic-build-" + strconv.FormatInt(id, 10) + "-" + suffix
}

func (p *Postgres) StripeCustomer(ctx context.Context, userID int64) (string, error) {
	var customer string
	err := p.pool.QueryRow(ctx, `select customer_id from stripe_customers where user_id = $1`, userID).Scan(&customer)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	return customer, err
}

func (p *Postgres) SetStripeCustomer(ctx context.Context, userID int64, customerID string) error {
	_, err := p.pool.Exec(ctx, `
		insert into stripe_customers (user_id, customer_id) values ($1, $2)
		on conflict (user_id) do update set customer_id = excluded.customer_id`, userID, customerID)
	return err
}

func (p *Postgres) UserByStripeCustomer(ctx context.Context, customerID string) (int64, error) {
	var userID int64
	err := p.pool.QueryRow(ctx, `select user_id from stripe_customers where customer_id = $1`, customerID).Scan(&userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrNotFound
	}
	return userID, err
}
