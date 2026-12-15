package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

func (p *Postgres) SetPoolGroup(ctx context.Context, userID int64, repository, labels string, groupID int64) (PoolGroup, error) {
	var owned bool
	if err := p.pool.QueryRow(ctx,
		`select exists (select 1 from agent_groups where id = $1 and user_id = $2)`,
		groupID, userID).Scan(&owned); err != nil {
		return PoolGroup{}, err
	}
	if !owned {
		return PoolGroup{}, ErrNotFound
	}
	var group PoolGroup
	err := p.pool.QueryRow(ctx, `
		insert into pool_groups (user_id, repository, labels, group_id)
		values ($1, $2, $3, $4)
		on conflict (user_id, repository, labels) do update
		set group_id = excluded.group_id
		returning id, user_id, repository, labels, group_id, created_at`,
		userID, repository, labels, groupID).
		Scan(&group.ID, &group.UserID, &group.Repository, &group.Labels, &group.GroupID, &group.CreatedAt)
	if err != nil {
		return PoolGroup{}, err
	}
	if err := p.pool.QueryRow(ctx, `select name from agent_groups where id = $1`, group.GroupID).Scan(&group.GroupName); err != nil {
		return PoolGroup{}, err
	}
	return group, nil
}

func (p *Postgres) DeletePoolGroup(ctx context.Context, userID, id int64) error {
	tag, err := p.pool.Exec(ctx, `delete from pool_groups where id = $1 and user_id = $2`, id, userID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (p *Postgres) PoolGroupsByUser(ctx context.Context, userID int64) ([]PoolGroup, error) {
	rows, err := p.pool.Query(ctx, `
		select pg.id, pg.user_id, pg.repository, pg.labels, pg.group_id, coalesce(g.name, ''), pg.created_at
		from pool_groups pg
		left join agent_groups g on g.id = pg.group_id
		where pg.user_id = $1 order by pg.id desc`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PoolGroup{}
	for rows.Next() {
		var group PoolGroup
		if err := rows.Scan(&group.ID, &group.UserID, &group.Repository, &group.Labels,
			&group.GroupID, &group.GroupName, &group.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, group)
	}
	return out, rows.Err()
}

func (p *Postgres) PoolGroupFor(ctx context.Context, userID int64, repository, labels string) (int64, error) {
	var groupID int64
	err := p.pool.QueryRow(ctx, `
		select group_id from pool_groups where user_id = $1 and repository = $2 and labels = $3`,
		userID, repository, labels).Scan(&groupID)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrNotFound
	}
	return groupID, err
}
