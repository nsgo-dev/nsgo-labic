package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

func (p *Postgres) ReportMachineSpecs(ctx context.Context, id int64, specs MachineSpecs, now time.Time) error {
	tag, err := p.pool.Exec(ctx, `
		update machines
		set os = $2, arch = $3, cpu_model = $4, cpu_threads = $5, mem_bytes = $6, mem_type = $7,
		    disk_bytes = $8, disk_type = $9, agent_version = $10, specs_reported_at = $11
		where id = $1 and state <> 'revoked'`,
		id, specs.OS, specs.Arch, specs.CPUModel, specs.CPUThreads, specs.MemBytes, specs.MemType,
		specs.DiskBytes, specs.DiskType, specs.AgentVersion, now)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (p *Postgres) ReportMachineUsage(ctx context.Context, id int64, usage MachineUsage, now time.Time) error {
	tag, err := p.pool.Exec(ctx, `
		update machines
		set cpu_percent = $2, mem_used_bytes = $3, disk_used_bytes = $4, usage_reported_at = $5
		where id = $1 and state <> 'revoked'`,
		id, usage.CPUPercent, usage.MemUsedBytes, usage.DiskUsedBytes, now)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (p *Postgres) CreateAgentGroup(ctx context.Context, userID int64, name string) (AgentGroup, error) {
	var group AgentGroup
	err := p.pool.QueryRow(ctx, `
		insert into agent_groups (user_id, name)
		values ($1, $2)
		on conflict (user_id, name) do nothing
		returning id, user_id, name, created_at`, userID, name).
		Scan(&group.ID, &group.UserID, &group.Name, &group.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return AgentGroup{}, ErrConflict
	}
	if err != nil {
		return AgentGroup{}, err
	}
	return group, nil
}

func (p *Postgres) AgentGroupsByUser(ctx context.Context, userID int64) ([]AgentGroup, error) {
	rows, err := p.pool.Query(ctx, `
		select g.id, g.user_id, g.name, g.created_at, count(m.id)
		from agent_groups g
		left join machines m
		  on m.group_id = g.id and not m.system and m.state <> 'revoked'
		where g.user_id = $1
		group by g.id
		order by g.id desc`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AgentGroup{}
	for rows.Next() {
		var group AgentGroup
		if err := rows.Scan(&group.ID, &group.UserID, &group.Name, &group.CreatedAt, &group.Members); err != nil {
			return nil, err
		}
		out = append(out, group)
	}
	return out, rows.Err()
}

func (p *Postgres) AssignMachineGroup(ctx context.Context, userID, machineID int64, groupID *int64) error {
	if groupID != nil {
		var owned bool
		if err := p.pool.QueryRow(ctx,
			`select exists (select 1 from agent_groups where id = $1 and user_id = $2)`,
			*groupID, userID).Scan(&owned); err != nil {
			return err
		}
		if !owned {
			return ErrNotFound
		}
	}
	tag, err := p.pool.Exec(ctx, `
		update machines set group_id = $3
		where id = $1 and user_id = $2 and not system and state <> 'revoked'`,
		machineID, userID, groupID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}
