package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// HoldAPIRequest decides in one statement, so of two servers with the same new key only one gets it. A key that is free again gets a new id, and CreateBuild refuses the request that had it before.
func (p *Postgres) HoldAPIRequest(ctx context.Context, r APIRequest) (APIRequest, bool, error) {
	for {
		err := p.pool.QueryRow(ctx, `
			insert into api_requests (user_id, key, request_hash, created_at) values ($1, $2, $3, $4)
			on conflict (user_id, key) do update
			set id = nextval(pg_get_serial_sequence('api_requests', 'id')), request_hash = excluded.request_hash, build_id = null, build_ids = null, created_at = excluded.created_at
			where api_requests.created_at <= $5 or (api_requests.build_id is null and api_requests.created_at <= $6)
			returning id`, r.UserID, r.Key, r.Hash, r.CreatedAt, r.CreatedAt.Add(-APIRequestTTL), r.CreatedAt.Add(-apiRequestRun)).Scan(&r.ID)
		if !errors.Is(err, pgx.ErrNoRows) {
			return r, err == nil, err
		}
		held := APIRequest{UserID: r.UserID, Key: r.Key}
		err = p.pool.QueryRow(ctx, `
			select id, request_hash, coalesce(build_id, 0), coalesce(build_ids, array_remove(array[build_id], null)), created_at from api_requests where user_id = $1 and key = $2`,
			r.UserID, r.Key).Scan(&held.ID, &held.Hash, &held.BuildID, &held.BuildIDs, &held.CreatedAt)
		// The other request may have freed the key in between.
		if !errors.Is(err, pgx.ErrNoRows) {
			return held, false, err
		}
	}
}

func (p *Postgres) ReleaseAPIRequest(ctx context.Context, id int64) error {
	_, err := p.pool.Exec(ctx, `delete from api_requests where id = $1 and build_id is null`, id)
	return err
}

func (p *Postgres) PruneAPIRequests(ctx context.Context, now time.Time) error {
	_, err := p.pool.Exec(ctx, `delete from api_requests where created_at <= $1`, now.Add(-APIRequestTTL))
	return err
}

// endAPIRequest gives the request that starts builds the ids of them. It returns ErrConflict when another request has the key by now.
func endAPIRequest(ctx context.Context, tx pgx.Tx, id int64, builds []Build) error {
	if id == 0 {
		return nil
	}
	tag, err := tx.Exec(ctx, `update api_requests set build_id = $2, build_ids = $3 where id = $1 and build_id is null`, id, builds[0].ID, buildIDs(builds))
	if err == nil && tag.RowsAffected() == 0 {
		return ErrConflict
	}
	return err
}
