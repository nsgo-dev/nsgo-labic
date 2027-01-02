package server

import (
	"context"
	"net/http"
	"slices"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/plans"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

// newBuildView is a form that starts builds: the sentence on the builds page, or the page for a new build.
type newBuildView struct {
	Repos []cloudapi.Repository
	// Repository, Ref, AppDir, Channel, Signing and Pool are what the form shows first: what was typed before a refusal, or a proposal.
	Repository, Ref, AppDir, Channel, Signing, Pool string
	Grid                                            targetGrid
	// SelfHosted is set when the workspace has build hosts to choose.
	SelfHosted bool
	// MaxMinutes is how long the plan lets a build run, which is what is reserved for each.
	MaxMinutes int64
	// Commit is set in a form for more targets of a commit that has builds already. CommitOf is one of them.
	Commit   *commitHead
	CommitOf string
	Form     formState
}

// targetGrid is the choice of targets, with a row for each system.
type targetGrid struct{ Systems []gridSystem }

type gridSystem struct {
	// ID also names the tile.
	ID, Name string
	Targets  []gridTarget
	// Rate is the credits that a minute costs on the platform's machines, or 0 when only the workspace's own hosts build the system.
	Rate int64
	// Closed says in a few words why the workspace cannot build the system. Such a row has no targets. The link, which can be empty, is what a person can do.
	Closed string
	Fix    pageLink
}

type gridTarget struct {
	ID, Name string
	// Short is the name beside that of its system, such as ARM64.
	Short   string
	Rate    int64
	Checked bool
	// Store reports whether there is an app store package.
	Store bool
	// Platform and Own say whose machines can build it.
	Platform, Own bool
}

// Checked are the chosen targets.
func (g targetGrid) Checked() []gridTarget {
	return slices.DeleteFunc(g.Targets(), func(t gridTarget) bool { return !t.Checked })
}

// Targets are the targets of all systems.
func (g targetGrid) Targets() (targets []gridTarget) {
	for _, system := range g.Systems {
		targets = append(targets, system.Targets...)
	}
	return targets
}

// keep leaves out the targets that do not match, and systems without any.
func (g *targetGrid) keep(match func(gridTarget) bool) {
	systems := []gridSystem{}
	for _, system := range g.Systems {
		system.Targets = slices.DeleteFunc(slices.Clone(system.Targets), func(t gridTarget) bool { return !match(t) })
		if len(system.Targets) > 0 {
			systems = append(systems, system)
		}
	}
	g.Systems = systems
}

// gridRows are the rows of every grid of targets.
var gridRows = []struct {
	id, name string
	targets  []struct{ id, short string }
}{
	{"linux", "Linux", []struct{ id, short string }{{"linux_x64", "x64"}, {"linux_arm64", "ARM64"}}},
	{"windows", "Windows", []struct{ id, short string }{{"windows_x64", "x64"}, {"windows_arm64", "ARM64"}}},
	{"android", "Android", []struct{ id, short string }{{"android_arm64", "ARM64"}}},
	{"web", "Web", []struct{ id, short string }{{"web", "Site"}}},
	{"macos", "macOS", []struct{ id, short string }{{"macos_universal", "Universal"}, {"macos_arm64", "Apple silicon"}, {"macos_x64", "Intel"}}},
	{"ios", "Apple devices", []struct{ id, short string }{{"ios", "iOS"}, {"tvos", "tvOS"}, {"watchos", "watchOS"}}},
}

// targetGrid returns the targets that the workspace can build, and says of Apple's systems why it cannot.
func (s *Server) targetGrid(ctx context.Context, workspace store.Membership, checked func(id string) bool) (targetGrid, error) {
	offered, err := s.buildTargets(ctx, workspace)
	if err != nil {
		return targetGrid{}, err
	}
	plan, grid := plans.ForWorkspace(workspace.Workspace), targetGrid{}
	for _, row := range gridRows {
		system := gridSystem{ID: row.id, Name: row.name}
		for _, target := range row.targets {
			at := slices.IndexFunc(offered, func(t cloudapi.Target) bool { return t.ID == target.id })
			if at < 0 {
				continue
			}
			known, _ := lookupTarget(target.id)
			cell := gridTarget{
				ID: target.id, Name: known.Label, Short: target.short, Store: known.Store, Checked: checked(target.id),
				Platform: slices.Contains(offered[at].Pools, cloudapi.PoolPlatform), Own: slices.Contains(offered[at].Pools, cloudapi.PoolSelf),
			}
			if cell.Platform {
				cell.Rate = 1
				if rate, ok := s.cfg.RateForOS(s.platformOS(known, workspace.ID)); ok && rate > 0 {
					cell.Rate = rate
				}
				system.Rate = cell.Rate
			}
			system.Targets = append(system.Targets, cell)
		}
		if len(system.Targets) == 0 && (row.id == "macos" || row.id == "ios") {
			switch {
			case s.cfg.Builds.Apple == config.AppleWaitlist:
				system.Closed, system.Fix = "Waiting list", s.support().contact("Join it", "Waiting list for Apple targets")
			case s.sellsApple() && !plan.Apple:
				system.Closed, system.Fix = "Needs a paid plan", s.planLink(workspace.Role)
			}
		}
		if len(system.Targets) > 0 || system.Closed != "" {
			grid.Systems = append(grid.Systems, system)
		}
	}
	return grid, nil
}

// planLink leads people who can change the plan to it.
func (s *Server) planLink(role store.Role) pageLink {
	if !role.AtLeast(store.RoleAdmin) {
		return pageLink{}
	}
	return pageLink{URL: "/billing", Label: "Open billing"}
}

// newBuild returns the form for a new build with what was typed into a refused one, or with the repository and the targets of the latest commit and its default branch.
func (s *Server) newBuild(ctx context.Context, user store.User, workspace store.Membership, form formState) (*newBuildView, error) {
	const id = "new-build"
	view := &newBuildView{MaxMinutes: plans.ForWorkspace(workspace.Workspace).MaxMinutes, Form: form}
	repos, err := s.buildRepositories(ctx, user.ID, workspace.ID)
	if err != nil {
		return nil, err
	}
	view.Repos = apiAll(repos, apiRepository)
	last, err := s.store.BuildsByWorkspace(ctx, workspace.ID, store.BuildFilter{Limit: 1})
	if err == nil && len(last) > 0 {
		last, err = s.store.CommitBuilds(ctx, last[0])
	}
	if err != nil {
		return nil, err
	}
	proposed := ""
	if len(repos) > 0 {
		proposed = view.Repos[0].ID
	}
	if len(last) > 0 {
		if known := apiID(last[0].RepositoryGitHubID); slices.ContainsFunc(view.Repos, func(r cloudapi.Repository) bool { return r.ID == known }) {
			proposed = known
		}
	}
	view.Repository = form.Value(id, "repository", proposed)
	branch := "main"
	for _, repo := range view.Repos {
		if repo.ID == view.Repository && repo.DefaultBranch != "" {
			branch = repo.DefaultBranch
		}
	}
	view.Ref, view.AppDir = form.Value(id, "ref", branch), form.Value(id, "app_dir", ".")
	view.Channel, view.Signing, view.Pool = form.Value(id, "channel", ""), form.Value(id, "signing", ""), form.Value(id, "pool", "platform")
	view.Grid, err = s.targetGrid(ctx, workspace, func(target string) bool {
		if form.Refused != nil && form.ID == id {
			return form.Has(id, "target", target)
		}
		return slices.ContainsFunc(last, func(b store.Build) bool { return b.Target == target })
	})
	view.SelfHosted = slices.ContainsFunc(view.Grid.Targets(), func(t gridTarget) bool { return t.Own })
	return view, err
}

func (s *Server) handleNewBuildPage(w http.ResponseWriter, r *http.Request) {
	user, workspace, ok := s.workspaceUser(w, r, store.RoleDeveloper)
	if !ok {
		return
	}
	s.renderNewBuild(w, r, user, workspace, formState{})
}

// renderNewBuild shows the page for a new build. With the id of a build in commit_of, it is for more targets of that commit.
func (s *Server) renderNewBuild(w http.ResponseWriter, r *http.Request, user store.User, workspace store.Membership, form formState) {
	ctx := r.Context()
	view, err := s.newBuild(ctx, user, workspace, form)
	if err != nil {
		s.buildFailure(w, r, "Could not load your repositories.", err)
		return
	}
	// More options posts the draft to this page without creating builds or putting the form's CSRF token in the URL.
	if r.Method == http.MethodPost && form.Refused == nil {
		draft := buildForm(r)
		if !slices.ContainsFunc(view.Repos, func(repo cloudapi.Repository) bool { return repo.ID == draft.RepositoryID }) {
			s.fail(w, r, http.StatusBadRequest, "Choose a repository.")
			return
		}
		view.Repository, view.Ref = draft.RepositoryID, draft.Ref
		for _, system := range view.Grid.Systems {
			for i, target := range system.Targets {
				system.Targets[i].Checked = slices.Contains(draft.Targets, target.ID)
			}
		}
	}
	id := ""
	if r.Method == http.MethodGet {
		id = r.URL.Query().Get("commit_of")
	} else if form.Refused != nil {
		id = form.values.Get("commit_of")
	}
	if id != "" {
		build, _, err := s.memberBuild(ctx, user, id, store.RoleDeveloper)
		if err == nil && build.WorkspaceID != workspace.ID {
			err = refuse(cloudapi.CodeNotFound, "That build does not exist.")
		}
		if err != nil {
			s.buildFailure(w, r, "Could not load the build.", err)
			return
		}
		commit := commitOf(build)
		view.Commit, view.CommitOf = &commit, id
		if form.Refused == nil {
			view.AppDir, view.Channel, view.Signing, view.Pool = build.AppDir, build.Channel, string(build.SigningPolicy), string(build.Pool)
			for _, system := range view.Grid.Systems {
				for i := range system.Targets {
					system.Targets[i].Checked = false
				}
			}
		}
	}
	s.allowGitHubRedirect(w)
	s.render(w, r, "builds-new", pageData{
		Status: form.status(), User: &user, ActiveNav: "builds", CSRF: s.ensureCSRF(w, r), NewBuild: view, BuildPause: s.buildPause(ctx),
	})
}
