package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const agentSelect = `
	select a.id, a.user_id, a.group_id, coalesce(g.name, ''), a.name, a.tags, a.labels, a.max_jobs,
	       a.os, a.arch,
	       a.cpu_model, a.cpu_cores, a.memory_total_bytes, a.memory_type, a.disk_type,
	       a.disk_total_bytes, a.cpu_percent, a.load1, a.memory_used_bytes, a.disk_used_bytes,
	       a.metrics_at, a.last_seen_at, a.revoked_at, a.created_at, a.source,
	       a.cloud_account_id, a.instance_name, a.cleanup_failed, a.provision_error
	from agents a
	left join agent_groups g on g.id = a.group_id`

func scanAgent(row pgx.Row) (Agent, error) {
	var a Agent
	err := row.Scan(&a.ID, &a.UserID, &a.GroupID, &a.GroupName, &a.Name, &a.Tags, &a.Labels, &a.MaxJobs,
		&a.OS, &a.Arch,
		&a.CPUModel, &a.CPUCores, &a.MemoryTotalBytes, &a.MemoryType, &a.DiskType,
		&a.DiskTotalBytes, &a.CPUPercent, &a.Load1, &a.MemoryUsedBytes, &a.DiskUsedBytes,
		&a.MetricsAt, &a.LastSeenAt, &a.RevokedAt, &a.CreatedAt, &a.Source,
		&a.CloudAccountID, &a.InstanceName, &a.CleanupFailed, &a.ProvisionError)
	if errors.Is(err, pgx.ErrNoRows) {
		return Agent{}, ErrNotFound
	}
	if err != nil {
		return Agent{}, err
	}
	return a, nil
}

func (p *Postgres) CreateAgentEnrollToken(ctx context.Context, userID int64, tokenHash string, expiresAt time.Time, source string) (AgentEnrollToken, error) {
	if source == "" {
		source = "user"
	}
	var token AgentEnrollToken
	err := p.pool.QueryRow(ctx, `
		insert into agent_enroll_tokens (user_id, token_hash, expires_at, source)
		values ($1, $2, $3, $4)
		returning id, user_id, expires_at, used_at, created_at, source, cloud_account_id, instance_name`,
		userID, tokenHash, expiresAt, source).
		Scan(&token.ID, &token.UserID, &token.ExpiresAt, &token.UsedAt, &token.CreatedAt, &token.Source,
			&token.CloudAccountID, &token.InstanceName)
	return token, err
}

// ConsumeAgentEnrollToken claims the token in one statement, so two agents
// cannot enroll with the same token.
func (p *Postgres) ConsumeAgentEnrollToken(ctx context.Context, tokenHash string, now time.Time) (AgentEnrollToken, error) {
	var token AgentEnrollToken
	err := p.pool.QueryRow(ctx, `
		update agent_enroll_tokens set used_at = $2
		where token_hash = $1 and used_at is null and expires_at > $2
		returning id, user_id, expires_at, used_at, created_at, source, cloud_account_id, instance_name`,
		tokenHash, now).
		Scan(&token.ID, &token.UserID, &token.ExpiresAt, &token.UsedAt, &token.CreatedAt, &token.Source,
			&token.CloudAccountID, &token.InstanceName)
	if errors.Is(err, pgx.ErrNoRows) {
		// The update matched no row, so read the row to tell a used token from
		// an expired one.
		var usedAt *time.Time
		var expiresAt time.Time
		err := p.pool.QueryRow(ctx,
			`select used_at, expires_at from agent_enroll_tokens where token_hash = $1`,
			tokenHash).Scan(&usedAt, &expiresAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return AgentEnrollToken{}, ErrNotFound
		}
		if err != nil {
			return AgentEnrollToken{}, err
		}
		if usedAt != nil {
			return AgentEnrollToken{}, ErrUsed
		}
		return AgentEnrollToken{}, ErrExpired
	}
	return token, err
}

func (p *Postgres) CreateAgent(ctx context.Context, agent Agent, tokenHash string) (Agent, error) {
	if agent.MaxJobs <= 0 {
		agent.MaxJobs = 1
	}
	var id int64
	err := p.pool.QueryRow(ctx, `
		insert into agents (user_id, group_id, name, token_hash, tags, labels, max_jobs,
		                    os, arch, cpu_model, cpu_cores, memory_total_bytes, memory_type,
		                    disk_type, disk_total_bytes, source, cloud_account_id, instance_name)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18)
		returning id`,
		agent.UserID, agent.GroupID, agent.Name, tokenHash, agent.Tags, agent.Labels, agent.MaxJobs,
		agent.OS, agent.Arch, agent.CPUModel, agent.CPUCores, agent.MemoryTotalBytes,
		agent.MemoryType, agent.DiskType, agent.DiskTotalBytes, agentSource(agent),
		agent.CloudAccountID, agent.InstanceName).Scan(&id)
	if err != nil {
		return Agent{}, err
	}
	return p.agentByID(ctx, id)
}

func (p *Postgres) agentByID(ctx context.Context, id int64) (Agent, error) {
	return scanAgent(p.pool.QueryRow(ctx, agentSelect+` where a.id = $1`, id))
}

func (p *Postgres) AgentByTokenHash(ctx context.Context, tokenHash string) (Agent, error) {
	return scanAgent(p.pool.QueryRow(ctx,
		agentSelect+` where a.token_hash = $1 and a.revoked_at is null`, tokenHash))
}

func (p *Postgres) CreateCloudEnrollToken(ctx context.Context, userID, cloudAccountID int64, instanceName, tokenHash string, expiresAt time.Time) (AgentEnrollToken, error) {
	var token AgentEnrollToken
	err := p.pool.QueryRow(ctx, `
		insert into agent_enroll_tokens (user_id, token_hash, expires_at, source, cloud_account_id, instance_name)
		values ($1, $2, $3, 'cloud', $4, $5)
		returning id, user_id, expires_at, used_at, created_at, source, cloud_account_id, instance_name`,
		userID, tokenHash, expiresAt, cloudAccountID, instanceName).
		Scan(&token.ID, &token.UserID, &token.ExpiresAt, &token.UsedAt, &token.CreatedAt,
			&token.Source, &token.CloudAccountID, &token.InstanceName)
	return token, err
}

func (p *Postgres) CreateCloudAgentPlaceholder(ctx context.Context, userID, cloudAccountID int64, instanceName, labels string, maxJobs int) (Agent, error) {
	if maxJobs <= 0 {
		maxJobs = 1
	}
	var id int64
	err := p.pool.QueryRow(ctx, `
		insert into agents (user_id, name, labels, max_jobs, source, cloud_account_id, instance_name, os, arch)
		values ($1, $2, $3, $4, 'cloud', $5, $6, '', '')
		returning id`, userID, instanceName, labels, maxJobs, cloudAccountID, instanceName).Scan(&id)
	if err != nil {
		return Agent{}, err
	}
	return p.agentByID(ctx, id)
}

func (p *Postgres) ClaimCloudAgent(ctx context.Context, cloudAccountID int64, instanceName string, agent Agent, tokenHash string) (Agent, error) {
	if agent.MaxJobs <= 0 {
		agent.MaxJobs = 1
	}
	var id int64
	err := p.pool.QueryRow(ctx, `
		update agents
		set name = $3, token_hash = $4, tags = $5, labels = case when $6 = '' then labels else $6 end,
		    max_jobs = $7, os = $8, arch = $9, cpu_model = $10, cpu_cores = $11,
		    memory_total_bytes = $12, memory_type = $13, disk_type = $14, disk_total_bytes = $15,
		    provision_error = ''
		where id = (
			select id from agents
			where source = 'cloud' and cloud_account_id = $1 and instance_name = $2
			  and token_hash is null and revoked_at is null
			order by id limit 1
			for update skip locked
		)
		returning id`,
		cloudAccountID, instanceName, agent.Name, tokenHash, agent.Tags, agent.Labels, agent.MaxJobs,
		agent.OS, agent.Arch, agent.CPUModel, agent.CPUCores, agent.MemoryTotalBytes,
		agent.MemoryType, agent.DiskType, agent.DiskTotalBytes).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return Agent{}, ErrNotFound
	}
	if err != nil {
		return Agent{}, err
	}
	return p.agentByID(ctx, id)
}

func (p *Postgres) UnenrolledCloudAgents(ctx context.Context, before time.Time) ([]Agent, error) {
	rows, err := p.pool.Query(ctx, agentSelect+`
		where a.source = 'cloud' and a.token_hash is null and a.revoked_at is null
		  and a.provision_error = '' and a.created_at < $1
		order by a.id`, before)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Agent{}
	for rows.Next() {
		agent, err := scanAgent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, agent)
	}
	return out, rows.Err()
}

func (p *Postgres) SetAgentProvisionError(ctx context.Context, id int64, message string) error {
	tag, err := p.pool.Exec(ctx, `update agents set provision_error = $2 where id = $1`, id, message)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (p *Postgres) SetAgentCleanupFailed(ctx context.Context, id int64, failed bool) error {
	tag, err := p.pool.Exec(ctx, `update agents set cleanup_failed = $2 where id = $1`, id, failed)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (p *Postgres) CloudAgentsByAccount(ctx context.Context, cloudAccountID int64) ([]Agent, error) {
	rows, err := p.pool.Query(ctx,
		agentSelect+` where a.source = 'cloud' and a.cloud_account_id = $1 and a.revoked_at is null order by a.id`, cloudAccountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Agent{}
	for rows.Next() {
		agent, err := scanAgent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, agent)
	}
	return out, rows.Err()
}

func (p *Postgres) CleanupAgentsByUser(ctx context.Context, userID int64) ([]Agent, error) {
	rows, err := p.pool.Query(ctx,
		agentSelect+` where a.user_id = $1 and a.cleanup_failed order by a.id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Agent{}
	for rows.Next() {
		agent, err := scanAgent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, agent)
	}
	return out, rows.Err()
}

func agentSource(agent Agent) string {
	if agent.Source == "" {
		return "user"
	}
	return agent.Source
}

func (p *Postgres) PlatformAgents(ctx context.Context) ([]Agent, error) {
	rows, err := p.pool.Query(ctx,
		agentSelect+` where a.source = 'platform' and a.revoked_at is null order by a.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Agent{}
	for rows.Next() {
		agent, err := scanAgent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, agent)
	}
	return out, rows.Err()
}

func (p *Postgres) AgentRecord(ctx context.Context, id int64) (Agent, error) {
	return p.agentByID(ctx, id)
}

func (p *Postgres) AgentByID(ctx context.Context, userID, id int64) (Agent, error) {
	return scanAgent(p.pool.QueryRow(ctx,
		agentSelect+` where a.id = $1 and a.user_id = $2 and a.revoked_at is null`, id, userID))
}

func (p *Postgres) AgentsByUser(ctx context.Context, userID int64) ([]Agent, error) {
	rows, err := p.pool.Query(ctx,
		agentSelect+` where a.user_id = $1 and a.revoked_at is null order by a.id desc`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Agent{}
	for rows.Next() {
		agent, err := scanAgent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, agent)
	}
	return out, rows.Err()
}

func (p *Postgres) RevokeAgent(ctx context.Context, userID, id int64, now time.Time) (Agent, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return Agent{}, err
	}
	defer tx.Rollback(ctx)

	var revoked int64
	err = tx.QueryRow(ctx, `
		update agents set revoked_at = $3, token_hash = null
		where id = $1 and user_id = $2 and revoked_at is null
		returning id`, id, userID, now).Scan(&revoked)
	if errors.Is(err, pgx.ErrNoRows) {
		return Agent{}, ErrNotFound
	}
	if err != nil {
		return Agent{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Agent{}, err
	}
	return p.agentByID(ctx, revoked)
}

func (p *Postgres) RecordAgentMetrics(ctx context.Context, id int64, metrics AgentMetrics, now time.Time) error {
	tag, err := p.pool.Exec(ctx, `
		update agents
		set cpu_percent = $2, load1 = $3, memory_used_bytes = $4, disk_used_bytes = $5,
		    metrics_at = $6, last_seen_at = $6
		where id = $1 and revoked_at is null`,
		id, metrics.CPUPercent, metrics.Load1, metrics.MemoryUsedBytes, metrics.DiskUsedBytes, now)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (p *Postgres) UpdateAgentCapabilities(ctx context.Context, id int64, labels string, maxJobs int) error {
	tag, err := p.pool.Exec(ctx, `
		update agents set labels = $2, max_jobs = $3
		where id = $1 and revoked_at is null`, id, labels, maxJobs)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (p *Postgres) UpsertAgentRunner(ctx context.Context, agentID int64, runnerName, repository, labels, state string) error {
	_, err := p.pool.Exec(ctx, `
		insert into agent_runners (agent_id, runner_name, repository, labels, state)
		values ($1, $2, $3, $4, $5)
		on conflict (agent_id, runner_name) do update
		set repository = excluded.repository, labels = excluded.labels,
		    state = excluded.state, removal_state = '', removal_error = '',
		    removed_at = null, updated_at = now()`,
		agentID, runnerName, repository, labels, state)
	return err
}

const agentRunnerSelect = `
	select ar.agent_id, a.name, ar.runner_name, ar.repository, ar.labels, ar.state,
	       ar.removal_state, ar.removal_error, ar.removed_at, ar.updated_at
	from agent_runners ar
	join agents a on a.id = ar.agent_id`

func scanAgentRunner(row pgx.Row) (AgentRunner, error) {
	var runner AgentRunner
	err := row.Scan(&runner.AgentID, &runner.AgentName, &runner.RunnerName,
		&runner.Repository, &runner.Labels, &runner.State,
		&runner.RemovalState, &runner.RemovalError, &runner.RemovedAt, &runner.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return AgentRunner{}, ErrNotFound
	}
	return runner, err
}

func (p *Postgres) AgentRunnersByUser(ctx context.Context, userID int64) ([]AgentRunner, error) {
	rows, err := p.pool.Query(ctx, agentRunnerSelect+`
		where a.user_id = $1 and a.revoked_at is null
		order by ar.runner_name`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AgentRunner{}
	for rows.Next() {
		runner, err := scanAgentRunner(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, runner)
	}
	return out, rows.Err()
}

func (p *Postgres) AgentRunnersByAgent(ctx context.Context, agentID int64) ([]AgentRunner, error) {
	rows, err := p.pool.Query(ctx, agentRunnerSelect+`
		where ar.agent_id = $1 order by ar.runner_name`, agentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AgentRunner{}
	for rows.Next() {
		runner, err := scanAgentRunner(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, runner)
	}
	return out, rows.Err()
}

func (p *Postgres) AgentRunner(ctx context.Context, agentID int64, runnerName string) (AgentRunner, error) {
	return scanAgentRunner(p.pool.QueryRow(ctx, agentRunnerSelect+`
		where ar.agent_id = $1 and ar.runner_name = $2`, agentID, runnerName))
}

func (p *Postgres) SetAgentRunnerRemoval(ctx context.Context, agentID int64, runnerName, state, errMsg string, now time.Time) error {
	var removedAt *time.Time
	if state == "removed" {
		t := now
		removedAt = &t
	}
	tag, err := p.pool.Exec(ctx, `
		update agent_runners
		set removal_state = $3, removal_error = $4, removed_at = $5, updated_at = $6
		where agent_id = $1 and runner_name = $2`,
		agentID, runnerName, state, errMsg, removedAt, now)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (p *Postgres) AgentRunnersPendingRemovalByUser(ctx context.Context, userID int64) ([]AgentRunner, error) {
	rows, err := p.pool.Query(ctx, agentRunnerSelect+`
		where a.user_id = $1 and ar.removal_state <> '' and ar.removal_state <> 'removed'
		order by ar.runner_name`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AgentRunner{}
	for rows.Next() {
		runner, err := scanAgentRunner(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, runner)
	}
	return out, rows.Err()
}

func (p *Postgres) RecordRunnerEvent(ctx context.Context, event RunnerEvent) error {
	_, err := p.pool.Exec(ctx, `
		insert into runner_events (user_id, agent_id, runner_name, repository, labels, event, message, occurred_at)
		values ($1, $2, $3, $4, $5, $6, $7, $8)`,
		event.UserID, event.AgentID, event.RunnerName, event.Repository, event.Labels,
		event.Event, event.Message, event.OccurredAt)
	return err
}

func (p *Postgres) RunnerEventsByUser(ctx context.Context, userID int64, limit int) ([]RunnerEvent, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := p.pool.Query(ctx, `
		select id, user_id, agent_id, runner_name, repository, labels, event, message,
		       occurred_at, created_at
		from runner_events where user_id = $1 order by id desc limit $2`, userID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RunnerEvent{}
	for rows.Next() {
		var event RunnerEvent
		if err := rows.Scan(&event.ID, &event.UserID, &event.AgentID, &event.RunnerName,
			&event.Repository, &event.Labels, &event.Event, &event.Message,
			&event.OccurredAt, &event.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, event)
	}
	return out, rows.Err()
}

func (p *Postgres) AgentIDByRunnerName(ctx context.Context, runnerName string) (int64, error) {
	var id int64
	err := p.pool.QueryRow(ctx, `
		select ar.agent_id from agent_runners ar
		join agents a on a.id = ar.agent_id
		where ar.runner_name = $1 and a.revoked_at is null
		order by ar.updated_at desc limit 1`, runnerName).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrNotFound
	}
	return id, err
}

func (p *Postgres) AgentActiveJobs(ctx context.Context, agentID int64) (int, error) {
	var count int
	err := p.pool.QueryRow(ctx, `
		select count(*) from jobs
		where agent_id = $1 and status in ('accepted', 'running')`, agentID).Scan(&count)
	return count, err
}

func (p *Postgres) AssignAgentGroup(ctx context.Context, userID, id int64, groupID *int64) (Agent, error) {
	var updated int64
	err := p.pool.QueryRow(ctx, `
		update agents set group_id = $3
		where id = $1 and user_id = $2 and revoked_at is null
		  and ($3::bigint is null or exists (
		      select 1 from agent_groups where id = $3 and user_id = $2))
		returning id`, id, userID, groupID).Scan(&updated)
	if errors.Is(err, pgx.ErrNoRows) {
		return Agent{}, ErrNotFound
	}
	if err != nil {
		return Agent{}, err
	}
	return p.agentByID(ctx, updated)
}

func (p *Postgres) CreateAgentGroup(ctx context.Context, userID int64, name string) (AgentGroup, error) {
	var group AgentGroup
	err := p.pool.QueryRow(ctx, `
		insert into agent_groups (user_id, name) values ($1, $2)
		returning id, user_id, name, created_at`, userID, name).
		Scan(&group.ID, &group.UserID, &group.Name, &group.CreatedAt)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return AgentGroup{}, ErrConflict
	}
	return group, err
}

func (p *Postgres) AgentGroupsByUser(ctx context.Context, userID int64) ([]AgentGroup, error) {
	rows, err := p.pool.Query(ctx,
		`select id, user_id, name, created_at from agent_groups where user_id = $1 order by lower(name)`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AgentGroup{}
	for rows.Next() {
		var group AgentGroup
		if err := rows.Scan(&group.ID, &group.UserID, &group.Name, &group.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, group)
	}
	return out, rows.Err()
}
