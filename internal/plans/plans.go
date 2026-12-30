// Package plans defines what each NSGo Cloud plan includes. See
// docs/nsgo-cloud.md for prices and the cost model.
package plans

import "github.com/nsgo-dev/nsgo-labic/internal/store"

// Unlimited marks a limit that a plan does not apply.
const Unlimited = -1

type Plan struct {
	ID      string
	Name    string
	Price   string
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
	// Members is how many people a workspace may have.
	Members int
}

// All lists the plans from the smallest to the largest. The first one applies
// to personal workspaces without a paid plan.
var All = []Plan{
	{ID: "free", Name: "Free", Price: "$0", Credits: 100, Builds: 15, Concurrency: 1, MaxMinutes: 15, RetentionDays: 7, PackageBytes: 1 << 30, Members: 1},
	{ID: "starter", Name: "Starter", Price: "$19/month", Private: true, Signing: true, Apple: true, Credits: 600, Builds: 150, Concurrency: 2, MaxMinutes: 30, RetentionDays: 30, PackageBytes: 5 << 30, Members: 5},
	{ID: "team", Name: "Team", Price: "$149/month", Private: true, Signing: true, Apple: true, Credits: 4000, Builds: 1000, Concurrency: 5, MaxMinutes: 60, RetentionDays: 90, PackageBytes: 5 << 30, Members: 25},
	{ID: "enterprise", Name: "Enterprise", Price: "Contract", Private: true, Signing: true, Apple: true, SelfHosted: true, Credits: Unlimited, Builds: Unlimited, Concurrency: 20, MaxMinutes: 120, RetentionDays: 365, PackageBytes: 5 << 30, Members: Unlimited},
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
var None = Plan{ID: "none", Name: "No plan", Price: "-", Concurrency: 1, MaxMinutes: 1, RetentionDays: 7, PackageBytes: 1 << 30, Members: 1}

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
