package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

const machineSelect = `
	select id, user_id, name, labels, state, created_at, last_seen_at, revoked_at
	from machines`

func scanMachine(row pgx.Row) (Machine, error) {
	var m Machine
	var state string
	err := row.Scan(&m.ID, &m.UserID, &m.Name, &m.Labels, &state, &m.CreatedAt, &m.LastSeenAt, &m.RevokedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Machine{}, ErrNotFound
	}
	if err != nil {
		return Machine{}, err
	}
	m.State = MachineState(state)
	return m, nil
}

func (p *Postgres) machineByID(ctx context.Context, id int64) (Machine, error) {
	return scanMachine(p.pool.QueryRow(ctx, machineSelect+` where id = $1`, id))
}

func (p *Postgres) CreateMachine(ctx context.Context, userID int64, name, labels, tokenHash string) (Machine, error) {
	var id int64
	err := p.pool.QueryRow(ctx, `
		insert into machines (user_id, name, labels, token_hash)
		values ($1, $2, $3, $4)
		returning id`, userID, name, labels, tokenHash).Scan(&id)
	if err != nil {
		return Machine{}, err
	}
	return p.machineByID(ctx, id)
}

func (p *Postgres) MachineByTokenHash(ctx context.Context, tokenHash string) (Machine, error) {
	return scanMachine(p.pool.QueryRow(ctx,
		machineSelect+` where token_hash = $1 and state <> 'revoked'`, tokenHash))
}

func (p *Postgres) MachinesByUser(ctx context.Context, userID int64) ([]Machine, error) {
	rows, err := p.pool.Query(ctx, machineSelect+` where user_id = $1 order by id desc`, userID)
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
		where id = $1 and user_id = $2 and state <> 'revoked'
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
