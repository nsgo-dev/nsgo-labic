// Package plans defines what each NSGo Cloud plan includes. See
// docs/nsgo-cloud.md for prices and the cost model.
package plans

import (
	"fmt"

	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

// Unlimited marks a limit that a plan does not apply.
const Unlimited = -1

// Contract is the Cents of a plan whose price is negotiated.
const Contract = -1

// Prepaid build credits are sold in packs. The Stripe price is for one pack, and "labic-server check" compares it with PackCents.
const (
	PackCredits = 1000
	PackCents   = 1500
)

const gib = 1 << 30

type Plan struct {
	ID   string
	Name string
	// Cents is the price of a month in US cents, or Contract. The Stripe price must be the same.
	Cents   int64
	Private bool
	Signing bool
	// Apple allows builds on the platform's Macs, which cost the most.
	Apple bool
	// SelfHosted allows builds on the workspace's own build hosts.
	SelfHosted    bool
	Credits       int64
	Builds        int64
	Concurrency   int
	MaxMinutes    int64
	RetentionDays int
	// PackageBytes is what the packages of one build may have in total.
	PackageBytes int64
	// StorageBytes is what the packages of all builds of a workspace may have at one time. PackageBytes, StorageBytes and DownloadBytes only refuse new packages.
	StorageBytes int64
	// DownloadBytes is how much of its packages a workspace may have downloaded in a month.
	DownloadBytes int64
	// SendBytes is what the machine of a build may send before it is slowed down.
	SendBytes int64
	// Members is how many people a workspace may have.
	Members int
}

// All lists the plans from the smallest to the largest. The first one applies
// to personal workspaces without a paid plan.
//
// StorageBytes, DownloadBytes and SendBytes are first values from the cost model, not from measurements: at the list prices in docs/nsgo-cloud.md, the storage and downloads of a paid plan cost less than half of its price when they are used up. Machine time and SendBytes come on top.
var All = []Plan{
	{ID: "free", Name: "Free", Credits: 100, Builds: 15, Concurrency: 1, MaxMinutes: 15, RetentionDays: 7, PackageBytes: 1 * gib, StorageBytes: 2 * gib, DownloadBytes: 5 * gib, SendBytes: 2 * gib, Members: 1},
	{ID: "starter", Name: "Starter", Cents: 1900, Private: true, Signing: true, Apple: true, Credits: 600, Builds: 150, Concurrency: 2, MaxMinutes: 30, RetentionDays: 30, PackageBytes: 5 * gib, StorageBytes: 25 * gib, DownloadBytes: 50 * gib, SendBytes: 10 * gib, Members: 5},
	{ID: "team", Name: "Team", Cents: 14900, Private: true, Signing: true, Apple: true, Credits: 4000, Builds: 1000, Concurrency: 5, MaxMinutes: 60, RetentionDays: 90, PackageBytes: 5 * gib, StorageBytes: 250 * gib, DownloadBytes: 400 * gib, SendBytes: 10 * gib, Members: 25},
	{ID: "enterprise", Name: "Enterprise", Cents: Contract, Private: true, Signing: true, Apple: true, SelfHosted: true, Credits: Unlimited, Builds: Unlimited, Concurrency: 20, MaxMinutes: 120, RetentionDays: 365, PackageBytes: 5 * gib, StorageBytes: 1024 * gib, DownloadBytes: 2048 * gib, SendBytes: 10 * gib, Members: Unlimited},
}

// Lookup returns the plan with the id.
func Lookup(id string) (Plan, bool) {
	for _, plan := range All {
		if plan.ID == id {
			return plan, true
		}
	}
	return Plan{}, false
}

// None applies to team workspaces without a paid plan. The free allowance belongs
// to people, so creating more workspaces does not add free builds.
var None = Plan{ID: "none", Name: "No plan", Concurrency: 1, MaxMinutes: 1, RetentionDays: 7, PackageBytes: 1 * gib, StorageBytes: 2 * gib, DownloadBytes: 5 * gib, SendBytes: 2 * gib, Members: 1}

// Price is the price as the pages show it.
func (p Plan) Price() string {
	switch {
	case p.ID == None.ID:
		return "-"
	case p.Cents == Contract:
		return "Contract"
	case p.Cents == 0:
		return "$0"
	}
	return Dollars(p.Cents) + "/month"
}

// Dollars writes an amount of US cents without the cents of a whole number of dollars.
func Dollars(cents int64) string {
	if cents%100 == 0 {
		return fmt.Sprintf("$%d", cents/100)
	}
	return fmt.Sprintf("$%d.%02d", cents/100, cents%100)
}

// ForWorkspace resolves the plan stored with a workspace. An empty or unknown
// name never grants paid features.
func ForWorkspace(w store.Workspace) Plan {
	if plan, ok := Lookup(w.Plan); ok && plan.ID != All[0].ID {
		return plan
	}
	if w.Personal() {
		return All[0]
	}
	return None
}

// Paid reports whether the workspace pays for the plan.
func (p Plan) Paid() bool { return p.ID != All[0].ID && p.ID != None.ID }

// Limits returns the limits the store enforces.
func (p Plan) Limits() store.BuildLimits {
	return store.BuildLimits{Credits: p.Credits, Builds: p.Builds, MaxMinutes: p.MaxMinutes}
}

// Packages returns the limits of all packages of a workspace.
func (p Plan) Packages() store.PackageLimits {
	return store.PackageLimits{Stored: p.StorageBytes, Downloaded: p.DownloadBytes}
}
