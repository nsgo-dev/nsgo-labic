package store

import (
	"slices"
	"time"
)

// LaunchLimits is what the plan of a workspace allows its builds to use.
type LaunchLimits struct {
	// Paid workspaces go before the others.
	Paid bool
	// Workspace is how many builds of the workspace may have a machine, on every system together.
	Workspace int
	// Platform is how many of the platform's machines with the same system may exist when a build of this workspace starts.
	Platform int
	// Budget holds back a build on the launcher's machines that does not fit into it. Zero values mean no limit.
	Budget MachineTime
}

// Launch says which build may get a machine, and holds the token hash of that machine.
type Launch struct {
	// WorkspaceMax, PlatformMax and Budget limit every workspace when LimitsOf is nil.
	WorkspaceMax int
	PlatformMax  int
	Budget       MachineTime
	// LimitsOf returns the limits of a workspace as the store has it at the moment of the launch. It must not use the store.
	LimitsOf     func(Workspace) LaunchLimits
	TokenHash    string
	RunnerSuffix string
	// Held are queued builds that wait although a slot is free.
	Held []int64
}

func (l Launch) limits(w Workspace) LaunchLimits {
	if l.LimitsOf != nil {
		return l.LimitsOf(w)
	}
	return LaunchLimits{Workspace: l.WorkspaceMax, Platform: l.PlatformMax, Budget: l.Budget}
}

// BuildQueue is what waits for the machines of one system and pool.
type BuildQueue struct {
	// Machines is how many of the platform's machines with this system exist.
	Machines   int
	Workspaces []WaitingWorkspace
}

// WaitingWorkspace is a workspace with queued builds.
type WaitingWorkspace struct {
	Workspace
	// Running is how many of its builds have a machine, of any system and pool.
	Running    int
	LastLaunch time.Time
	// Builds are its queued builds, oldest first.
	Builds []WaitingBuild
}

type WaitingBuild struct {
	ID         int64
	MaxMinutes int64
	NotBefore  *time.Time
}

func (b WaitingBuild) due(now time.Time) bool { return b.NotBefore == nil || !b.NotBefore.After(now) }

// candidate is the build that a workspace would start next.
type candidate struct {
	workspace *WaitingWorkspace
	build     WaitingBuild
	limits    LaunchLimits
}

// before reports whether c gets a machine before other: paid plans first, then the workspace with the fewest machines, then the one whose last launch is the longest ago, then the older build.
func (c candidate) before(other candidate) bool {
	switch a, b := c.workspace, other.workspace; {
	case c.limits.Paid != other.limits.Paid:
		return c.limits.Paid
	case a.Running != b.Running:
		return a.Running < b.Running
	case !a.LastLaunch.Equal(b.LastLaunch):
		return a.LastLaunch.Before(b.LastLaunch)
	}
	return c.build.ID < other.build.ID
}

// first returns the candidate whose turn it is, or false without any.
func first(candidates []candidate) (candidate, bool) {
	if len(candidates) == 0 {
		return candidate{}, false
	}
	return slices.MinFunc(candidates, func(a, b candidate) int {
		switch {
		case a.before(b):
			return -1
		case b.before(a):
			return 1
		}
		return 0
	}), true
}

// ready returns the candidates that may start now. Within a workspace the oldest build goes first, and only a held one or one that waits for its next try lets others pass.
func (q *BuildQueue) ready(l Launch, pool BuildPool, now time.Time) []candidate {
	var out []candidate
	for i := range q.Workspaces {
		w := &q.Workspaces[i]
		limits := l.limits(w.Workspace)
		if w.Running >= limits.Workspace || pool == PoolPlatform && q.Machines >= limits.Platform {
			continue
		}
		if at := slices.IndexFunc(w.Builds, func(b WaitingBuild) bool { return b.due(now) && !slices.Contains(l.Held, b.ID) }); at >= 0 {
			out = append(out, candidate{w, w.Builds[at], limits})
		}
	}
	return out
}

// withinBudget leaves out what does not fit beside the machine time that is reserved.
func withinBudget(candidates []candidate, reserved MachineTime, now time.Time) []candidate {
	return slices.DeleteFunc(candidates, func(c candidate) bool { return !c.limits.Budget.Admits(reserved, c.build.MaxMinutes, now) })
}

func hasBudget(candidates []candidate) bool {
	return slices.ContainsFunc(candidates, func(c candidate) bool { return c.limits.Budget != MachineTime{} })
}

// Ahead counts the builds that get a machine before the one with the id when machines become free one after another and no build is added. Builds that wait for their next try count. Held ones and those of a workspace that may run none do not.
func (q BuildQueue) Ahead(id int64, held []int64, limitsOf func(Workspace) LaunchLimits) int {
	workspaces, candidates := slices.Clone(q.Workspaces), []candidate{}
	for i := range workspaces {
		if len(held) > 0 {
			workspaces[i].Builds = slices.DeleteFunc(slices.Clone(workspaces[i].Builds), func(b WaitingBuild) bool { return slices.Contains(held, b.ID) })
		}
		if limits := limitsOf(workspaces[i].Workspace); limits.Workspace > 0 && len(workspaces[i].Builds) > 0 {
			candidates = append(candidates, candidate{&workspaces[i], workspaces[i].Builds[0], limits})
		}
	}
	for ahead := 0; ; ahead++ {
		next, ok := first(candidates)
		if !ok || next.build.ID == id {
			return ahead
		}
		w := next.workspace
		w.Running++
		w.Builds = w.Builds[1:]
		at := slices.IndexFunc(candidates, func(c candidate) bool { return c.workspace == w })
		if len(w.Builds) == 0 {
			candidates = slices.Delete(candidates, at, at+1)
			continue
		}
		candidates[at].build = w.Builds[0]
		// Its turn is over, so it goes behind those with as many machines.
		for _, other := range candidates {
			if !w.LastLaunch.After(other.workspace.LastLaunch) {
				w.LastLaunch = other.workspace.LastLaunch.Add(1)
			}
		}
	}
}
