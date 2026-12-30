package store

import (
	"context"
	"slices"
	"time"
)

func (p *Postgres) BuildLogState(ctx context.Context, buildID, afterID int64) (BuildStatus, bool, error) {
	var status BuildStatus
	var more bool
	err := p.pool.QueryRow(ctx, `
		select status, exists (select 1 from build_logs where build_id = $1 and id > $2) from builds where id = $1`, buildID, afterID).Scan(&status, &more)
	return status, more, notFound(err)
}

func (p *Postgres) BuildLogsBefore(ctx context.Context, buildID, beforeID int64, limit int) ([]BuildLogLine, error) {
	lines, err := p.queryLogLines(ctx, `
		select id, line from build_logs where build_id = $1 and ($2::bigint = 0 or id < $2) order by id desc limit $3`, buildID, beforeID, limit)
	slices.Reverse(lines)
	return lines, err
}

func (p *Postgres) SetBuildFailure(ctx context.Context, buildID, fromID, toID int64) error {
	_, err := p.pool.Exec(ctx, `update builds set failure_from = $2, failure_to = $3 where id = $1`, buildID, fromID, toID)
	return err
}

func (p *Postgres) BuildFailureLines(ctx context.Context, buildID int64) ([]BuildLogLine, error) {
	return p.queryLogLines(ctx, `
		select l.id, l.line from build_logs l join builds b on b.id = l.build_id
		where l.build_id = $1 and l.id between b.failure_from and b.failure_to order by l.id`, buildID)
}

func (p *Postgres) BuildMinutesSince(ctx context.Context, since time.Time) (int64, error) {
	var minutes int64
	err := p.pool.QueryRow(ctx, `select coalesce(sum(billed_minutes), 0)::bigint from builds where created_at >= $1`, since).Scan(&minutes)
	return minutes, err
}
