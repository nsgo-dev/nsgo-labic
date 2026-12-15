package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

func (p *Postgres) AppendJobLogs(ctx context.Context, jobID, agentID int64, runnerName, logFile string, startOffset int64, lines []string, now time.Time) (int, error) {
	inserted := 0
	for i, text := range lines {
		tag, err := p.pool.Exec(ctx, `
			insert into job_logs (job_id, agent_id, runner_name, log_file, start_offset, line_no, text, created_at)
			values ($1, $2, $3, $4, $5, $6, $7, $8)
			on conflict (agent_id, runner_name, log_file, start_offset, line_no) do nothing`,
			jobID, agentID, runnerName, logFile, startOffset, i, text, now)
		if err != nil {
			return inserted, err
		}
		inserted += int(tag.RowsAffected())
	}
	return inserted, nil
}

func (p *Postgres) LatestJobByRunnerName(ctx context.Context, agentID int64, runnerName string) (Job, error) {
	return scanJob(p.pool.QueryRow(ctx,
		jobSelect+` where j.agent_id = $1 and j.runner_name = $2 order by j.id desc limit 1`,
		agentID, runnerName))
}

func (p *Postgres) JobLogTail(ctx context.Context, jobID int64, limit int) ([]JobLogLine, error) {
	if limit <= 0 {
		limit = 200
	}
	rows, err := p.pool.Query(ctx, `
		select id, job_id, agent_id, runner_name, log_file, start_offset, line_no, text, created_at
		from job_logs where job_id = $1 order by id desc limit $2`, jobID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []JobLogLine{}
	for rows.Next() {
		line, err := scanJobLog(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, line)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, nil
}

func (p *Postgres) JobLogsAfter(ctx context.Context, jobID, afterID int64, limit int) ([]JobLogLine, error) {
	if limit <= 0 {
		limit = 500
	}
	rows, err := p.pool.Query(ctx, `
		select id, job_id, agent_id, runner_name, log_file, start_offset, line_no, text, created_at
		from job_logs where job_id = $1 and id > $2 order by id limit $3`, jobID, afterID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []JobLogLine{}
	for rows.Next() {
		line, err := scanJobLog(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, line)
	}
	return out, rows.Err()
}

func scanJobLog(row pgx.Row) (JobLogLine, error) {
	var line JobLogLine
	err := row.Scan(&line.ID, &line.JobID, &line.AgentID, &line.RunnerName, &line.LogFile,
		&line.StartOffset, &line.LineNo, &line.Text, &line.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return JobLogLine{}, ErrNotFound
	}
	return line, err
}

func (p *Postgres) TrimJobLogs(ctx context.Context, jobID int64, maxLines int) error {
	if maxLines <= 0 {
		return nil
	}
	_, err := p.pool.Exec(ctx, `
		delete from job_logs
		where job_id = $1 and id not in (
			select id from job_logs where job_id = $1 order by id desc limit $2
		)`, jobID, maxLines)
	return err
}

func (p *Postgres) PruneJobLogs(ctx context.Context, before time.Time) (int64, error) {
	tag, err := p.pool.Exec(ctx, `delete from job_logs where created_at < $1`, before)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}
