package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

const jobSelect = `
	select j.id, j.github_job_id, j.run_id, j.user_id, j.repository_id, p.full_name,
	       j.installation_github_id, j.workflow_name, j.job_name, j.labels, j.runner_class, j.status,
	       j.conclusion, j.agent_id, coalesce(a.name, ''), j.runner_name,
	       j.accepted_at, j.started_at, j.finished_at, j.billed_minutes, j.billed_credits,
	       j.created_at, j.updated_at,
	       (select count(*) from job_ledger l where l.job_id = j.id),
	       coalesce((select l.event from job_ledger l where l.job_id = j.id order by l.id desc limit 1), '')
	from jobs j
	join repositories p on p.id = j.repository_id
	left join agents a on a.id = j.agent_id`

func scanJob(row pgx.Row) (Job, error) {
	var job Job
	var state string
	err := row.Scan(&job.ID, &job.GitHubJobID, &job.RunID, &job.UserID, &job.RepositoryID,
		&job.RepositoryFullName, &job.InstallationGitHubID, &job.WorkflowName, &job.JobName,
		&job.Labels, &job.RunnerClass, &state, &job.Conclusion, &job.AgentID, &job.AgentName, &job.RunnerName,
		&job.AcceptedAt, &job.StartedAt, &job.FinishedAt, &job.BilledMinutes, &job.BilledCredits,
		&job.CreatedAt, &job.UpdatedAt,
		&job.LedgerCount, &job.LastLedger)
	if errors.Is(err, pgx.ErrNoRows) {
		return Job{}, ErrNotFound
	}
	if err != nil {
		return Job{}, err
	}
	job.State = JobState(state)
	return job, nil
}

func (p *Postgres) jobByID(ctx context.Context, id int64) (Job, error) {
	return scanJob(p.pool.QueryRow(ctx, jobSelect+` where j.id = $1`, id))
}

func (p *Postgres) RepositoryOwner(ctx context.Context, fullName string, installationGitHubID int64) (Repository, int64, error) {
	var repo Repository
	var userID int64
	err := p.pool.QueryRow(ctx, `
		select r.id, r.installation_id, r.github_id, r.full_name, r.private, u.active, i.user_id
		from repositories r
		join installations i on i.id = r.installation_id
		join user_repositories u on u.repository_id = r.id and u.user_id = i.user_id
		where r.full_name = $1 and i.github_id = $2`,
		fullName, installationGitHubID).
		Scan(&repo.ID, &repo.InstallationID, &repo.GitHubID, &repo.FullName, &repo.Private, &repo.Active, &userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return Repository{}, 0, ErrNotFound
	}
	return repo, userID, err
}

func (p *Postgres) RepositoryDispatch(ctx context.Context, fullName string) (Repository, int64, int64, error) {
	var repo Repository
	var ownerID, installationGitHubID int64
	err := p.pool.QueryRow(ctx, `
		select r.id, r.installation_id, r.github_id, r.full_name, r.private, coalesce(u.active, false), coalesce(i.user_id, 0), i.github_id
		from repositories r
		join installations i on i.id = r.installation_id
		left join user_repositories u on u.repository_id = r.id and u.user_id = i.user_id
		where r.full_name = $1
		order by u.user_id nulls last, r.id limit 1`, fullName).
		Scan(&repo.ID, &repo.InstallationID, &repo.GitHubID, &repo.FullName, &repo.Private, &repo.Active, &ownerID, &installationGitHubID)
	if errors.Is(err, pgx.ErrNoRows) {
		return Repository{}, 0, 0, ErrNotFound
	}
	return repo, ownerID, installationGitHubID, err
}

func (p *Postgres) PendingJobUserIDs(ctx context.Context) ([]int64, error) {
	rows, err := p.pool.Query(ctx, `select distinct user_id from jobs where status = 'pending' order by user_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []int64{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

func (p *Postgres) JobRecord(ctx context.Context, id int64) (Job, error) {
	return p.jobByID(ctx, id)
}

func (p *Postgres) RepositoryForUser(ctx context.Context, userID int64, fullName string) (Repository, int64, error) {
	var repo Repository
	var installationGitHubID int64
	err := p.pool.QueryRow(ctx, `
		select r.id, r.installation_id, r.github_id, r.full_name, r.private, u.active, i.github_id
		from repositories r
		join installations i on i.id = r.installation_id
		join user_repositories u on u.repository_id = r.id and u.user_id = i.user_id
		where r.full_name = $1 and i.user_id = $2`,
		fullName, userID).
		Scan(&repo.ID, &repo.InstallationID, &repo.GitHubID, &repo.FullName, &repo.Private, &repo.Active, &installationGitHubID)
	if errors.Is(err, pgx.ErrNoRows) {
		return Repository{}, 0, ErrNotFound
	}
	return repo, installationGitHubID, err
}

func (p *Postgres) JobByRunnerName(ctx context.Context, runnerName string) (Job, error) {
	return scanJob(p.pool.QueryRow(ctx,
		jobSelect+` where j.runner_name = $1 and j.status in ('accepted', 'running')
		order by j.id desc limit 1`, runnerName))
}

func (p *Postgres) UpsertJob(ctx context.Context, job Job, now time.Time) (Job, error) {
	var id int64
	err := p.pool.QueryRow(ctx, `
		insert into jobs (github_job_id, run_id, user_id, repository_id, installation_github_id,
		                  workflow_name, job_name, labels, runner_class, status, created_at, updated_at)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, 'pending', $10, $10)
		on conflict (github_job_id) do update
		set run_id = excluded.run_id,
		    workflow_name = excluded.workflow_name,
		    job_name = excluded.job_name,
		    labels = excluded.labels,
		    runner_class = excluded.runner_class,
		    updated_at = excluded.updated_at
		returning id`,
		job.GitHubJobID, job.RunID, job.UserID, job.RepositoryID, job.InstallationGitHubID,
		job.WorkflowName, job.JobName, job.Labels, job.RunnerClass, now).Scan(&id)
	if err != nil {
		return Job{}, err
	}
	return p.jobByID(ctx, id)
}

func (p *Postgres) JobByGitHubID(ctx context.Context, githubJobID int64) (Job, error) {
	return scanJob(p.pool.QueryRow(ctx, jobSelect+` where j.github_job_id = $1`, githubJobID))
}

func (p *Postgres) JobByID(ctx context.Context, userID, id int64) (Job, error) {
	return scanJob(p.pool.QueryRow(ctx, jobSelect+` where j.id = $1 and j.user_id = $2`, id, userID))
}

func (p *Postgres) JobsByUser(ctx context.Context, userID int64, limit int) ([]Job, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := p.pool.Query(ctx,
		jobSelect+` where j.user_id = $1 order by j.id desc limit $2`, userID, limit)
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

func (p *Postgres) PendingJobs(ctx context.Context, userID int64) ([]Job, error) {
	rows, err := p.pool.Query(ctx,
		jobSelect+` where j.user_id = $1 and j.status = 'pending' order by j.id`, userID)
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

func (p *Postgres) AcceptJob(ctx context.Context, id, agentID int64, now time.Time) (Job, bool, error) {
	var accepted int64
	err := p.pool.QueryRow(ctx, `
		update jobs set status = 'accepted', agent_id = $2, accepted_at = $3, updated_at = $3
		where id = $1 and status = 'pending' and agent_id is null
		returning id`, id, agentID, now).Scan(&accepted)
	if errors.Is(err, pgx.ErrNoRows) {
		return Job{}, false, nil
	}
	if err != nil {
		return Job{}, false, err
	}
	job, err := p.jobByID(ctx, accepted)
	return job, true, err
}

func (p *Postgres) ReleaseJobIfAccepted(ctx context.Context, id int64, now time.Time) (bool, error) {
	tag, err := p.pool.Exec(ctx, `
		update jobs
		set status = 'pending', agent_id = null, accepted_at = null, runner_name = '', updated_at = $2
		where id = $1 and status = 'accepted'`, id, now)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

func (p *Postgres) SetJobAgent(ctx context.Context, id, agentID int64) error {
	_, err := p.pool.Exec(ctx,
		`update jobs set agent_id = $2, updated_at = now() where id = $1 and agent_id is null`,
		id, agentID)
	return err
}

func (p *Postgres) SetJobRunner(ctx context.Context, id int64, runnerName string) error {
	_, err := p.pool.Exec(ctx,
		`update jobs set runner_name = $2, updated_at = now() where id = $1`,
		id, runnerName)
	return err
}

func (p *Postgres) StartJob(ctx context.Context, githubJobID int64, runnerName string, now time.Time) (Job, error) {
	var id int64
	err := p.pool.QueryRow(ctx, `
		update jobs
		set status = 'running',
		    runner_name = coalesce(nullif($2, ''), runner_name),
		    started_at = coalesce(started_at, $3),
		    updated_at = $3
		where github_job_id = $1 and status in ('pending', 'accepted', 'running')
		returning id`, githubJobID, runnerName, now).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return Job{}, ErrNotFound
	}
	if err != nil {
		return Job{}, err
	}
	return p.jobByID(ctx, id)
}

func (p *Postgres) FinishJob(ctx context.Context, githubJobID int64, state JobState, conclusion string, now time.Time) (Job, error) {
	var id int64
	err := p.pool.QueryRow(ctx, `
		update jobs
		set status = $2, conclusion = $3, finished_at = coalesce(finished_at, $4), updated_at = $4
		where github_job_id = $1
		returning id`, githubJobID, string(state), conclusion, now).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return Job{}, ErrNotFound
	}
	if err != nil {
		return Job{}, err
	}
	return p.jobByID(ctx, id)
}

func (p *Postgres) StaleJobs(ctx context.Context, before time.Time, limit int) ([]Job, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := p.pool.Query(ctx, jobSelect+`
		where j.runner_class = '' and j.status in ('accepted', 'running')
		  and coalesce(j.started_at, j.accepted_at) is not null
		  and coalesce(j.started_at, j.accepted_at) < $1
		order by j.id limit $2`, before, limit)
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

func (p *Postgres) FailAgentJobs(ctx context.Context, agentID int64, now time.Time) ([]int64, error) {
	rows, err := p.pool.Query(ctx, `
		update jobs
		set status = 'failed', conclusion = 'agent_revoked', finished_at = $2, updated_at = $2
		where agent_id = $1 and status in ('accepted', 'running')
		returning id`, agentID, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []int64{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (p *Postgres) AddJobLedger(ctx context.Context, entry JobLedgerEntry) (bool, error) {
	var id int64
	err := p.pool.QueryRow(ctx, `
		insert into job_ledger (job_id, agent_id, event, runner_name, result, message, event_key, occurred_at)
		values ($1, $2, $3, $4, $5, $6, $7, $8)
		on conflict (agent_id, event_key) where event_key <> '' do nothing
		returning id`,
		entry.JobID, entry.AgentID, entry.Event, entry.RunnerName, entry.Result,
		entry.Message, entry.EventKey, entry.OccurredAt).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func (p *Postgres) JobLedger(ctx context.Context, jobID int64) ([]JobLedgerEntry, error) {
	rows, err := p.pool.Query(ctx, `
		select id, job_id, agent_id, event, runner_name, result, message, event_key,
		       occurred_at, created_at
		from job_ledger where job_id = $1 order by id`, jobID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []JobLedgerEntry{}
	for rows.Next() {
		var entry JobLedgerEntry
		if err := rows.Scan(&entry.ID, &entry.JobID, &entry.AgentID, &entry.Event, &entry.RunnerName,
			&entry.Result, &entry.Message, &entry.EventKey, &entry.OccurredAt, &entry.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, entry)
	}
	return out, rows.Err()
}

func (p *Postgres) HasWebhookDelivery(ctx context.Context, deliveryID string) (bool, error) {
	var found bool
	err := p.pool.QueryRow(ctx, `select exists (select 1 from webhook_deliveries where delivery_id = $1)`, deliveryID).Scan(&found)
	return found, err
}

func (p *Postgres) InsertWebhookDelivery(ctx context.Context, deliveryID, event string, now time.Time) (bool, error) {
	tag, err := p.pool.Exec(ctx, `
		insert into webhook_deliveries (delivery_id, event, received_at) values ($1, $2, $3)
		on conflict (delivery_id) do nothing`, deliveryID, event, now)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

func (p *Postgres) PruneWebhookDeliveries(ctx context.Context, before time.Time) (int64, error) {
	tag, err := p.pool.Exec(ctx, `delete from webhook_deliveries where received_at < $1`, before)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}
