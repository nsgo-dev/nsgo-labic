package store

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/signing"
)

// launchLock serialises launches so the platform-wide cap holds. It differs from serverLock, which the control plane holds all the time.
const launchLock = 727003

const buildColumns = `id, workspace_id, coalesce(user_id, 0), created_by, repository_github_id, repository, installation_github_id, private,
	git_ref, ref_kind, commit_sha, app_dir, target, channel, host_os, pool, coalesce(host_id, 0), status, reason, credits_per_minute, max_minutes,
	billed_minutes, billed_credits, retention_days, on_push, included_credits, prepaid_credits, runner_id, runner_released,
	launch_attempts, not_before, created_at, launched_at, claimed_at, last_seen_at, finished_at, platform_fault, signing_policy, signing, signed_with, sent_bytes, nsgo_version, publication, review_state, review_checked_at, approved_by, approved_at, approval_asked_at`

func scanBuild(row pgx.Row) (Build, error) {
	var b Build
	err := row.Scan(&b.ID, &b.WorkspaceID, &b.UserID, &b.CreatedBy, &b.RepositoryGitHubID, &b.Repository, &b.InstallationGitHubID, &b.Private,
		&b.Ref, &b.RefKind, &b.CommitSHA, &b.AppDir, &b.Target, &b.Channel, &b.HostOS, &b.Pool, &b.HostID, &b.Status, &b.Reason, &b.CreditsPerMinute, &b.MaxMinutes,
		&b.BilledMinutes, &b.BilledCredits, &b.RetentionDays, &b.OnPush, &b.IncludedCredits, &b.PrepaidCredits, &b.RunnerID, &b.RunnerReleased,
		&b.LaunchAttempts, &b.NotBefore, &b.CreatedAt, &b.LaunchedAt, &b.ClaimedAt, &b.LastSeenAt, &b.FinishedAt, &b.PlatformFault, &b.SigningPolicy, &b.Signing, &b.SignedWith, &b.SentBytes, &b.NSGoVersion, &b.Publication, &b.Review, &b.ReviewCheckedAt, &b.ApprovedBy, &b.ApprovedAt, &b.ApprovalAskedAt)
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

type rowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// buildUsage counts builds created in the month from periodStart. A platform fault does not use up a build.
func buildUsage(ctx context.Context, q rowQuerier, workspaceID int64, periodStart time.Time) (BuildUsage, error) {
	var u BuildUsage
	err := q.QueryRow(ctx, `
		select count(*) filter (where created_at >= $2 and created_at < $3 and status <> 'error'),
		       coalesce(sum(billed_credits) filter (where created_at >= $2 and created_at < $3), 0)::bigint,
		       coalesce(sum(prepaid_credits) filter (where created_at >= $2 and created_at < $3), 0)::bigint,
		       coalesce(sum(max_minutes * credits_per_minute) filter (where status in ('awaiting_approval', 'queued', 'launching', 'running')), 0)::bigint,
		       (select coalesce(sum(credits), 0)::bigint from build_credits where workspace_id = $1)
		from builds where workspace_id = $1`, workspaceID, periodStart, periodStart.AddDate(0, 1, 0)).Scan(&u.Builds, &u.Credits, &u.PrepaidUsed, &u.Reserved, &u.Balance)
	return u, err
}

// BuildActivity is what one workspace did in a period.
type BuildActivity struct {
	WorkspaceID int64
	Name        string
	Plan        string
	Suspended   string
	Builds      int64
	Failed      int64
	Minutes     int64
	Credits     int64
}

// BuildActivitySince lists the workspaces that used the most minutes, for
// operators.
func (p *Postgres) BuildActivitySince(ctx context.Context, since time.Time, limit int) ([]BuildActivity, error) {
	rows, err := p.pool.Query(ctx, `
		select w.id, w.name, w.plan, w.suspended, count(*), count(*) filter (where b.status = 'failed'),
		       sum(b.billed_minutes)::bigint, sum(b.billed_credits)::bigint
		from builds b join workspaces w on w.id = b.workspace_id
		where b.created_at >= $1
		group by w.id order by sum(b.billed_minutes) desc, w.id limit $2`, since, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[BuildActivity])
}

func (p *Postgres) BuildUsage(ctx context.Context, workspaceID int64, periodStart time.Time) (BuildUsage, error) {
	return buildUsage(ctx, p.pool, workspaceID, periodStart)
}

func (p *Postgres) CreateBuild(ctx context.Context, b Build, limits BuildLimits, periodStart, now time.Time) (Build, error) {
	return onlyBuild(p.CreateBuilds(ctx, []Build{b}, limits, periodStart, now))
}

func (p *Postgres) CreateBuilds(ctx context.Context, builds []Build, limits BuildLimits, periodStart, now time.Time) ([]Build, error) {
	workspaceID, requestID := builds[0].WorkspaceID, builds[0].APIRequestID
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	// The row lock makes concurrent requests of one workspace take turns.
	var locked int64
	if err := tx.QueryRow(ctx, `select id from workspaces where id = $1 and deleted_at is null for update`, workspaceID).Scan(&locked); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	created := []Build{}
	for _, b := range builds {
		added, err := addBuild(ctx, tx, b, limits, periodStart, now)
		if err != nil {
			return nil, err
		}
		created = append(created, added)
	}
	if err := endAPIRequest(ctx, tx, requestID, created); err != nil {
		return nil, err
	}
	return created, tx.Commit(ctx)
}

// addBuild counts the builds that the transaction added before. The caller has locked the workspace.
func addBuild(ctx context.Context, tx pgx.Tx, b Build, limits BuildLimits, periodStart, now time.Time) (Build, error) {
	if err := runTrigger(ctx, tx, b, now); err != nil {
		return Build{}, err
	}
	if limits.Free != nil {
		if err := checkFreeAllowance(ctx, tx, b.WorkspaceID, *limits.Free, now); err != nil {
			return Build{}, err
		}
	}
	usage, err := buildUsage(ctx, tx, b.WorkspaceID, periodStart)
	if err != nil {
		return Build{}, err
	}
	minutes, err := admitBuild(limits, usage, b.CreditsPerMinute)
	if err != nil {
		return Build{}, err
	}
	created, err := scanBuild(tx.QueryRow(ctx, `
		insert into builds (workspace_id, user_id, created_by, repository_github_id, repository, installation_github_id, private,
			git_ref, commit_sha, app_dir, target, channel, host_os, pool, credits_per_minute, max_minutes, retention_days, created_at, on_push, included_credits, ref_kind, signing_policy, nsgo_version, publication, status, approval_asked_at)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24, $25, case when $25 = 'awaiting_approval' then $18::timestamptz end)
		returning `+buildColumns,
		b.WorkspaceID, b.UserID, b.CreatedBy, b.RepositoryGitHubID, b.Repository, b.InstallationGitHubID, b.Private,
		b.Ref, b.CommitSHA, b.AppDir, b.Target, b.Channel, b.HostOS, string(b.Pool), b.CreditsPerMinute, minutes, b.RetentionDays, now, b.OnPush, limits.Credits, b.RefKind, string(b.SigningPolicy), b.NSGoVersion, b.Publication, string(b.firstStatus())))
	if err != nil {
		return Build{}, err
	}
	return created, linkBuild(ctx, tx, created.ID, b, now)
}

func (p *Postgres) LaunchNextBuild(ctx context.Context, workspaceID int64, l Launch, now time.Time) (Build, error) {
	return p.launch(ctx, workspaceID, nil, OSLinux, PoolPlatform, l, now)
}

func (p *Postgres) LaunchHostBuild(ctx context.Context, workspaceID int64, host BuildHost, l Launch, now time.Time) (Build, error) {
	if workspaceID == 0 {
		workspaceID = host.WorkspaceID
	}
	if host.WorkspaceID != 0 && host.WorkspaceID != workspaceID {
		return Build{}, ErrNotFound
	}
	return p.launch(ctx, workspaceID, &host.ID, host.OS, host.Pool(), l, now)
}

func (p *Postgres) HostBuilds(ctx context.Context, hostID int64) ([]Build, error) {
	return p.queryBuilds(ctx, `select `+buildColumns+` from builds where host_id = $1 and not runner_released order by id`, hostID)
}

func (p *Postgres) RevokedHostBuilds(ctx context.Context) ([]Build, error) {
	return p.queryBuilds(ctx, `select `+buildColumns+` from builds where not runner_released
		and host_id in (select h.id from build_hosts h where h.revoked_at is not null) order by id`)
}

const hostColumns = `id, coalesce(workspace_id, 0), name, os, slots, version, created_at, last_seen_at, revoked_at`

func scanHost(row pgx.Row) (BuildHost, error) {
	var h BuildHost
	err := row.Scan(&h.ID, &h.WorkspaceID, &h.Name, &h.OS, &h.Slots, &h.Version, &h.CreatedAt, &h.LastSeenAt, &h.RevokedAt)
	return h, notFound(err)
}

func (p *Postgres) CreateBuildHost(ctx context.Context, h BuildHost, tokenHash string, now time.Time) (BuildHost, error) {
	return scanHost(p.pool.QueryRow(ctx, `
		insert into build_hosts (workspace_id, name, os, token_hash, created_at)
		select nullif($1::bigint, 0), $2, $3, $4, $5
		where $1 = 0 or exists (select 1 from workspaces where id = $1 and deleted_at is null for share) returning `+hostColumns, h.WorkspaceID, h.Name, h.OS, tokenHash, now))
}

func (p *Postgres) TouchBuildHost(ctx context.Context, tokenHash string, slots int, version string, now time.Time) (BuildHost, error) {
	return scanHost(p.pool.QueryRow(ctx, `
		update build_hosts set slots = $2, version = $3, last_seen_at = $4
		where token_hash = $1 and revoked_at is null returning `+hostColumns, tokenHash, slots, version, now))
}

func (p *Postgres) BuildHosts(ctx context.Context, workspaceID int64) ([]BuildHost, error) {
	rows, err := p.pool.Query(ctx, `select `+hostColumns+` from build_hosts
		where coalesce(workspace_id, 0) = $1 and revoked_at is null order by name, id`, workspaceID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (BuildHost, error) { return scanHost(row) })
}

func (p *Postgres) RevokeBuildHost(ctx context.Context, workspaceID, id int64, now time.Time) (BuildHost, error) {
	return scanHost(p.pool.QueryRow(ctx, `
		update build_hosts set revoked_at = $3
		where id = $2 and coalesce(workspace_id, 0) = $1 and revoked_at is null returning `+hostColumns, workspaceID, id, now))
}

func (p *Postgres) RequeueBuild(ctx context.Context, id int64, runnerID string, notBefore time.Time, counted bool) (Build, error) {
	return scanBuild(p.pool.QueryRow(ctx, `
		update builds set status = 'queued', launch_token_hash = null, session_token_hash = null, launched_at = null, host_id = null, runner_id = '',
			not_before = $3, launch_attempts = launch_attempts + case when $4 then 1 else 0 end
		where id = $1 and runner_id = $2 and status = 'launching'
		returning `+buildColumns, id, runnerID, notBefore, counted))
}

func (p *Postgres) HoldBuild(ctx context.Context, id int64, runnerID string, now time.Time) (Build, error) {
	return scanBuild(p.pool.QueryRow(ctx, `
		update builds set status = 'awaiting_approval', approval_asked_at = $3, launch_token_hash = null, session_token_hash = null, launched_at = null, host_id = null, runner_id = ''
		where id = $1 and runner_id = $2 and status = 'launching'
		returning `+buildColumns, id, runnerID, now))
}

func (p *Postgres) ApproveBuild(ctx context.Context, id int64, login string, now time.Time) (Build, error) {
	return scanBuild(p.pool.QueryRow(ctx, `
		update builds set status = 'queued', approved_by = $2, approved_at = $3, not_before = null
		where id = $1 and status = 'awaiting_approval'
		returning `+buildColumns, id, login, now))
}

func (p *Postgres) OfferBuild(ctx context.Context, launchTokenHash, sessionTokenHash string) (Build, error) {
	return scanBuild(p.pool.QueryRow(ctx, `
		update builds set session_token_hash = $2
		where launch_token_hash = $1 and status = 'launching' and coalesce(session_token_hash, $2) = $2
		returning `+buildColumns, launchTokenHash, sessionTokenHash))
}

func (p *Postgres) ClaimBuild(ctx context.Context, launchTokenHash, sessionTokenHash string, now time.Time) (Build, error) {
	return scanBuild(p.pool.QueryRow(ctx, `
		update builds set status = 'running', launch_token_hash = null, session_token_hash = $2,
			claimed_at = $3, last_seen_at = $3
		where launch_token_hash = $1 and status = 'launching' and coalesce(session_token_hash, $2) = $2
		returning `+buildColumns, launchTokenHash, sessionTokenHash, now))
}

func (p *Postgres) TouchBuild(ctx context.Context, sessionTokenHash string, now time.Time) (Build, error) {
	return scanBuild(p.pool.QueryRow(ctx, `
		update builds set last_seen_at = $2
		where session_token_hash = $1 and status = 'running'
		returning `+buildColumns, sessionTokenHash, now))
}

func (p *Postgres) FinishBuild(ctx context.Context, id int64, status BuildStatus, reason string, now time.Time) (Build, bool, error) {
	return p.finishBuild(ctx, id, status, reason, now, func(b Build) bool { return !b.Status.Terminal() })
}

func (p *Postgres) RefuseBuild(ctx context.Context, id int64, reason string, now time.Time) (Build, bool, error) {
	return p.finishBuild(ctx, id, BuildCancelled, reason, now, func(b Build) bool { return b.Status == BuildAwaitingApproval })
}

func (p *Postgres) finishBuild(ctx context.Context, id int64, status BuildStatus, reason string, now time.Time, may func(Build) bool) (Build, bool, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return Build{}, false, err
	}
	defer tx.Rollback(ctx)
	b, err := scanBuild(tx.QueryRow(ctx, `select `+buildColumns+` from builds where id = $1 for update`, id))
	if err != nil {
		return Build{}, false, err
	}
	if !may(b) {
		return b, false, nil
	}
	if status == BuildFailed && b.PlatformFault {
		status, reason = BuildError, faultReason
	}
	minutes := buildCharge(b, status, now)
	var locked int64
	if err := tx.QueryRow(ctx, `select id from workspaces where id = $1 for update`, b.WorkspaceID).Scan(&locked); err != nil {
		return Build{}, false, err
	}
	usage, err := buildUsage(ctx, tx, b.WorkspaceID, MonthStart(b.CreatedAt))
	if err != nil {
		return Build{}, false, err
	}
	prepaid := prepaidShare(b, minutes*b.CreditsPerMinute, usage)
	if prepaid > 0 {
		if _, err := setCredits(ctx, tx, buildCreditEntry(b, prepaid, now)); err != nil {
			return Build{}, false, err
		}
	}
	b, err = scanBuild(tx.QueryRow(ctx, `
		update builds set status = $2, reason = $3, finished_at = $4, billed_minutes = $5,
			billed_credits = $5 * credits_per_minute, prepaid_credits = $6, launch_token_hash = null, session_token_hash = null
		where id = $1 returning `+buildColumns, id, string(status), reason, now, minutes, prepaid))
	if err != nil {
		return Build{}, false, err
	}
	if err := endStatus(ctx, tx, id, status, now); err != nil {
		return Build{}, false, err
	}
	return b, true, tx.Commit(ctx)
}

func (p *Postgres) BuildByID(ctx context.Context, workspaceID, id int64) (Build, error) {
	return scanBuild(p.pool.QueryRow(ctx, `select `+buildColumns+` from builds where id = $1 and workspace_id = $2`, id, workspaceID))
}

func (p *Postgres) BuildForMember(ctx context.Context, userID, id int64) (Build, Role, error) {
	var workspaceID int64
	var role Role
	err := p.pool.QueryRow(ctx, `
		select m.workspace_id, m.role from builds b
		join workspace_members m on m.workspace_id = b.workspace_id
		where b.id = $1 and m.user_id = $2`, id, userID).Scan(&workspaceID, &role)
	if errors.Is(err, pgx.ErrNoRows) {
		return Build{}, "", ErrNotFound
	}
	if err != nil {
		return Build{}, "", err
	}
	build, err := p.BuildByID(ctx, workspaceID, id)
	return build, role, err
}

// buildClauses returns the conditions of a filter on the table of builds and their arguments. The cursor is left out, because a page of commits applies it to groups.
func buildClauses(workspaceID int64, f BuildFilter) (string, []any) {
	statuses := []string{}
	for _, status := range f.Statuses {
		statuses = append(statuses, string(status))
	}
	where, args := `workspace_id = $1`, []any{workspaceID}
	add := func(applies bool, clause string, value any) {
		if applies {
			args = append(args, value)
			where += fmt.Sprintf(clause, len(args))
		}
	}
	if f.Releases {
		where += " and publication<>''"
	}
	add(f.RepositoryGitHubID != 0, ` and repository_github_id = $%d`, f.RepositoryGitHubID)
	add(f.Target != "", ` and target = $%d`, f.Target)
	add(len(statuses) > 0, ` and status = any($%d::text[])`, statuses)
	add(f.UserID != 0, ` and user_id = $%d`, f.UserID)
	return where, args
}

func (p *Postgres) BuildsByWorkspace(ctx context.Context, workspaceID int64, f BuildFilter) ([]Build, error) {
	where, args := buildClauses(workspaceID, f)
	if f.Before != 0 {
		args = append(args, f.Before)
		where += fmt.Sprintf(` and id < $%d`, len(args))
	}
	args = append(args, f.Limit)
	return p.queryBuilds(ctx, `select `+buildColumns+` from builds where `+where+fmt.Sprintf(` order by id desc limit $%d`, len(args)), args...)
}

func (p *Postgres) BuildsByCommit(ctx context.Context, workspaceID int64, f BuildFilter) ([][]Build, bool, error) {
	where, args := buildClauses(workspaceID, f)
	args = append(args, f.Before, f.Limit+1)
	before, limit := len(args)-1, len(args)
	const commit = `workspace_id = b.workspace_id and commit_sha = b.commit_sha and repository_github_id = b.repository_github_id and ref_kind = b.ref_kind and git_ref = b.git_ref`
	// This walks from the newest build to older ones and stops after the page, because a workspace can have tens of thousands of builds. A build that has a newer one in its group is not the first of it. One group more than the limit tells that others follow.
	builds, err := p.queryBuilds(ctx, `
		with heads as (
			select id as newest, workspace_id, repository_github_id, ref_kind, git_ref, commit_sha from builds b
			where `+where+fmt.Sprintf(` and ($%[1]d::bigint = 0 or id < $%[1]d::bigint)`, before)+`
			and not exists (select 1 from builds where `+where+` and `+commit+` and id > b.id)
			order by id desc limit `+fmt.Sprintf(`$%d`, limit)+`)
		select `+buildColumns+` from (
			select members.*, b.newest from heads b
			cross join lateral (select * from builds where `+where+` and `+commit+`) members) page
		order by newest desc, id desc`, args...)
	if err != nil {
		return nil, false, err
	}
	page, more := pageOfCommits(groupCommits(builds), f.Limit)
	return page, more, nil
}

func (p *Postgres) CommitBuilds(ctx context.Context, build Build) ([]Build, error) {
	return p.queryBuilds(ctx, `
		select `+buildColumns+` from builds
		where workspace_id = $1 and commit_sha = $2 and repository_github_id = $3 and ref_kind = $4 and git_ref = $5
		order by id desc`, build.WorkspaceID, build.CommitSHA, build.RepositoryGitHubID, build.RefKind, build.Ref)
}

func (p *Postgres) OpenBuilds(ctx context.Context) ([]Build, error) {
	return p.queryBuilds(ctx, `select `+buildColumns+` from builds where status in ('awaiting_approval', 'queued', 'launching', 'running') order by id`)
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
	return p.queryLogLines(ctx, `
		select id, line from build_logs where build_id = $1 and id > $2 order by id limit $3`, buildID, afterID, limit)
}

func (p *Postgres) queryLogLines(ctx context.Context, query string, args ...any) ([]BuildLogLine, error) {
	rows, err := p.pool.Query(ctx, query, args...)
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

const artifactColumns = `id, build_id, name, size, sha256, storage_key, expires_at, pending, signer_name, signer_sha256`

func scanArtifact(row pgx.Row) (BuildArtifact, error) {
	var a BuildArtifact
	err := row.Scan(&a.ID, &a.BuildID, &a.Name, &a.Size, &a.SHA256, &a.StorageKey, &a.ExpiresAt, &a.Pending, &a.SignerName, &a.SignerSHA256)
	return a, notFound(err)
}

type rowsQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func queryArtifacts(ctx context.Context, q rowsQuerier, query string, args ...any) ([]BuildArtifact, error) {
	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (BuildArtifact, error) { return scanArtifact(row) })
}

func (p *Postgres) ReserveBuildArtifact(ctx context.Context, a BuildArtifact, limits ArtifactLimits) (BuildArtifact, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return BuildArtifact{}, err
	}
	defer tx.Rollback(ctx)
	// The row lock makes the packages of one build take turns.
	var workspaceID int64
	if err := tx.QueryRow(ctx, `select workspace_id from builds where id = $1 and status = 'running' for update`, a.BuildID).Scan(&workspaceID); err != nil {
		return BuildArtifact{}, notFound(err)
	}
	packages, err := queryArtifacts(ctx, tx, `select `+artifactColumns+` from build_artifacts where build_id = $1`, a.BuildID)
	if err != nil {
		return BuildArtifact{}, err
	}
	existing, err := limits.reserve(a, packages)
	if err != nil {
		return BuildArtifact{}, err
	}
	if existing == nil {
		// The builds of one workspace take turns, so that two packages cannot both take the last free bytes.
		if _, err := tx.Exec(ctx, `select 1 from workspaces where id = $1 for update`, workspaceID); err != nil {
			return BuildArtifact{}, err
		}
		usage, err := packageUsage(ctx, tx, workspaceID, limits.PeriodStart)
		if err != nil {
			return BuildArtifact{}, err
		}
		if err := limits.Packages.admit(a, usage); err != nil {
			return BuildArtifact{}, err
		}
		a, err = scanArtifact(tx.QueryRow(ctx, `
			insert into build_artifacts (build_id, name, size, sha256, storage_key, expires_at, signer_name, signer_sha256, pending)
			values ($1, $2, $3, $4, $5, $6, $7, $8, true) returning `+artifactColumns,
			a.BuildID, a.Name, a.Size, a.SHA256, a.StorageKey, a.ExpiresAt, a.SignerName, a.SignerSHA256))
	} else if existing.Pending {
		a, err = scanArtifact(tx.QueryRow(ctx, `update build_artifacts set expires_at = $2 where id = $1 returning `+artifactColumns, existing.ID, a.ExpiresAt))
	} else {
		a = *existing
	}
	if err != nil {
		return BuildArtifact{}, err
	}
	return a, tx.Commit(ctx)
}

func (p *Postgres) BuildArtifact(ctx context.Context, buildID int64, name string) (BuildArtifact, error) {
	return scanArtifact(p.pool.QueryRow(ctx, `select `+artifactColumns+` from build_artifacts where build_id = $1 and name = $2`, buildID, name))
}

func (p *Postgres) CommitBuildArtifact(ctx context.Context, id int64, expiresAt time.Time) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var buildID, added int64
	if err := tx.QueryRow(ctx, `update builds set platform_fault = false
		where status = 'running' and id = (select build_id from build_artifacts where id = $1) returning id`, id).Scan(&buildID); err != nil {
		return notFound(err)
	}
	// The build's row is locked now, so a repeated commit finds the package stored and does not count it again.
	if err := tx.QueryRow(ctx, `update build_artifacts a set pending = false, expires_at = $2
		from (select id, size, pending from build_artifacts where id = $1) before
		where a.id = before.id returning case when before.pending then before.size else 0 end`, id, expiresAt).Scan(&added); err != nil {
		return notFound(err)
	}
	if _, err := tx.Exec(ctx, `update builds set package_bytes = package_bytes + $2 where id = $1`, buildID, added); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (p *Postgres) SetBuildSigning(ctx context.Context, id int64, state cloudapi.SigningState, signedWith []string) error {
	if signedWith == nil {
		signedWith = []string{}
	}
	_, err := p.pool.Exec(ctx, `update builds set signing = $2, signed_with = $3 where id = $1 and status in ('awaiting_approval', 'queued', 'launching', 'running')`, id, string(state), signedWith)
	return err
}

func (p *Postgres) SetBuildFault(ctx context.Context, buildID int64) error {
	_, err := p.pool.Exec(ctx, `update builds set platform_fault = true where id = $1 and status = 'running'`, buildID)
	return err
}

func (p *Postgres) BuildArtifacts(ctx context.Context, buildID int64) ([]BuildArtifact, error) {
	return queryArtifacts(ctx, p.pool, `select `+artifactColumns+` from build_artifacts where build_id = $1 and not pending order by name`, buildID)
}

func (p *Postgres) ExpiredBuildArtifacts(ctx context.Context, now time.Time) ([]BuildArtifact, error) {
	return queryArtifacts(ctx, p.pool, `select `+artifactColumns+` from build_artifacts where expires_at <= $1 order by id limit 500`, now)
}

func (p *Postgres) DeleteBuildArtifact(ctx context.Context, id int64) error {
	_, err := p.pool.Exec(ctx, `delete from build_artifacts where id = $1`, id)
	return err
}

func (p *Postgres) SetBuildSecret(ctx context.Context, s BuildSecret) error {
	return p.execOne(ctx, `
		insert into build_secrets (workspace_id, repository_github_id, kind, name, ciphertext, detail, expires_at, updated_at, key_id, wrapped_key, systems, packages)
		select id, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12 from workspaces where id = $1 and deleted_at is null for share
		on conflict (workspace_id, repository_github_id, kind, name) do update
		set ciphertext = excluded.ciphertext, detail = excluded.detail, expires_at = excluded.expires_at, updated_at = excluded.updated_at,
		    key_id = excluded.key_id, wrapped_key = excluded.wrapped_key, systems = excluded.systems, packages = excluded.packages`,
		s.WorkspaceID, s.RepositoryGitHubID, s.Kind, s.Name, s.Ciphertext, s.Detail, s.ExpiresAt, s.UpdatedAt, s.KeyID, s.WrappedKey, s.Scope.Systems, s.Scope.Packages)
}

func (p *Postgres) SetBuildSecretScope(ctx context.Context, workspaceID, id int64, scope signing.Scope) (BuildSecret, error) {
	return scanSecret(p.pool.QueryRow(ctx, `update build_secrets set systems = $3, packages = $4 where id = $1 and workspace_id = $2 and kind in ('env', 'file') returning `+secretColumns, id, workspaceID, scope.Systems, scope.Packages))
}

const secretColumns = `id, workspace_id, repository_github_id, kind, name, ciphertext, key_id, wrapped_key, detail, expires_at, updated_at, systems, packages`

func scanSecret(row pgx.Row) (BuildSecret, error) {
	var s BuildSecret
	err := row.Scan(&s.ID, &s.WorkspaceID, &s.RepositoryGitHubID, &s.Kind, &s.Name, &s.Ciphertext, &s.KeyID, &s.WrappedKey, &s.Detail, &s.ExpiresAt, &s.UpdatedAt, &s.Scope.Systems, &s.Scope.Packages)
	return s, notFound(err)
}

func (p *Postgres) querySecrets(ctx context.Context, sql string, args ...any) ([]BuildSecret, error) {
	rows, err := p.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []BuildSecret{}
	for rows.Next() {
		s, err := scanSecret(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func (p *Postgres) BuildSecrets(ctx context.Context, workspaceID, repositoryGitHubID int64) ([]BuildSecret, error) {
	return p.querySecrets(ctx, `select `+secretColumns+` from build_secrets
		where workspace_id = $1 and repository_github_id = $2 order by kind, name`, workspaceID, repositoryGitHubID)
}

func (p *Postgres) AllBuildSecrets(ctx context.Context) ([]BuildSecret, error) {
	return p.querySecrets(ctx, `select `+secretColumns+` from build_secrets order by id`)
}

func (p *Postgres) ExpiringBuildSecrets(ctx context.Context, now, before time.Time) ([]BuildSecret, error) {
	return p.querySecrets(ctx, `select `+secretColumns+` from build_secrets where expires_at > $1 and expires_at <= $2 order by id`, now, before)
}

func (p *Postgres) ReplaceBuildSecretCiphertext(ctx context.Context, old []byte, s BuildSecret) error {
	_, err := p.pool.Exec(ctx, `
		update build_secrets set ciphertext = $3, key_id = $4, wrapped_key = $5 where id = $1 and ciphertext = $2`, s.ID, old, s.Ciphertext, s.KeyID, s.WrappedKey)
	return err
}

func (p *Postgres) DeleteBuildSecret(ctx context.Context, workspaceID, id int64) (BuildSecret, error) {
	return scanSecret(p.pool.QueryRow(ctx, `delete from build_secrets where id = $1 and workspace_id = $2 returning `+secretColumns, id, workspaceID))
}

// buildRunnerID names the machine of a build. It matches the SQL in
// LaunchNextBuild.
func buildRunnerID(id int64, suffix string) string {
	return "labic-build-" + strconv.FormatInt(id, 10) + "-" + suffix
}
