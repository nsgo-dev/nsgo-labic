package store

import (
	"context"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
)

func (p *Postgres) QueueDeviceMessages(ctx context.Context, platforms []string, since, now time.Time) error {
	_, err := p.pool.Exec(ctx, `
		insert into device_messages (user_id, device_id, event, build_id, created_at, next_attempt_at)
		select d.user_id, d.id, $4::text, b.id, $3::timestamptz, $3::timestamptz
		from builds b join workspace_members m on m.workspace_id = b.workspace_id and m.user_id = b.user_id
		join api_devices d on d.user_id = b.user_id
		where b.finished_at > $2::timestamptz and b.finished_at >= d.registered_at and b.status in ('succeeded', 'failed', 'error') and d.platform = any($1::text[]) and $4::text = any(d.events)
		union all
		select d.user_id, d.id, $5::text, b.id, $3::timestamptz, $3::timestamptz
		from builds b join workspace_members m on m.workspace_id = b.workspace_id and m.role in ('owner', 'admin')
		join api_devices d on d.user_id = m.user_id
		where b.status = 'awaiting_approval' and coalesce(b.approval_asked_at, b.created_at) > $2::timestamptz and coalesce(b.approval_asked_at, b.created_at) >= d.registered_at
			and d.platform = any($1::text[]) and $5::text = any(d.events)
		on conflict (user_id, device_id, event, build_id) do nothing`, platforms, since, now, cloudapi.EventBuildEnded, cloudapi.EventApprovalNeeded)
	return err
}

func (p *Postgres) ClaimDeviceMessage(ctx context.Context, now, until time.Time) (DeviceMessage, error) {
	var m DeviceMessage
	var build int64
	d := &m.Device
	err := p.pool.QueryRow(ctx, `
		update device_messages x set next_attempt_at = $2, attempts = x.attempts + 1
		from api_devices d
		where d.user_id = x.user_id and d.id = x.device_id and x.id = (
			select x.id from device_messages x join builds b on b.id = x.build_id
			join workspace_members m on m.workspace_id = b.workspace_id and m.user_id = x.user_id
			where x.next_attempt_at <= $1 and (x.event <> $3 or b.status = 'awaiting_approval' and m.role in ('owner', 'admin'))
			order by x.next_attempt_at, x.id limit 1 for update of x skip locked)
		returning x.id, x.event, x.build_id, x.created_at, x.attempts, `+deviceColumns, now, until, cloudapi.EventApprovalNeeded).Scan(
		&m.ID, &m.Event, &build, &m.CreatedAt, &m.Attempts,
		&d.ID, &d.UserID, &d.TokenID, &d.Platform, &d.Environment, &d.PushToken, &d.ActivityToken, &d.Language, &d.Events, &d.RegisteredAt)
	if err != nil {
		return DeviceMessage{}, notFound(err)
	}
	m.Build, err = scanBuild(p.pool.QueryRow(ctx, `select `+buildColumns+` from builds where id = $1`, build))
	return m, err
}

func (p *Postgres) RetryDeviceMessage(ctx context.Context, id int64, at time.Time) error {
	_, err := p.pool.Exec(ctx, `update device_messages set next_attempt_at = $2 where id = $1`, id, at)
	return err
}

func (p *Postgres) EndDeviceMessage(ctx context.Context, id int64, sent bool, now time.Time) error {
	_, err := p.pool.Exec(ctx, `update device_messages set next_attempt_at = null, sent_at = case when $2 then $3::timestamptz end where id = $1`, id, sent, now)
	return err
}

func (p *Postgres) DropPushToken(ctx context.Context, platform, token string) error {
	_, err := p.pool.Exec(ctx, `delete from api_devices where platform = $1 and push_token = $2`, platform, token)
	return err
}
