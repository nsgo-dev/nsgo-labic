package store

import "time"

// LedgerEntry is one immutable credit movement. Platform job billing writes
// negative deltas; the CLI writes positive grants.
type LedgerEntry struct {
	ID               int64
	UserID           int64
	DeltaCredits     int64
	OS               string
	Minutes          int64
	CreditsPerMinute int64
	Reason           string
	JobID            *int64
	CreatedAt        time.Time
}
