package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

func (p *Postgres) Balance(ctx context.Context, userID int64) (int64, error) {
	var credits int64
	err := p.pool.QueryRow(ctx, `select coalesce((select credits from balances where user_id = $1), 0)`, userID).Scan(&credits)
	return credits, err
}

// ReservedPlatformCredits returns one minute of credits for each in-flight
// (accepted or running) platform job owned by the user. Jobs whose agent no
// longer exists are ignored by the inner join.
func (p *Postgres) ReservedPlatformCredits(ctx context.Context, userID int64, rateForOS func(string) (int64, bool)) (int64, error) {
	rows, err := p.pool.Query(ctx, `
		select a.os, count(*)
		from jobs j
		join agents a on a.id = j.agent_id
		where j.user_id = $1
		  and j.status in ('accepted', 'running')
		  and a.source = 'platform'
		group by a.os`, userID)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var reserved int64
	for rows.Next() {
		var osName string
		var count int64
		if err := rows.Scan(&osName, &count); err != nil {
			return 0, err
		}
		reserved += count * reservationRate(rateForOS, osName)
	}
	return reserved, rows.Err()
}

func (p *Postgres) AddCredits(ctx context.Context, userID int64, deltaCredits int64, os string, minutes, creditsPerMinute int64, reason string) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `
		insert into balances (user_id, credits, updated_at)
		values ($1, $2, now())
		on conflict (user_id) do update
		set credits = balances.credits + excluded.credits, updated_at = now()`,
		userID, deltaCredits); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		insert into balance_ledger (user_id, delta_credits, os, minutes, credits_per_minute, reason)
		values ($1, $2, $3, $4, $5, $6)`,
		userID, deltaCredits, os, minutes, creditsPerMinute, reason); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (p *Postgres) Ledger(ctx context.Context, userID int64, limit int) ([]LedgerEntry, error) {
	rows, err := p.pool.Query(ctx, `
		select id, user_id, delta_credits, os, minutes, credits_per_minute, reason, job_id, created_at
		from balance_ledger where user_id = $1 order by id desc limit $2`, userID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []LedgerEntry{}
	for rows.Next() {
		var e LedgerEntry
		if err := rows.Scan(&e.ID, &e.UserID, &e.DeltaCredits, &e.OS, &e.Minutes,
			&e.CreditsPerMinute, &e.Reason, &e.JobID, &e.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (p *Postgres) UserByLogin(ctx context.Context, login string) (User, error) {
	var u User
	err := p.pool.QueryRow(ctx, `
		select id, github_id, login, name, avatar_url, created_at from users where lower(login) = lower($1) and deleted_at is null`, login).
		Scan(&u.ID, &u.GitHubID, &u.Login, &u.Name, &u.AvatarURL, &u.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, ErrNotFound
	}
	return u, err
}

var _ = time.Now

// ChargeJobUsage records one meter of platform job time in one transaction.
// The billed_minutes guard makes a repeated call a no-op.
func (p *Postgres) ChargeJobUsage(ctx context.Context, jobID, userID, deltaCredits, minutes, creditsPerMinute int64, osName string) (bool, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	var chargedID int64
	err = tx.QueryRow(ctx, `
		update jobs set billed_minutes = $2, billed_credits = $3
		where id = $1 and user_id = $4 and billed_minutes = 0 and status in ('completed', 'failed')
		returning id`, jobID, minutes, deltaCredits, userID).Scan(&chargedID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, `
		insert into balances (user_id, credits, updated_at)
		values ($1, $2, now())
		on conflict (user_id) do update
		set credits = balances.credits + excluded.credits, updated_at = now()`,
		userID, deltaCredits); err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, `
		insert into balance_ledger (user_id, delta_credits, os, minutes, credits_per_minute, reason, job_id)
		values ($1, $2, $3, $4, $5, $6, $7)`,
		userID, deltaCredits, osName, minutes, creditsPerMinute, "job time", jobID); err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return true, nil
}
