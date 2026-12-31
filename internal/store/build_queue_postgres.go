package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

type querier interface {
	rowQuerier
	rowsQuerier
}

// buildQueue reads the queue of one workspace, or of all of them for a zero id.
func buildQueue(ctx context.Context, q querier, os string, pool BuildPool, workspaceID int64) (BuildQueue, error) {
	var queue BuildQueue
	if err := q.QueryRow(ctx, `
		select (select count(*) from builds where pool = 'platform' and host_id is not null and host_os = $1 and status in ('launching', 'running'))
			+ case when $1 = '`+OSLinux+`' then (select count(*) from build_machines where deleted_at is null) else 0 end`, os).Scan(&queue.Machines); err != nil {
		return BuildQueue{}, err
	}
	rows, err := q.Query(ctx, `
		with running as (
			select workspace_id, count(*) as builds from builds where status in ('launching', 'running') group by workspace_id
		), waiting as (
			select workspace_id, array_agg(id order by id) as ids, array_agg(max_minutes order by id) as minutes, array_agg(not_before order by id) as not_before
			from builds where status = 'queued' and host_os = $1 and pool = $2 and ($3::bigint = 0 or workspace_id = $3) group by workspace_id
		)
		select `+workspaceColumns+`, coalesce(running.builds, 0), w.last_launch_at, waiting.ids, waiting.minutes, waiting.not_before
		from waiting join workspaces w on w.id = waiting.workspace_id and w.deleted_at is null left join running on running.workspace_id = w.id order by w.id`, os, string(pool), workspaceID)
	if err != nil {
		return BuildQueue{}, err
	}
	queue.Workspaces, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (WaitingWorkspace, error) {
		var w WaitingWorkspace
		var last *time.Time
		var ids, minutes []int64
		var notBefore []*time.Time
		if err := row.Scan(append(workspaceFields(&w.Workspace), &w.Running, &last, &ids, &minutes, &notBefore)...); err != nil {
			return w, err
		}
		if last != nil {
			w.LastLaunch = *last
		}
		for i, id := range ids {
			w.Builds = append(w.Builds, WaitingBuild{ID: id, MaxMinutes: minutes[i], NotBefore: notBefore[i]})
		}
		return w, nil
	})
	return queue, err
}

func (p *Postgres) BuildQueue(ctx context.Context, os string, pool BuildPool, workspaceID int64) (BuildQueue, error) {
	return buildQueue(ctx, p.pool, os, pool, workspaceID)
}

// launch chooses and marks the next build under launchLock, so launches of several processes see each other's result. It locks the build before its workspace, as FinishBuild and SetSigningPause do.
func (p *Postgres) launch(ctx context.Context, workspaceID int64, hostID *int64, os string, pool BuildPool, l Launch, now time.Time) (Build, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return Build{}, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock($1)`, launchLock); err != nil {
		return Build{}, err
	}
	for {
		b, err := launchNext(ctx, tx, workspaceID, hostID, os, pool, l, now)
		if errors.Is(err, errTaken) {
			continue
		}
		if err != nil {
			return Build{}, err
		}
		return b, tx.Commit(ctx)
	}
}

// errTaken reports a build that was cancelled, or whose workspace was deleted, between the choice and the launch.
var errTaken = errors.New("the build is not queued any more")

func launchNext(ctx context.Context, tx pgx.Tx, workspaceID int64, hostID *int64, os string, pool BuildPool, l Launch, now time.Time) (Build, error) {
	var paused bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from build_pause where reason <> '')`).Scan(&paused); err != nil {
		return Build{}, err
	}
	if paused {
		return Build{}, ErrNotFound
	}
	queue, err := buildQueue(ctx, tx, os, pool, workspaceID)
	if err != nil {
		return Build{}, err
	}
	candidates := queue.ready(l, pool, now)
	if hostID == nil && hasBudget(candidates) {
		use, err := machineUse(ctx, tx, now)
		if err != nil {
			return Build{}, err
		}
		candidates = withinBudget(candidates, use.Reserved, now)
	}
	next, ok := first(candidates)
	if !ok {
		return Build{}, ErrNotFound
	}
	b, err := scanBuild(tx.QueryRow(ctx, `
		update builds set status = 'launching', launch_token_hash = $2, launched_at = $4, host_id = $5, runner_id = 'labic-build-' || id || '-' || $3::text
		where id = $1 and status = 'queued' and exists (select 1 from workspaces w where w.id = builds.workspace_id and w.deleted_at is null) returning `+buildColumns, next.build.ID, l.TokenHash, l.RunnerSuffix, now, hostID))
	if errors.Is(err, ErrNotFound) {
		return Build{}, errTaken
	}
	if err != nil {
		return Build{}, err
	}
	if _, err := tx.Exec(ctx, `update workspaces set last_launch_at = $2 where id = $1`, b.WorkspaceID, now); err != nil {
		return Build{}, err
	}
	if hostID == nil {
		if _, err := tx.Exec(ctx, `insert into build_machines (name, build_id, created_at) values ($1, $2, $3)`, b.RunnerID, b.ID, now); err != nil {
			return Build{}, err
		}
	}
	return b, nil
}
