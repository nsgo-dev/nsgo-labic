package store

import (
	"context"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
)

// CreditEntry is one movement of a workspace's prepaid build credits.
type CreditEntry struct {
	ID          int64
	WorkspaceID int64
	// Key names the cause, such as a Checkout session, so that a repeated event
	// cannot add the same credits again.
	Key           string
	Credits       int64
	Description   string
	PaymentIntent string
	CreatedAt     time.Time
}

type BuildCreditStore interface {
	// SetBuildCredits writes the entry with the key, or changes its credits. It
	// reports whether anything changed.
	SetBuildCredits(ctx context.Context, entry CreditEntry) (bool, error)
	BuildCreditEntries(ctx context.Context, workspaceID int64, limit int) ([]CreditEntry, error)
	// CreditPurchase returns the entry that a payment paid for.
	CreditPurchase(ctx context.Context, paymentIntent string) (CreditEntry, error)
}

// MonthStart returns the start of the usage period that holds a time.
func MonthStart(at time.Time) time.Time {
	at = at.UTC()
	return time.Date(at.Year(), at.Month(), 1, 0, 0, 0, 0, time.UTC)
}

// prepaidShare returns how many of a build's credits come from the prepaid
// balance. Usage is that of the build's month without the build. The plan's
// credits are used first, and a build never makes the balance negative.
func prepaidShare(b Build, credits int64, usage BuildUsage) int64 {
	if b.IncludedCredits < 0 {
		return 0
	}
	over := usage.Credits - usage.PrepaidUsed + credits - b.IncludedCredits
	return max(min(over, credits, usage.Balance), 0)
}

func buildCreditEntry(b Build, credits int64, now time.Time) CreditEntry {
	name := "build:" + strconv.FormatInt(b.ID, 10)
	return CreditEntry{WorkspaceID: b.WorkspaceID, Key: name, Credits: -credits, Description: "Build #" + strconv.FormatInt(b.ID, 10), CreatedAt: now}
}

const creditColumns = `id, workspace_id, entry_key, credits, description, payment_intent, created_at`

func scanCredit(row pgx.Row) (CreditEntry, error) {
	var e CreditEntry
	err := row.Scan(&e.ID, &e.WorkspaceID, &e.Key, &e.Credits, &e.Description, &e.PaymentIntent, &e.CreatedAt)
	return e, notFound(err)
}

func setCredits(ctx context.Context, tx pgx.Tx, e CreditEntry) (bool, error) {
	// The lock makes this wait for a build that is being admitted or charged.
	var locked int64
	if err := tx.QueryRow(ctx, `select id from workspaces where id = $1 for update`, e.WorkspaceID).Scan(&locked); err != nil {
		return false, notFound(err)
	}
	tag, err := tx.Exec(ctx, `
		insert into build_credits (workspace_id, entry_key, credits, description, payment_intent, created_at)
		values ($1, $2, $3, $4, $5, $6)
		on conflict (entry_key) do update set credits = excluded.credits, description = excluded.description
		where build_credits.workspace_id = excluded.workspace_id and build_credits.credits <> excluded.credits`,
		e.WorkspaceID, e.Key, e.Credits, e.Description, e.PaymentIntent, e.CreatedAt)
	return err == nil && tag.RowsAffected() == 1, err
}

func (p *Postgres) SetBuildCredits(ctx context.Context, e CreditEntry) (bool, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	changed, err := setCredits(ctx, tx, e)
	if err != nil {
		return false, err
	}
	return changed, tx.Commit(ctx)
}

func (p *Postgres) BuildCreditEntries(ctx context.Context, workspaceID int64, limit int) ([]CreditEntry, error) {
	rows, err := p.pool.Query(ctx, `select `+creditColumns+` from build_credits where workspace_id = $1 order by id desc limit $2`, workspaceID, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (CreditEntry, error) { return scanCredit(row) })
}

func (p *Postgres) CreditPurchase(ctx context.Context, paymentIntent string) (CreditEntry, error) {
	if paymentIntent == "" {
		return CreditEntry{}, ErrNotFound
	}
	return scanCredit(p.pool.QueryRow(ctx, `select `+creditColumns+` from build_credits where payment_intent = $1 and credits > 0 order by id limit 1`, paymentIntent))
}

func (m *Memory) setCreditsLocked(e CreditEntry) (bool, error) {
	if _, ok := m.workspaces.byID[e.WorkspaceID]; !ok {
		return false, ErrNotFound
	}
	for i := range m.builds.credits {
		if old := &m.builds.credits[i]; old.Key == e.Key {
			if old.WorkspaceID != e.WorkspaceID || old.Credits == e.Credits {
				return false, nil
			}
			old.Credits, old.Description = e.Credits, e.Description
			return true, nil
		}
	}
	e.ID = m.id()
	m.builds.credits = append(m.builds.credits, e)
	return true, nil
}

func (m *Memory) SetBuildCredits(_ context.Context, e CreditEntry) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.setCreditsLocked(e)
}

func (m *Memory) BuildCreditEntries(_ context.Context, workspaceID int64, limit int) ([]CreditEntry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []CreditEntry{}
	for _, e := range slices.Backward(m.builds.credits) {
		if e.WorkspaceID == workspaceID && len(out) < limit {
			out = append(out, e)
		}
	}
	return out, nil
}

func (m *Memory) CreditPurchase(_ context.Context, paymentIntent string) (CreditEntry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, e := range m.builds.credits {
		if paymentIntent != "" && e.PaymentIntent == paymentIntent && e.Credits > 0 {
			return e, nil
		}
	}
	return CreditEntry{}, ErrNotFound
}
