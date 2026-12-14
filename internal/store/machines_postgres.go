package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

const machineSelect = `
	select m.id, m.user_id, m.name, m.labels, m.state, m.created_at, m.last_seen_at, m.revoked_at,
	       m.cloud_account_id, ca.name, coalesce(m.instance_name, ''), m.cleanup_failed,
	       m.system, m.os,
	       m.arch, m.cpu_model, m.cpu_threads, m.mem_bytes, m.mem_type, m.disk_bytes, m.disk_type,
	       m.agent_version, m.specs_reported_at, m.cpu_percent, m.mem_used_bytes, m.disk_used_bytes,
	       m.usage_reported_at, m.group_id, coalesce(g.name, '')
	from machines m
	left join cloud_accounts ca on ca.id = m.cloud_account_id
	left join agent_groups g on g.id = m.group_id`

func scanMachine(row pgx.Row) (Machine, error) {
	var m Machine
	var state string
	var cloudName *string
	var userID *int64
	err := row.Scan(&m.ID, &userID, &m.Name, &m.Labels, &state, &m.CreatedAt, &m.LastSeenAt,
		&m.RevokedAt, &m.CloudAccountID, &cloudName, &m.InstanceName, &m.CleanupFailed,
		&m.System, &m.OS,
		&m.Arch, &m.CPUModel, &m.CPUThreads, &m.MemBytes, &m.MemType, &m.DiskBytes, &m.DiskType,
		&m.AgentVersion, &m.SpecsReportedAt, &m.CPUPercent, &m.MemUsedBytes, &m.DiskUsedBytes,
		&m.UsageReportedAt, &m.GroupID, &m.GroupName)
	if errors.Is(err, pgx.ErrNoRows) {
		return Machine{}, ErrNotFound
	}
	if err != nil {
		return Machine{}, err
	}
	m.State = MachineState(state)
	if userID != nil {
		m.UserID = *userID
	}
	if cloudName != nil {
		m.CloudAccountName = *cloudName
	}
	return m, nil
}

func (p *Postgres) machineByID(ctx context.Context, id int64) (Machine, error) {
	return scanMachine(p.pool.QueryRow(ctx, machineSelect+` where m.id = $1`, id))
}

func (p *Postgres) CreateMachine(ctx context.Context, userID int64, name, labels, tokenHash string, cloudAccountID *int64) (Machine, error) {
	var id int64
	err := p.pool.QueryRow(ctx, `
		insert into machines (user_id, name, labels, token_hash, cloud_account_id)
		values ($1, $2, $3, $4, $5)
		returning id`, userID, name, labels, tokenHash, cloudAccountID).Scan(&id)
	if err != nil {
		return Machine{}, err
	}
	return p.machineByID(ctx, id)
}

func (p *Postgres) MachineByTokenHash(ctx context.Context, tokenHash string) (Machine, error) {
	return scanMachine(p.pool.QueryRow(ctx,
		machineSelect+` where m.token_hash = $1 and m.state <> 'revoked'`, tokenHash))
}

func (p *Postgres) MachineByID(ctx context.Context, userID, id int64) (Machine, error) {
	return scanMachine(p.pool.QueryRow(ctx, machineSelect+` where m.id = $1 and m.user_id = $2 and not m.system`, id, userID))
}

func (p *Postgres) MachinesByUser(ctx context.Context, userID int64) ([]Machine, error) {
	rows, err := p.pool.Query(ctx, machineSelect+` where m.user_id = $1 and not m.system order by m.id desc`, userID)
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

func (p *Postgres) RevokeMachine(ctx context.Context, userID, id int64, now time.Time) (Machine, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return Machine{}, err
	}
	defer tx.Rollback(ctx)

	var revokedID int64
	err = tx.QueryRow(ctx, `
		update machines set state = 'revoked', revoked_at = $3, token_hash = null
		where id = $1 and user_id = $2 and not system and state <> 'revoked'
		returning id`, id, userID, now).Scan(&revokedID)
	if errors.Is(err, pgx.ErrNoRows) {
		return Machine{}, ErrNotFound
	}
	if err != nil {
		return Machine{}, err
	}
	if _, err := tx.Exec(ctx, `
		update runners set state = 'revoked', revoked_at = $2
		where machine_id = $1 and state in ('pending', 'enrolled', 'running')`, id, now); err != nil {
		return Machine{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Machine{}, err
	}
	return p.machineByID(ctx, revokedID)
}

func (p *Postgres) TouchMachine(ctx context.Context, id int64, tokenHash string, now time.Time) (Machine, error) {
	var touched int64
	err := p.pool.QueryRow(ctx, `
		update machines set state = 'online', last_seen_at = $3
		where id = $1 and token_hash = $2 and state <> 'revoked'
		returning id`, id, tokenHash, now).Scan(&touched)
	if errors.Is(err, pgx.ErrNoRows) {
		return Machine{}, ErrNotFound
	}
	if err != nil {
		return Machine{}, err
	}
	return p.machineByID(ctx, touched)
}

func (p *Postgres) ClaimRunner(ctx context.Context, machineID int64, agentTokenHash string, now time.Time) (Runner, bool, error) {
	var id int64
	err := p.pool.QueryRow(ctx, `
		update runners
		set state = 'enrolled', agent_token_hash = $2, enrolled_at = $3, last_seen_at = $3
		where id = (
			select id from runners
			where machine_id = $1 and state = 'pending' and expires_at > $3
			order by id
			limit 1
			for update skip locked
		)
		returning id`, machineID, agentTokenHash, now).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return Runner{}, false, nil
	}
	if err != nil {
		return Runner{}, false, err
	}
	runner, err := p.runnerByID(ctx, id)
	return runner, true, err
}

func (p *Postgres) SetMachineInstance(ctx context.Context, id int64, instance string) error {
	_, err := p.pool.Exec(ctx, `update machines set instance_name = $2 where id = $1`, id, instance)
	return err
}

func (p *Postgres) SetMachineCleanupFailed(ctx context.Context, id int64, failed bool) error {
	_, err := p.pool.Exec(ctx, `update machines set cleanup_failed = $2 where id = $1`, id, failed)
	return err
}

func (p *Postgres) CreateSystemMachine(ctx context.Context, name, labels, os, tokenHash string) (Machine, error) {
	var id int64
	err := p.pool.QueryRow(ctx, `
		insert into machines (user_id, name, labels, token_hash, system, os)
		values (null, $1, $2, $3, true, $4)
		returning id`, name, labels, tokenHash, os).Scan(&id)
	if err != nil {
		return Machine{}, err
	}
	return p.machineByID(ctx, id)
}

func (p *Postgres) OpenSystemMachineByOS(ctx context.Context, os string) (Machine, error) {
	return scanMachine(p.pool.QueryRow(ctx,
		machineSelect+` where m.system and m.state <> 'revoked' and m.os = $1 order by m.id limit 1`, os))
}

func (p *Postgres) SystemMachines(ctx context.Context) ([]Machine, error) {
	rows, err := p.pool.Query(ctx, machineSelect+` where m.system order by m.id desc`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Machine{}
	for rows.Next() {
		machine, err := scanMachine(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, machine)
	}
	return out, rows.Err()
}
