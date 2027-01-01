package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// wantsMail is the condition that member m gets a message at address e. forAdmins is an expression for whether the message is for admins.
func wantsMail(forAdmins string) string {
	return `e.address <> '' and case when ` + forAdmins + ` then m.role in ('owner', 'admin') and e.workspace_mail else e.build_mail end`
}

func (p *Postgres) UserEmail(ctx context.Context, userID int64) (UserEmail, error) {
	var e UserEmail
	err := p.pool.QueryRow(ctx, `select address, pending_address, build_mail, workspace_mail from user_emails where user_id = $1`, userID).Scan(
		&e.Address, &e.Pending, &e.BuildMail, &e.WorkspaceMail)
	return e, notFound(err)
}

func (p *Postgres) SetPendingEmail(ctx context.Context, userID int64, address, codeHash string, expiresAt time.Time) error {
	return p.execOne(ctx, `
		insert into user_emails (user_id, pending_address, code_hash, code_expires_at)
		select id, $2, $3, $4 from users where id = $1 and deleted_at is null for share
		on conflict (user_id) do update
		set pending_address = excluded.pending_address, code_hash = excluded.code_hash, code_expires_at = excluded.code_expires_at, code_attempts = 0`,
		userID, address, codeHash, expiresAt)
}

func (p *Postgres) ConfirmEmail(ctx context.Context, userID int64, codeHash string, maxAttempts int, now time.Time) (bool, error) {
	// One statement counts the try and takes the code, so tries at the same time cannot pass the limit.
	var confirmed bool
	err := p.pool.QueryRow(ctx, `
		update user_emails set
			code_attempts = code_attempts + 1,
			address = case when code_hash = $2 then pending_address else address end,
			confirmed_at = case when code_hash = $2 then $4 else confirmed_at end,
			pending_address = case when code_hash = $2 then '' else pending_address end,
			code_hash = case when code_hash = $2 then '' else code_hash end
		where user_id = $1 and pending_address <> '' and code_expires_at > $4 and code_attempts < $3
		returning pending_address = ''`, userID, codeHash, maxAttempts, now).Scan(&confirmed)
	if notFound(err) == ErrNotFound {
		return false, nil
	}
	return confirmed, err
}

func (p *Postgres) SetMailChoices(ctx context.Context, userID int64, buildMail, workspaceMail bool) error {
	return p.execOne(ctx, `update user_emails set build_mail = $2, workspace_mail = $3 where user_id = $1`, userID, buildMail, workspaceMail)
}

func (p *Postgres) SetMailLanguage(ctx context.Context, userID int64, language string) error {
	_, err := p.pool.Exec(ctx, `update user_emails set language = $2 where user_id = $1`, userID, language)
	return err
}

func (p *Postgres) DeleteUserEmail(ctx context.Context, userID int64) error {
	_, err := p.pool.Exec(ctx, `delete from user_emails where user_id = $1`, userID)
	return err
}

func (p *Postgres) QueueNotification(ctx context.Context, n Notification, now time.Time) error {
	_, err := p.pool.Exec(ctx, `
		insert into notifications (user_id, workspace_id, event, for_admins, subject, body, created_at, next_attempt_at)
		select m.user_id, m.workspace_id, $3, $2::bigint = 0, $4, $5, $6, $6
		from workspace_members m join user_emails e on e.user_id = m.user_id
		join workspaces w on w.id = m.workspace_id join users u on u.id = m.user_id
		where m.workspace_id = $1 and ($2::bigint = 0 or m.user_id = $2) and w.deleted_at is null and u.deleted_at is null and `+wantsMail(`$2::bigint = 0`)+`
		for share of w, u
		on conflict (user_id, event) do nothing`, n.WorkspaceID, n.UserID, n.Event, n.Subject, n.Body, now)
	return err
}

func (p *Postgres) ClaimNotification(ctx context.Context, now, until time.Time) (Notification, error) {
	var n Notification
	err := p.pool.QueryRow(ctx, `
		update notifications n set next_attempt_at = $2, attempts = n.attempts + 1
		from user_emails a
		where a.user_id = n.user_id and n.id = (
			select n.id from notifications n
			join user_emails e on e.user_id = n.user_id
			join workspace_members m on m.user_id = n.user_id and m.workspace_id = n.workspace_id
			where n.next_attempt_at <= $1 and `+wantsMail(`n.for_admins`)+`
			order by n.next_attempt_at, n.id limit 1 for update of n skip locked)
		returning n.id, n.workspace_id, n.user_id, n.event, n.subject, n.body, a.address, a.language, n.created_at, n.attempts`, now, until).Scan(
		&n.ID, &n.WorkspaceID, &n.UserID, &n.Event, &n.Subject, &n.Body, &n.Address, &n.Language, &n.CreatedAt, &n.Attempts)
	return n, notFound(err)
}

func (p *Postgres) RetryNotification(ctx context.Context, id int64, at time.Time) error {
	_, err := p.pool.Exec(ctx, `update notifications set next_attempt_at = $2 where id = $1`, id, at)
	return err
}

func (p *Postgres) EndNotification(ctx context.Context, id int64, sent bool, now time.Time) error {
	_, err := p.pool.Exec(ctx, `
		update notifications set next_attempt_at = null, body = '', sent_at = case when $2 then $3::timestamptz end where id = $1`, id, sent, now)
	return err
}

func (p *Postgres) UnreportedBuilds(ctx context.Context, since time.Time) ([]Build, error) {
	return p.queryBuilds(ctx, `select `+buildColumns+` from builds where finished_at > $1 and status in ('failed', 'error')
		and exists (select 1 from user_emails e join workspace_members m on m.user_id = e.user_id
			where e.user_id = builds.user_id and m.workspace_id = builds.workspace_id and e.confirmed_at <= builds.finished_at and `+wantsMail(`false`)+`)
		and not exists (select 1 from notifications n where n.user_id = builds.user_id and n.event = 'build:' || builds.id) order by id`, since)
}

func (p *Postgres) ChargedWorkspaces(ctx context.Context, since time.Time) ([]int64, error) {
	rows, err := p.pool.Query(ctx, `select distinct workspace_id from builds where finished_at > $1 and billed_credits > 0 order by workspace_id`, since)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int64])
}
