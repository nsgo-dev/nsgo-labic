package store

import "context"

func (p *Postgres) AgentsPageByUser(ctx context.Context, userID int64, limit, offset int) ([]Agent, int, error) {
	var total int
	if err := p.pool.QueryRow(ctx,
		`select count(*) from agents where user_id = $1 and revoked_at is null`, userID).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := p.pool.Query(ctx,
		agentSelect+` where a.user_id = $1 and a.revoked_at is null order by a.id desc limit $2 offset $3`,
		userID, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []Agent{}
	for rows.Next() {
		agent, err := scanAgent(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, agent)
	}
	return out, total, rows.Err()
}

func (p *Postgres) JobsPageByUser(ctx context.Context, userID int64, limit, offset int) ([]Job, int, error) {
	var total int
	if err := p.pool.QueryRow(ctx, `select count(*) from jobs where user_id = $1`, userID).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := p.pool.Query(ctx,
		jobSelect+` where j.user_id = $1 order by j.id desc limit $2 offset $3`, userID, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []Job{}
	for rows.Next() {
		job, err := scanJob(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, job)
	}
	return out, total, rows.Err()
}

func (p *Postgres) ActiveJobsByUser(ctx context.Context, userID int64) ([]Job, error) {
	rows, err := p.pool.Query(ctx,
		jobSelect+` where j.user_id = $1 and j.status in ('accepted', 'running') order by j.id desc`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Job{}
	for rows.Next() {
		job, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, job)
	}
	return out, rows.Err()
}

func (p *Postgres) AuditPageByUser(ctx context.Context, userID int64, limit, offset int) ([]AuditEvent, int, error) {
	var total int
	if err := p.pool.QueryRow(ctx, `select count(*) from audit_events where user_id = $1`, userID).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := p.pool.Query(ctx, `
		select id, user_id, action, subject, created_at
		from audit_events where user_id = $1 order by id desc limit $2 offset $3`, userID, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []AuditEvent{}
	for rows.Next() {
		var e AuditEvent
		if err := rows.Scan(&e.ID, &e.UserID, &e.Action, &e.Subject, &e.CreatedAt); err != nil {
			return nil, 0, err
		}
		out = append(out, e)
	}
	return out, total, rows.Err()
}

func (p *Postgres) JobLedgerPage(ctx context.Context, jobID int64, limit, offset int) ([]JobLedgerEntry, int, error) {
	var total int
	if err := p.pool.QueryRow(ctx, `select count(*) from job_ledger where job_id = $1`, jobID).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := p.pool.Query(ctx, `
		select id, job_id, agent_id, event, runner_name, result, message, event_key,
		       occurred_at, created_at
		from job_ledger where job_id = $1 order by id limit $2 offset $3`, jobID, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []JobLedgerEntry{}
	for rows.Next() {
		var entry JobLedgerEntry
		if err := rows.Scan(&entry.ID, &entry.JobID, &entry.AgentID, &entry.Event, &entry.RunnerName,
			&entry.Result, &entry.Message, &entry.EventKey, &entry.OccurredAt, &entry.CreatedAt); err != nil {
			return nil, 0, err
		}
		out = append(out, entry)
	}
	return out, total, rows.Err()
}
