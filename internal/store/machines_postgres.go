package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const machineSelect = `
	select m.id, m.name, m.class, m.user_id, m.repository_id, r.full_name, m.installation_github_id,
	       m.project, m.zone, m.machine_type, m.runner_id, m.github_job_id, m.state, m.reason, m.created_at,
	       m.launched_at, m.started_at, m.ended_at, m.expires_at, m.instance_deleted_at, m.runner_removed_at
	from runner_machines m
	join repositories r on r.id = m.repository_id`

func scanMachine(row pgx.Row) (Machine, error) {
	var m Machine
	err := row.Scan(&m.ID, &m.Name, &m.Class, &m.UserID, &m.RepositoryID, &m.RepositoryFullName, &m.InstallationGitHubID,
		&m.Project, &m.Zone, &m.MachineType, &m.RunnerID, &m.GitHubJobID, &m.State, &m.Reason, &m.CreatedAt,
		&m.LaunchedAt, &m.StartedAt, &m.EndedAt, &m.ExpiresAt, &m.InstanceDeletedAt, &m.RunnerRemovedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Machine{}, ErrNotFound
	}
	return m, err
}

func (p *Postgres) CreateMachine(ctx context.Context, m Machine) (Machine, error) {
	var id int64
	err := p.pool.QueryRow(ctx, `
		insert into runner_machines (name, class, user_id, repository_id, installation_github_id, project, created_at)
		values ($1, $2, $3, $4, $5, $6, $7)
		returning id`, m.Name, m.Class, m.UserID, m.RepositoryID, m.InstallationGitHubID, m.Project, m.CreatedAt).Scan(&id)
	var failure *pgconn.PgError
	if errors.As(err, &failure) && failure.Code == "23505" {
		return Machine{}, ErrConflict
	}
	if err != nil {
		return Machine{}, err
	}
	return scanMachine(p.pool.QueryRow(ctx, machineSelect+` where m.id = $1`, id))
}

func (p *Postgres) UpdateMachine(ctx context.Context, id int64, change func(*Machine) bool) (Machine, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return Machine{}, err
	}
	defer tx.Rollback(ctx)
	m, err := scanMachine(tx.QueryRow(ctx, machineSelect+` where m.id = $1 for update of m`, id))
	if err != nil {
		return Machine{}, err
	}
	changed := m
	if !change(&changed) {
		return m, nil
	}
	if _, err := tx.Exec(ctx, `
		update runner_machines
		set zone = $2, machine_type = $3, runner_id = $4, github_job_id = $5, state = $6, reason = $7, launched_at = $8,
		    started_at = $9, ended_at = $10, expires_at = $11, instance_deleted_at = $12, runner_removed_at = $13
		where id = $1`, id, changed.Zone, changed.MachineType, changed.RunnerID, changed.GitHubJobID, changed.State, changed.Reason, changed.LaunchedAt,
		changed.StartedAt, changed.EndedAt, changed.ExpiresAt, changed.InstanceDeletedAt, changed.RunnerRemovedAt); err != nil {
		return Machine{}, err
	}
	return changed, tx.Commit(ctx)
}

func (p *Postgres) MachineByName(ctx context.Context, name string) (Machine, error) {
	return scanMachine(p.pool.QueryRow(ctx, machineSelect+` where m.name = $1`, name))
}

func (p *Postgres) machines(ctx context.Context, rest string, args ...any) ([]Machine, error) {
	rows, err := p.pool.Query(ctx, machineSelect+rest, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Machine{}
	for rows.Next() {
		m, err := scanMachine(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (p *Postgres) OpenMachines(ctx context.Context) ([]Machine, error) {
	return p.machines(ctx, ` where m.instance_deleted_at is null or m.runner_removed_at is null order by m.id`)
}

func (p *Postgres) MachinesByUser(ctx context.Context, userID int64, endedAfter time.Time) ([]Machine, error) {
	return p.machines(ctx, ` where m.user_id = $1 and (m.state <> 'ended' or m.ended_at > $2) order by m.id desc`, userID, endedAfter)
}

func (p *Postgres) OpenClassJobs(ctx context.Context) ([]Job, error) {
	rows, err := p.pool.Query(ctx, jobSelect+`
		where j.runner_class <> '' and j.status in ('pending', 'accepted', 'running') order by j.id`)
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
