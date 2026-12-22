// Package plans defines what each NSGo Cloud plan includes. See
// docs/nsgo-cloud.md for prices and the cost model.
package plans

import "github.com/nsgo-dev/nsgo-labic/internal/store"

// Unlimited marks a limit that a plan does not apply.
const Unlimited = -1

type Plan struct {
	ID            string
	Name          string
	Price         string
	Private       bool
	Signing       bool
	Credits       int64
	Builds        int64
	Concurrency   int
	MaxMinutes    int64
	RetentionDays int
}

// All lists the plans from the smallest to the largest. The first one applies
// to accounts without a plan.
var All = []Plan{
	{ID: "free", Name: "Free", Price: "$0", Credits: 100, Builds: 15, Concurrency: 1, MaxMinutes: 15, RetentionDays: 7},
	{ID: "starter", Name: "Starter", Price: "$19/month", Private: true, Signing: true, Credits: 600, Builds: 150, Concurrency: 2, MaxMinutes: 30, RetentionDays: 30},
	{ID: "team", Name: "Team", Price: "$149/month", Private: true, Signing: true, Credits: 4000, Builds: 1000, Concurrency: 5, MaxMinutes: 60, RetentionDays: 90},
	{ID: "enterprise", Name: "Enterprise", Price: "Contract", Private: true, Signing: true, Credits: Unlimited, Builds: Unlimited, Concurrency: 20, MaxMinutes: 120, RetentionDays: 365},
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

// ForAccount resolves a stored plan name. An empty or unknown name gets the
// free plan, so a bad row never grants paid features.
func ForAccount(id string) Plan {
	if plan, ok := Lookup(id); ok {
		return plan
	}
	return All[0]
}

// Limits returns the limits the store enforces.
func (p Plan) Limits() store.BuildLimits {
	return store.BuildLimits{Credits: p.Credits, Builds: p.Builds, MaxMinutes: p.MaxMinutes}
}
