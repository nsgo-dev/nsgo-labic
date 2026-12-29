package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

func (p *Postgres) RecordIgnoredJob(ctx context.Context, job IgnoredJob, now time.Time) error {
	_, err := p.pool.Exec(ctx, `
		insert into ignored_jobs (github_job_id, user_id, installation_github_id, repository, job_name, labels, reason, first_seen_at, last_seen_at, occurrences)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $8, 1)
		on conflict (github_job_id) do update
		set last_seen_at = excluded.last_seen_at,
		    occurrences = ignored_jobs.occurrences + 1,
		    job_name = excluded.job_name,
		    labels = excluded.labels,
		    reason = excluded.reason,
		    user_id = coalesce(excluded.user_id, ignored_jobs.user_id)`,
		job.GitHubJobID, job.UserID, job.InstallationGitHubID, job.Repository, job.JobName, job.Labels, job.Reason, now)
	return err
}

func (p *Postgres) IgnoredJobsByUser(ctx context.Context, userID int64, limit int) ([]IgnoredJob, error) {
	if limit <= 0 {
		limit = 10
	}
	rows, err := p.pool.Query(ctx, `
		select id, github_job_id, user_id, installation_github_id, repository, job_name, labels,
		       reason, first_seen_at, last_seen_at, occurrences
		from ignored_jobs where user_id = $1
		order by last_seen_at desc, id desc limit $2`, userID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []IgnoredJob{}
	for rows.Next() {
		var job IgnoredJob
		if err := rows.Scan(&job.ID, &job.GitHubJobID, &job.UserID, &job.InstallationGitHubID,
			&job.Repository, &job.JobName, &job.Labels, &job.Reason,
			&job.FirstSeenAt, &job.LastSeenAt, &job.Occurrences); err != nil {
			return nil, err
		}
		out = append(out, job)
	}
	return out, rows.Err()
}

func (p *Postgres) PruneIgnoredJobs(ctx context.Context, before time.Time) (int64, error) {
	tag, err := p.pool.Exec(ctx, `delete from ignored_jobs where last_seen_at < $1`, before)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

func (p *Postgres) UserIDByInstallationGitHubID(ctx context.Context, githubID int64) (int64, error) {
	var userID int64
	err := p.pool.QueryRow(ctx, `select user_id from installations where github_id = $1 and user_id is not null`, githubID).Scan(&userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrNotFound
	}
	return userID, err
}
