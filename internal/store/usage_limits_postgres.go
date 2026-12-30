package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

func packageUsage(ctx context.Context, q rowQuerier, workspaceID int64, periodStart time.Time) (PackageUsage, error) {
	var u PackageUsage
	err := q.QueryRow(ctx, `
		select (select coalesce(sum(a.size), 0)::bigint from build_artifacts a join builds b on b.id = a.build_id
		        where b.workspace_id = $1 and (not a.pending or b.status = 'running')),
		       coalesce((select served_bytes from package_downloads where workspace_id = $1 and month = $2), 0),
		       coalesce((select linked_bytes from package_downloads where workspace_id = $1 and month = $2), 0)`,
		workspaceID, periodStart).Scan(&u.Stored, &u.Served, &u.Linked)
	return u, err
}

func (p *Postgres) PackageUsage(ctx context.Context, workspaceID int64, periodStart time.Time) (PackageUsage, error) {
	return packageUsage(ctx, p.pool, workspaceID, periodStart)
}

func (p *Postgres) AddPackageDownload(ctx context.Context, workspaceID int64, periodStart time.Time, served, linked int64) error {
	_, err := p.pool.Exec(ctx, `
		insert into package_downloads (workspace_id, month, served_bytes, linked_bytes) values ($1, $2, $3, $4)
		on conflict (workspace_id, month) do update
		set served_bytes = package_downloads.served_bytes + excluded.served_bytes, linked_bytes = package_downloads.linked_bytes + excluded.linked_bytes`,
		workspaceID, periodStart, served, linked)
	return err
}

// machineUse leaves out a machine that is gone and that the cloud never made. It counts the machines of deleted builds, so that a deletion frees nothing of the budget.
func machineUse(ctx context.Context, q rowQuerier, now time.Time) (MachineUse, error) {
	overlap := func(end, from, to string) string {
		return `coalesce(sum(greatest(extract(epoch from least(` + end + `, ` + to + `) - greatest(created_at, ` + from + `)), 0)), 0)::float8`
	}
	var usedDay, usedMonth, reservedDay, reservedMonth, pastDay, pastMonth float64
	err := q.QueryRow(ctx, `
		select `+overlap("used", "$2", "$3")+`, `+overlap("used", "$4", "$5")+`, `+overlap("reserved", "$2", "$3")+`, `+overlap("reserved", "$4", "$5")+`,
		       (select coalesce(sum(seconds), 0) from past_machine_use where day = ($2::timestamptz at time zone 'UTC')::date),
		       (select coalesce(sum(seconds), 0) from past_machine_use where day >= ($4::timestamptz at time zone 'UTC')::date and day < ($5::timestamptz at time zone 'UTC')::date)
		from (select m.created_at, coalesce(m.deleted_at, $1::timestamptz) as used,
		             coalesce(m.deleted_at, greatest($1::timestamptz, m.created_at + b.max_minutes * interval '1 minute' + $6 * interval '1 second')) as reserved
		      from build_machines m join builds b on b.id = m.build_id
		      where (m.deleted_at is null or m.launched_at is not null and m.deleted_at > $4)) machine`,
		now, dayStart(now), dayStart(now).AddDate(0, 0, 1), MonthStart(now), MonthStart(now).AddDate(0, 1, 0), int64(MachineGrace/time.Second)).
		Scan(&usedDay, &usedMonth, &reservedDay, &reservedMonth, &pastDay, &pastMonth)
	seconds := func(s float64) time.Duration { return time.Duration(s * float64(time.Second)).Round(time.Millisecond) }
	return MachineUse{
		Used:     MachineTime{Day: seconds(usedDay + pastDay), Month: seconds(usedMonth + pastMonth)},
		Reserved: MachineTime{Day: seconds(reservedDay + pastDay), Month: seconds(reservedMonth + pastMonth)},
	}, err
}

func (p *Postgres) MachineUse(ctx context.Context, now time.Time) (MachineUse, error) {
	return machineUse(ctx, p.pool, now)
}

func (p *Postgres) SetBuildSent(ctx context.Context, buildID, bytes int64) error {
	_, err := p.pool.Exec(ctx, `update builds set sent_bytes = $2 where id = $1 and status = 'running'`, buildID, bytes)
	return err
}

// BuildCost is what the builds of one workspace and target used in a month.
type BuildCost struct {
	WorkspaceID int64
	Workspace   string
	Plan        string
	Target      string
	Builds      int64
	// Machine is the time that the launcher's machines existed. Machines of build hosts are not in it.
	Machine time.Duration
	// StoredGiBDays counts the packages from the end of their build to the end of their retention.
	StoredGiBDays float64
	// Sent is what the runners say that their machines have sent.
	Sent int64
}

// DownloadCost is what was downloaded of a workspace's packages in a month.
type DownloadCost struct {
	WorkspaceID int64
	Workspace   string
	Plan        string
	Served      int64
	Linked      int64
}

// CostsOfMonth returns what builds used in the month from periodStart until now, for operators. Plans are the ones that workspaces have now.
func (p *Postgres) CostsOfMonth(ctx context.Context, periodStart, now time.Time) ([]BuildCost, []DownloadCost, error) {
	end := periodStart.AddDate(0, 1, 0)
	if now.Before(end) {
		end = now
	}
	rows, err := p.pool.Query(ctx, `
		select * from (
			select w.id, w.name, w.plan, b.target,
			       count(*) filter (where b.created_at >= $1 and b.created_at < $2) as builds,
			       coalesce(sum(machine.seconds), 0)::float8 as seconds,
			       coalesce(sum(b.package_bytes / 1073741824.0 * greatest(extract(epoch from least(b.finished_at + b.retention_days * interval '1 day', $2) - greatest(b.finished_at, $1)), 0) / 86400) filter (where b.finished_at is not null), 0)::float8 as stored,
			       coalesce(sum(b.sent_bytes) filter (where b.finished_at >= $1 and b.finished_at < $2), 0)::bigint as sent
			from builds b join workspaces w on w.id = b.workspace_id
			left join (select build_id, sum(greatest(extract(epoch from least(coalesce(deleted_at, $2), $2) - greatest(created_at, $1)), 0)) as seconds
			           from build_machines where deleted_at is null or launched_at is not null group by build_id) machine on machine.build_id = b.id
			where b.created_at < $2
			group by w.id, b.target) cost
		where builds > 0 or seconds > 0 or stored > 0 or sent > 0
		order by seconds desc, id, target`, periodStart, end)
	if err != nil {
		return nil, nil, err
	}
	builds, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (BuildCost, error) {
		var c BuildCost
		var seconds float64
		err := row.Scan(&c.WorkspaceID, &c.Workspace, &c.Plan, &c.Target, &c.Builds, &seconds, &c.StoredGiBDays, &c.Sent)
		c.Machine = time.Duration(seconds * float64(time.Second)).Round(time.Millisecond)
		return c, err
	})
	if err != nil {
		return nil, nil, err
	}
	rows, err = p.pool.Query(ctx, `
		select w.id, w.name, w.plan, d.served_bytes, d.linked_bytes
		from package_downloads d join workspaces w on w.id = d.workspace_id where d.month = $1 order by d.served_bytes + d.linked_bytes desc, w.id`, periodStart)
	if err != nil {
		return nil, nil, err
	}
	downloads, err := pgx.CollectRows(rows, pgx.RowToStructByPos[DownloadCost])
	return builds, downloads, err
}
