package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

func (p *Postgres) SaveAPICode(ctx context.Context, codeHash string, code APICode, now time.Time) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	// The row lock makes two new pairing codes of one person take turns.
	if err := tx.QueryRow(ctx, `select id from users where id = $1 and deleted_at is null for no key update`, code.UserID).Scan(&code.UserID); err != nil {
		return notFound(err)
	}
	if _, err := tx.Exec(ctx, `
		delete from api_codes where expires_at <= $1 or (kind = 'pairing' and $2 = 'pairing' and user_id = $3)`,
		now, code.Kind, code.UserID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		insert into api_codes (code_hash, kind, user_id, scopes, client, name, redirect_uri, challenge, expires_at)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
		codeHash, code.Kind, code.UserID, code.Scopes, code.Client, code.Name, code.RedirectURI, code.Challenge, code.ExpiresAt); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// TakeAPICode deletes the code in the statement that reads it, so of two clients with the same code only one gets it.
func (p *Postgres) TakeAPICode(ctx context.Context, codeHash, kind string, now time.Time) (APICode, error) {
	var c APICode
	err := p.pool.QueryRow(ctx, `
		delete from api_codes where code_hash = $1 and kind = $2 and expires_at > $3
		returning kind, user_id, scopes, client, name, redirect_uri, challenge, expires_at`, codeHash, kind, now).
		Scan(&c.Kind, &c.UserID, &c.Scopes, &c.Client, &c.Name, &c.RedirectURI, &c.Challenge, &c.ExpiresAt)
	return c, notFound(err)
}

const apiTokenColumns = `id, user_id, name, client, scopes, created_at, last_used_at, expires_at`

func scanAPIToken(row pgx.Row) (APIToken, error) {
	var t APIToken
	err := row.Scan(&t.ID, &t.UserID, &t.Name, &t.Client, &t.Scopes, &t.CreatedAt, &t.LastUsedAt, &t.ExpiresAt)
	return t, notFound(err)
}

func (p *Postgres) CreateAPIToken(ctx context.Context, tokenHash string, token APIToken) (APIToken, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return APIToken{}, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `delete from api_tokens where expires_at <= $1`, token.CreatedAt); err != nil {
		return APIToken{}, err
	}
	created, err := scanAPIToken(tx.QueryRow(ctx, `
		insert into api_tokens (user_id, token_hash, name, client, scopes, created_at, last_used_at, expires_at)
		select id, $2, $3, $4, $5, $6, $7, $8 from users where id = $1 and deleted_at is null for share returning `+apiTokenColumns,
		token.UserID, tokenHash, token.Name, token.Client, token.Scopes, token.CreatedAt, token.LastUsedAt, token.ExpiresAt))
	if err != nil {
		return APIToken{}, err
	}
	if _, err := tx.Exec(ctx, `
		delete from api_tokens where id in (
			select id from api_tokens where user_id = $1 order by last_used_at desc, id desc offset $2)`, token.UserID, MaxAPITokens); err != nil {
		return APIToken{}, err
	}
	return created, tx.Commit(ctx)
}

func (p *Postgres) APITokenByHash(ctx context.Context, tokenHash string, now time.Time) (APIToken, error) {
	return scanAPIToken(p.pool.QueryRow(ctx, `select `+apiTokenColumns+` from api_tokens where token_hash = $1 and expires_at > $2`, tokenHash, now))
}

func (p *Postgres) UseAPIToken(ctx context.Context, id int64, now, expiresAt time.Time) error {
	_, err := p.pool.Exec(ctx, `
		update api_tokens set last_used_at = greatest(last_used_at, $2), expires_at = greatest(expires_at, $3) where id = $1`, id, now, expiresAt)
	return err
}

func (p *Postgres) APITokensByUser(ctx context.Context, userID int64, now time.Time) ([]APIToken, error) {
	rows, err := p.pool.Query(ctx, `
		select `+apiTokenColumns+` from api_tokens where user_id = $1 and expires_at > $2 order by id desc`, userID, now)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (APIToken, error) { return scanAPIToken(row) })
}

func (p *Postgres) DeleteAPIToken(ctx context.Context, userID, id int64) (APIToken, error) {
	return scanAPIToken(p.pool.QueryRow(ctx, `delete from api_tokens where id = $1 and user_id = $2 returning `+apiTokenColumns, id, userID))
}

const deviceColumns = `d.id, d.user_id, d.token_id, d.platform, d.environment, d.push_token, d.activity_token, d.language, d.events, d.registered_at`

func (p *Postgres) SaveAPIDevice(ctx context.Context, d APIDevice) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `
		delete from api_devices
		where (token_id = $3 or (platform = $4 and push_token = $5)) and (user_id, id) <> ($1, $2)`,
		d.UserID, d.ID, d.TokenID, d.Platform, d.PushToken); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		insert into api_devices (user_id, id, token_id, platform, environment, push_token, activity_token, language, events, registered_at)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		on conflict (user_id, id) do update
		set token_id = excluded.token_id, platform = excluded.platform, environment = excluded.environment, push_token = excluded.push_token,
		    activity_token = excluded.activity_token, language = excluded.language, events = excluded.events,
		    registered_at = case when excluded.events <@ api_devices.events then api_devices.registered_at else excluded.registered_at end`,
		d.UserID, d.ID, d.TokenID, d.Platform, d.Environment, d.PushToken, d.ActivityToken, d.Language, d.Events, d.RegisteredAt); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (p *Postgres) APIDevicesByUser(ctx context.Context, userID int64) ([]APIDevice, error) {
	rows, err := p.pool.Query(ctx, `
		select `+deviceColumns+` from api_devices d where d.user_id = $1 order by d.id`, userID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[APIDevice])
}

func (p *Postgres) DeleteAPIDevice(ctx context.Context, userID int64, id string) error {
	return p.execOne(ctx, `delete from api_devices where user_id = $1 and id = $2`, userID, id)
}
