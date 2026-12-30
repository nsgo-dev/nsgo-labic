package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

const accessColumns = `github_id, login, note, created_at, revoked_at`

func scanAccessGrant(row pgx.CollectableRow) (AccessGrant, error) {
	var g AccessGrant
	err := row.Scan(&g.GitHubID, &g.Login, &g.Note, &g.CreatedAt, &g.RevokedAt)
	return g, err
}

func (p *Postgres) GrantAccess(ctx context.Context, grant AccessGrant) error {
	_, err := p.pool.Exec(ctx, `
		insert into access_grants (github_id, login, note, created_at) values ($1, $2, $3, $4)
		on conflict (github_id) do update set login = excluded.login, created_at = excluded.created_at, revoked_at = null,
			note = case when excluded.note = '' then access_grants.note else excluded.note end`,
		grant.GitHubID, grant.Login, grant.Note, grant.CreatedAt)
	return err
}

func (p *Postgres) RevokeAccess(ctx context.Context, githubID int64, login string, now time.Time) error {
	return pgx.BeginFunc(ctx, p.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			insert into access_grants (github_id, login, created_at, revoked_at) values ($1, $2, $3, $3)
			on conflict (github_id) do update set login = excluded.login, revoked_at = excluded.revoked_at`, githubID, login, now); err != nil {
			return err
		}
		for _, table := range []string{"sessions", "api_tokens", "api_codes"} {
			if _, err := tx.Exec(ctx, `delete from `+table+` where user_id in (select id from users where github_id = $1)`, githubID); err != nil {
				return err
			}
		}
		return nil
	})
}

func (p *Postgres) AccessGrant(ctx context.Context, githubID int64) (AccessGrant, error) {
	rows, err := p.pool.Query(ctx, `select `+accessColumns+` from access_grants where github_id = $1`, githubID)
	if err != nil {
		return AccessGrant{}, err
	}
	grant, err := pgx.CollectExactlyOneRow(rows, scanAccessGrant)
	return grant, notFound(err)
}

func (p *Postgres) AccessGrants(ctx context.Context) ([]AccessGrant, error) {
	rows, err := p.pool.Query(ctx, `select `+accessColumns+` from access_grants order by login, github_id`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanAccessGrant)
}

func (p *Postgres) SharesTeam(ctx context.Context, githubID int64) (bool, error) {
	var shares bool
	err := p.pool.QueryRow(ctx, `
		select exists (
			select 1 from users u
			join workspace_members own on own.user_id = u.id
			join workspaces w on w.id = own.workspace_id and w.personal_user_id is null
			join workspace_members other on other.workspace_id = own.workspace_id and other.user_id <> own.user_id
			where u.github_id = $1
		)`, githubID).Scan(&shares)
	return shares, err
}
