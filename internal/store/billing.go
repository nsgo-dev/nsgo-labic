package store

import (
	"strings"
	"time"
)

// billingOS maps an agent runtime OS to the rate table key.
func billingOS(osName string) string {
	switch strings.ToLower(strings.TrimSpace(osName)) {
	case "darwin", "macos":
		return "macos"
	case "windows":
		return "windows"
	default:
		return "linux"
	}
}

// reservationRate resolves one minute of credits for an agent OS. A missing
// or non-positive rate falls back to one credit, matching job settlement.
func reservationRate(rateForOS func(string) (int64, bool), osName string) int64 {
	if rateForOS != nil {
		if rate, ok := rateForOS(billingOS(osName)); ok && rate > 0 {
			return rate
		}
	}
	return 1
}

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
