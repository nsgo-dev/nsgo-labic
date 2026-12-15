package store

import "time"

// CloudAccount is a cloud project the user authorized. Credentials are stored
// encrypted and never returned by the store.
type CloudAccount struct {
	ID              int64
	UserID          int64
	Provider        string
	Name            string
	Project         string
	Zone            string
	MachineType     string
	Image           string
	Network         string
	Subnet          string
	CreatedAt       time.Time
	LastValidatedAt *time.Time
	RevokedAt       *time.Time
}

func (c CloudAccount) IsOpen() bool { return c.RevokedAt == nil }
