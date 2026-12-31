package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

const buildMachineSelect = `
	select m.name, m.build_id, m.zone, m.machine_type, m.created_at, m.launched_at, m.deleted_at,
	       b.status in ('launching', 'running') and b.runner_id = m.name, b.finished_at
	from build_machines m join builds b on b.id = m.build_id`

func scanBuildMachine(row pgx.Row) (BuildMachine, error) {
	var m BuildMachine
	err := row.Scan(&m.Name, &m.BuildID, &m.Zone, &m.MachineType, &m.CreatedAt, &m.LaunchedAt, &m.DeletedAt, &m.Needed, &m.BuildEndedAt)
	return m, notFound(err)
}

func (p *Postgres) BuildMachine(ctx context.Context, name string) (BuildMachine, error) {
	return scanBuildMachine(p.pool.QueryRow(ctx, buildMachineSelect+` where m.name = $1`, name))
}

func (p *Postgres) UnneededBuildMachines(ctx context.Context) ([]BuildMachine, error) {
	rows, err := p.pool.Query(ctx, buildMachineSelect+`
		where m.deleted_at is null and not (b.status in ('launching', 'running') and b.runner_id = m.name) order by m.id`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (BuildMachine, error) { return scanBuildMachine(row) })
}

func (p *Postgres) PlaceBuildMachine(ctx context.Context, name, zone, machineType string) error {
	_, err := p.pool.Exec(ctx, `update build_machines set zone = $2, machine_type = $3 where name = $1`, name, zone, machineType)
	return err
}

func (p *Postgres) BuildMachineLaunched(ctx context.Context, name string, now time.Time) error {
	_, err := p.pool.Exec(ctx, `update build_machines set launched_at = $2 where name = $1`, name, now)
	return err
}

func (p *Postgres) BuildMachineDeleted(ctx context.Context, name string, now time.Time) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `update build_machines set deleted_at = $2 where name = $1 and deleted_at is null`, name, now); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `update builds set runner_released = true
		where id = (select build_id from build_machines where name = $1) and runner_id = $1`, name); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (p *Postgres) SetBuildPause(ctx context.Context, reason string, now time.Time) error {
	_, err := p.pool.Exec(ctx, `
		insert into build_pause (reason, changed_at) values ($1, $2)
		on conflict (id) do update set reason = excluded.reason, changed_at = excluded.changed_at`, reason, now)
	return err
}

func (p *Postgres) BuildPause(ctx context.Context) (BuildPause, error) {
	var pause BuildPause
	err := p.pool.QueryRow(ctx, `select reason, changed_at from build_pause`).Scan(&pause.Reason, &pause.ChangedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return BuildPause{}, nil
	}
	return pause, err
}
