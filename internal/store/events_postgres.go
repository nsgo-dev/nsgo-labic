package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

func (p *Postgres) InsertPush(ctx context.Context, push PushEvent) (bool, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `
		insert into webhook_deliveries (delivery_id, event, received_at) values ($1, 'push', $2)
		on conflict (delivery_id) do nothing`, push.DeliveryID, push.ReceivedAt)
	if err != nil || tag.RowsAffected() == 0 {
		return false, err
	}
	_, err = tx.Exec(ctx, `
		insert into push_events (delivery_id, repository_github_id, installation_github_id, full_name, private, default_branch, ref_kind, ref, commit_sha, received_at, next_attempt_at)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $10)`,
		push.DeliveryID, push.RepositoryGitHubID, push.InstallationGitHubID, push.Repository, push.Private, push.DefaultBranch, push.RefKind, push.Ref, push.CommitSHA, push.ReceivedAt)
	if err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}

func (p *Postgres) ClaimPush(ctx context.Context, now, until time.Time) (PushEvent, error) {
	var e PushEvent
	err := p.pool.QueryRow(ctx, `
		update push_events set next_attempt_at = $2, attempts = attempts + 1
		where delivery_id = (select delivery_id from push_events where next_attempt_at <= $1 order by next_attempt_at, delivery_id limit 1 for update skip locked)
		returning delivery_id, repository_github_id, installation_github_id, full_name, private, default_branch, ref_kind, ref, commit_sha, received_at, attempts`, now, until).Scan(
		&e.DeliveryID, &e.RepositoryGitHubID, &e.InstallationGitHubID, &e.Repository, &e.Private, &e.DefaultBranch, &e.RefKind, &e.Ref, &e.CommitSHA, &e.ReceivedAt, &e.Attempts)
	return e, notFound(err)
}

func (p *Postgres) RetryPush(ctx context.Context, deliveryID string, at time.Time) error {
	_, err := p.pool.Exec(ctx, `update push_events set next_attempt_at = $2 where delivery_id = $1`, deliveryID, at)
	return err
}

func (p *Postgres) FinishPush(ctx context.Context, deliveryID string) error {
	_, err := p.pool.Exec(ctx, `delete from push_events where delivery_id = $1`, deliveryID)
	return err
}

func (p *Postgres) TriggersRun(ctx context.Context, deliveryID string) ([]int64, error) {
	rows, err := p.pool.Query(ctx, `select trigger_id from trigger_runs where delivery_id = $1`, deliveryID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int64])
}

func (p *Postgres) RefusePush(ctx context.Context, push PushEvent, t BuildTrigger, refusal Refusal, now time.Time) (bool, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `
		insert into trigger_runs (delivery_id, trigger_id, workspace_id, repository, ref_kind, ref, commit_sha, app_dir, target, channel, code, reason, created_at)
		select $1, $2, id, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13 from workspaces where id = $3 and deleted_at is null for share
		on conflict (delivery_id, trigger_id) do nothing`,
		push.DeliveryID, t.ID, t.WorkspaceID, push.Repository, push.RefKind, push.Ref, push.CommitSHA, t.AppDir, t.Target, t.Channel, string(refusal.Code), refusal.Reason, now)
	if err != nil || tag.RowsAffected() == 0 {
		return false, err
	}
	if refusal.CommitStatus != "" {
		// A build of the same target and commit says more than a refusal.
		_, err := tx.Exec(ctx, `
			insert into commit_statuses (workspace_id, repository_github_id, installation_github_id, repository, commit_sha, context, state, since, next_attempt_at)
			values ($1, $2, $3, $4, $5, $6, '', $7, $7)
			on conflict (repository_github_id, commit_sha, context) do nothing`,
			t.WorkspaceID, push.RepositoryGitHubID, push.InstallationGitHubID, push.Repository, push.CommitSHA, refusal.CommitStatus, now)
		if err != nil {
			return false, err
		}
	}
	return true, tx.Commit(ctx)
}

// runTrigger records that a push starts a build. It returns ErrConflict when the trigger already ran for the delivery.
func runTrigger(ctx context.Context, tx pgx.Tx, b Build, now time.Time) error {
	if b.DeliveryID == "" {
		return nil
	}
	tag, err := tx.Exec(ctx, `
		insert into trigger_runs (delivery_id, trigger_id, workspace_id, repository, ref_kind, ref, commit_sha, app_dir, target, channel, created_at)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
		on conflict (delivery_id, trigger_id) do nothing`,
		b.DeliveryID, b.TriggerID, b.WorkspaceID, b.Repository, b.RefKind, b.Ref, b.CommitSHA, b.AppDir, b.Target, b.Channel, now)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrConflict
	}
	return err
}

// linkBuild gives a new build its place in the run of its trigger and in the statuses of its commit.
func linkBuild(ctx context.Context, tx pgx.Tx, id int64, b Build, now time.Time) error {
	if b.DeliveryID != "" {
		if _, err := tx.Exec(ctx, `update trigger_runs set build_id = $3 where delivery_id = $1 and trigger_id = $2`, b.DeliveryID, b.TriggerID, id); err != nil {
			return err
		}
	}
	if b.CommitStatus == "" {
		return nil
	}
	_, err := tx.Exec(ctx, `
		insert into commit_statuses as s (workspace_id, build_id, repository_github_id, installation_github_id, repository, commit_sha, context, state, since, next_attempt_at)
		values ($1, $2, $3, $4, $5, $6, $7, 'queued', $8, $8)
		on conflict (repository_github_id, commit_sha, context) do update
		set workspace_id = excluded.workspace_id, build_id = excluded.build_id, installation_github_id = excluded.installation_github_id,
		    repository = excluded.repository, state = excluded.state, since = excluded.since, attempts = 0, next_attempt_at = excluded.next_attempt_at
		where s.build_id is null or s.build_id < excluded.build_id`,
		b.WorkspaceID, id, b.RepositoryGitHubID, b.InstallationGitHubID, b.Repository, b.CommitSHA, b.CommitStatus, now)
	return err
}

// endStatus makes the result of a build due for GitHub.
func endStatus(ctx context.Context, tx pgx.Tx, id int64, status BuildStatus, now time.Time) error {
	_, err := tx.Exec(ctx, `update commit_statuses set state = $2, since = $3, attempts = 0, next_attempt_at = $3 where build_id = $1`, id, string(status), now)
	return err
}

func (p *Postgres) RefusedPushes(ctx context.Context, workspaceID int64, limit int) ([]RefusedPush, error) {
	rows, err := p.pool.Query(ctx, `
		select trigger_id, repository, ref_kind, ref, commit_sha, app_dir, target, channel, code, reason, created_at
		from trigger_runs where workspace_id = $1 and build_id is null order by created_at desc, trigger_id desc limit $2`, workspaceID, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[RefusedPush])
}

func (p *Postgres) ClaimCommitStatus(ctx context.Context, now, until time.Time) (CommitStatus, error) {
	var s CommitStatus
	err := p.pool.QueryRow(ctx, `
		update commit_statuses set claimed_until = $2, attempts = attempts + 1
		where id = (select id from commit_statuses where next_attempt_at <= $1 and (claimed_until is null or claimed_until <= $1)
			order by next_attempt_at, id limit 1 for update skip locked)
		returning id, coalesce(build_id, 0), repository_github_id, installation_github_id, repository, commit_sha, context, state,
			coalesce((select signing from builds where builds.id = commit_statuses.build_id), ''), since, attempts`, now, until).Scan(
		&s.ID, &s.BuildID, &s.RepositoryGitHubID, &s.InstallationGitHubID, &s.Repository, &s.CommitSHA, &s.Context, &s.State, &s.Signing, &s.Since, &s.Attempts)
	return s, notFound(err)
}

func (p *Postgres) ReleaseCommitStatus(ctx context.Context, status CommitStatus, next *time.Time) error {
	_, err := p.pool.Exec(ctx, `
		update commit_statuses set claimed_until = null,
			next_attempt_at = case when coalesce(build_id, 0) = $2 and state = $3 then $4::timestamptz else next_attempt_at end
		where id = $1`, status.ID, status.BuildID, string(status.State), next)
	return err
}

func (p *Postgres) SetCommitStatuses(ctx context.Context, workspaceID, repositoryGitHubID int64, allowed bool) error {
	return p.execOne(ctx, `update workspace_repositories set commit_statuses = $3 where workspace_id = $1 and repository_github_id = $2`, workspaceID, repositoryGitHubID, allowed)
}

func (p *Postgres) PruneEvents(ctx context.Context, unsent, done time.Time) error {
	for _, step := range []struct {
		sql string
		at  time.Time
	}{
		{`update notifications set next_attempt_at = null, body = '' where next_attempt_at is not null and created_at < $1`, unsent},
		{`delete from notifications where created_at < $1`, done},
		{`update device_messages set next_attempt_at = null where next_attempt_at is not null and created_at < $1`, unsent},
		{`delete from device_messages where created_at < $1`, done},
		{`delete from commit_statuses where since < $1`, done},
		{`delete from trigger_runs where created_at < $1`, done},
	} {
		if _, err := p.pool.Exec(ctx, step.sql, step.at); err != nil {
			return err
		}
	}
	return nil
}
