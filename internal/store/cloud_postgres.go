package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

const cloudSelect = `
	select id, user_id, provider, name, project, zone, machine_type, image,
	       network, subnet, created_at, last_validated_at, revoked_at
	from cloud_accounts`

func scanCloud(row pgx.Row) (CloudAccount, error) {
	var c CloudAccount
	err := row.Scan(&c.ID, &c.UserID, &c.Provider, &c.Name, &c.Project, &c.Zone,
		&c.MachineType, &c.Image, &c.Network, &c.Subnet, &c.CreatedAt, &c.LastValidatedAt, &c.RevokedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return CloudAccount{}, ErrNotFound
	}
	return c, err
}

func (p *Postgres) CreateCloudAccount(ctx context.Context, userID int64, name, project, zone, machineType, image, network, subnet string, ciphertext []byte, now time.Time) (CloudAccount, error) {
	var id int64
	err := p.pool.QueryRow(ctx, `
		insert into cloud_accounts (user_id, name, project, zone, machine_type, image, network, subnet, credentials_ciphertext, last_validated_at)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		returning id`, userID, name, project, zone, machineType, image, network, subnet, ciphertext, now).Scan(&id)
	if err != nil {
		return CloudAccount{}, err
	}
	return scanCloud(p.pool.QueryRow(ctx, cloudSelect+` where id = $1`, id))
}

func (p *Postgres) UpdateCloudAccount(ctx context.Context, userID, id int64, name, project, zone, machineType, image, network, subnet string, ciphertext []byte, now time.Time) (CloudAccount, error) {
	var updated int64
	err := p.pool.QueryRow(ctx, `
		update cloud_accounts
		set name = $3, project = $4, zone = $5, machine_type = $6, image = $7,
		    network = $8, subnet = $9, credentials_ciphertext = $10, last_validated_at = $11
		where id = $1 and user_id = $2 and revoked_at is null
		returning id`, id, userID, name, project, zone, machineType, image, network, subnet, ciphertext, now).Scan(&updated)
	if errors.Is(err, pgx.ErrNoRows) {
		return CloudAccount{}, ErrNotFound
	}
	if err != nil {
		return CloudAccount{}, err
	}
	return scanCloud(p.pool.QueryRow(ctx, cloudSelect+` where id = $1`, updated))
}

func (p *Postgres) CloudAccountsByUser(ctx context.Context, userID int64) ([]CloudAccount, error) {
	rows, err := p.pool.Query(ctx, cloudSelect+` where user_id = $1 order by id desc`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []CloudAccount{}
	for rows.Next() {
		account, err := scanCloud(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, account)
	}
	return out, rows.Err()
}

func (p *Postgres) CloudAccountByID(ctx context.Context, userID, id int64) (CloudAccount, error) {
	return scanCloud(p.pool.QueryRow(ctx,
		cloudSelect+` where id = $1 and user_id = $2 and revoked_at is null`, id, userID))
}

func (p *Postgres) CloudAccountCredentials(ctx context.Context, userID, id int64) (CloudAccount, []byte, error) {
	var account CloudAccount
	var ciphertext []byte
	err := p.pool.QueryRow(ctx, `
		select id, user_id, provider, name, project, zone, machine_type, image,
		       network, subnet, created_at, last_validated_at, revoked_at, credentials_ciphertext
		from cloud_accounts where id = $1 and user_id = $2 and revoked_at is null`, id, userID).
		Scan(&account.ID, &account.UserID, &account.Provider, &account.Name, &account.Project,
			&account.Zone, &account.MachineType, &account.Image, &account.Network, &account.Subnet,
			&account.CreatedAt, &account.LastValidatedAt, &account.RevokedAt, &ciphertext)
	if errors.Is(err, pgx.ErrNoRows) {
		return CloudAccount{}, nil, ErrNotFound
	}
	if err != nil {
		return CloudAccount{}, nil, err
	}
	return account, ciphertext, nil
}

func (p *Postgres) RevokeCloudAccount(ctx context.Context, userID, id int64, now time.Time) (CloudAccount, error) {
	var revoked int64
	err := p.pool.QueryRow(ctx, `
		update cloud_accounts
		set revoked_at = $3, credentials_ciphertext = ''::bytea
		where id = $1 and user_id = $2 and revoked_at is null
		returning id`, id, userID, now).Scan(&revoked)
	if errors.Is(err, pgx.ErrNoRows) {
		return CloudAccount{}, ErrNotFound
	}
	if err != nil {
		return CloudAccount{}, err
	}
	return scanCloud(p.pool.QueryRow(ctx, cloudSelect+` where id = $1`, revoked))
}
