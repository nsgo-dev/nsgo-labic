package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

const runnerSelect = `
	select r.id, r.user_id, r.repository_id, r.label, r.state, r.created_at, r.expires_at,
	       r.enrolled_at, r.dispatched_at, r.last_seen_at, r.finished_at, r.revoked_at,
	       p.full_name, i.github_id, m.id, m.name, r.agent_id, a.name,
	       r.compute_source, r.os, r.credits_per_minute, r.billed_minutes, r.billed_credits
	from runners r
	join repositories p on p.id = r.repository_id
	join installations i on i.id = p.installation_id
	left join machines m on m.id = r.machine_id
	left join agents a on a.id = r.agent_id`

func scanRunner(row pgx.Row) (Runner, error) {
	var r Runner
	var state string
	var machineName *string
	var agentName *string
	err := row.Scan(&r.ID, &r.UserID, &r.RepositoryID, &r.Label, &state, &r.CreatedAt, &r.ExpiresAt,
		&r.EnrolledAt, &r.DispatchedAt, &r.LastSeenAt, &r.FinishedAt, &r.RevokedAt,
		&r.RepositoryFullName, &r.InstallationGitHubID, &r.MachineID, &machineName,
		&r.AgentID, &agentName,
		&r.ComputeSource, &r.OS, &r.CreditsPerMinute, &r.BilledMinutes, &r.BilledCredits)
	if machineName != nil {
		r.MachineName = *machineName
	}
	if agentName != nil {
		r.AgentName = *agentName
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return Runner{}, ErrNotFound
	}
	if err != nil {
		return Runner{}, err
	}
	r.State = RunnerState(state)
	return r, nil
}

func (p *Postgres) runnerByID(ctx context.Context, id int64) (Runner, error) {
	return scanRunner(p.pool.QueryRow(ctx, runnerSelect+` where r.id = $1`, id))
}

func (p *Postgres) CreateRunner(ctx context.Context, userID, repositoryID int64, machineID *int64, tokenHash, label string, expiresAt time.Time, computeSource, os string, creditsPerMinute int64) (Runner, error) {
	var id int64
	var token *string
	if tokenHash != "" {
		token = &tokenHash
	}
	err := p.pool.QueryRow(ctx, `
		insert into runners (user_id, repository_id, machine_id, token_hash, label, expires_at,
		                     compute_source, os, credits_per_minute)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		returning id`, userID, repositoryID, machineID, token, label, expiresAt,
		computeSource, os, creditsPerMinute).Scan(&id)
	if err != nil {
		return Runner{}, err
	}
	return p.runnerByID(ctx, id)
}

func (p *Postgres) CreateAgentRunner(ctx context.Context, userID, repositoryID, agentID int64, label string, expiresAt time.Time) (Runner, error) {
	var id int64
	err := p.pool.QueryRow(ctx, `
		insert into runners (user_id, repository_id, agent_id, label, expires_at,
		                     compute_source, os, credits_per_minute)
		values ($1, $2, $3, $4, $5, 'user', 'linux', 0)
		returning id`, userID, repositoryID, agentID, label, expiresAt).Scan(&id)
	if err != nil {
		return Runner{}, err
	}
	return p.runnerByID(ctx, id)
}

// ClaimAgentRunner moves the oldest pending runner for an agent to enrolled.
func (p *Postgres) ClaimAgentRunner(ctx context.Context, agentID int64, agentTokenHash string, now time.Time) (Runner, bool, error) {
	var id int64
	err := p.pool.QueryRow(ctx, `
		update runners
		set state = 'enrolled', agent_token_hash = $2, enrolled_at = $3,
		    dispatched_at = $3, last_seen_at = $3
		where id = (
			select id from runners
			where agent_id = $1 and state = 'pending' and expires_at > $3
			order by id
			limit 1
			for update skip locked
		)
		returning id`, agentID, agentTokenHash, now).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return Runner{}, false, nil
	}
	if err != nil {
		return Runner{}, false, err
	}
	runner, err := p.runnerByID(ctx, id)
	return runner, true, err
}

func (p *Postgres) ActiveAgentRunner(ctx context.Context, agentID int64) (bool, error) {
	var active bool
	err := p.pool.QueryRow(ctx, `
		select exists (
			select 1 from runners
			where agent_id = $1 and state in ('enrolled', 'running')
		)`, agentID).Scan(&active)
	return active, err
}

func (p *Postgres) RunnerByTokenHash(ctx context.Context, tokenHash string) (Runner, error) {
	return scanRunner(p.pool.QueryRow(ctx, runnerSelect+` where r.token_hash = $1`, tokenHash))
}

func (p *Postgres) EnrollRunner(ctx context.Context, tokenHash, agentTokenHash string, now time.Time) (Runner, error) {
	var id int64
	err := p.pool.QueryRow(ctx, `
		update runners
		set state = 'enrolled', agent_token_hash = $2, enrolled_at = $3, last_seen_at = $3
		where token_hash = $1 and state = 'pending' and expires_at > $3
		returning id`, tokenHash, agentTokenHash, now).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return Runner{}, ErrNotFound
	}
	if err != nil {
		return Runner{}, err
	}
	return p.runnerByID(ctx, id)
}

func (p *Postgres) RunnerByID(ctx context.Context, userID, id int64) (Runner, error) {
	return scanRunner(p.pool.QueryRow(ctx, runnerSelect+` where r.id = $1 and r.user_id = $2`, id, userID))
}

func (p *Postgres) RunnersByUser(ctx context.Context, userID int64) ([]Runner, error) {
	rows, err := p.pool.Query(ctx, runnerSelect+` where r.user_id = $1 order by r.id desc`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Runner{}
	for rows.Next() {
		r, err := scanRunner(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (p *Postgres) Heartbeat(ctx context.Context, runnerID int64, agentTokenHash string, next RunnerState, now time.Time) (Runner, bool, error) {
	current, err := scanRunner(p.pool.QueryRow(ctx,
		runnerSelect+` where r.id = $1 and r.agent_token_hash = $2`, runnerID, agentTokenHash))
	if err != nil {
		return Runner{}, false, err
	}
	if !CanTransition(current.State, next) {
		return Runner{}, false, ErrNotFound
	}
	tag, err := p.pool.Exec(ctx, `
		update runners
		set state = $1, last_seen_at = $2,
		    finished_at = case when $1 in ('completed', 'failed') then $2 else finished_at end
		where id = $3 and agent_token_hash = $4 and state = $5`,
		string(next), now, runnerID, agentTokenHash, string(current.State))
	if err != nil {
		return Runner{}, false, err
	}
	if tag.RowsAffected() == 0 {
		return Runner{}, false, ErrNotFound
	}
	updated, err := p.runnerByID(ctx, runnerID)
	return updated, current.State != next, err
}

func (p *Postgres) RevokeRunner(ctx context.Context, userID, id int64, now time.Time) (Runner, error) {
	var revokedID int64
	err := p.pool.QueryRow(ctx, `
		update runners
		set state = 'revoked', revoked_at = $3
		where id = $1 and user_id = $2 and state in ('pending', 'enrolled', 'running')
		returning id`, id, userID, now).Scan(&revokedID)
	if errors.Is(err, pgx.ErrNoRows) {
		return Runner{}, ErrNotFound
	}
	if err != nil {
		return Runner{}, err
	}
	return p.runnerByID(ctx, revokedID)
}

func (p *Postgres) ReleaseRunner(ctx context.Context, id int64, _ time.Time) error {
	_, err := p.pool.Exec(ctx, `
		update runners
		set state = 'pending', agent_token_hash = null, enrolled_at = null,
		    dispatched_at = null, last_seen_at = null
		where id = $1 and state = 'enrolled'`, id)
	return err
}

// ReleaseAgentRunner clears only the assignment that still owns the token, so
// an older stream closing cannot release a newer dispatch of the same runner.
func (p *Postgres) ReleaseAgentRunner(ctx context.Context, id int64, agentTokenHash string, _ time.Time) error {
	_, err := p.pool.Exec(ctx, `
		update runners
		set state = 'pending', agent_token_hash = null, enrolled_at = null,
		    dispatched_at = null, last_seen_at = null
		where id = $1 and state = 'enrolled' and agent_token_hash = $2`, id, agentTokenHash)
	return err
}

func (p *Postgres) ExpireRunners(ctx context.Context, now time.Time) error {
	_, err := p.pool.Exec(ctx, `
		update runners set state = 'expired'
		where state = 'pending' and expires_at <= $1`, now)
	return err
}

func (p *Postgres) ActiveRunnerCount(ctx context.Context, userID int64) (int, error) {
	var count int
	err := p.pool.QueryRow(ctx, `
		select count(*) from runners
		where user_id = $1 and state in ('pending', 'enrolled', 'running')`, userID).Scan(&count)
	return count, err
}
