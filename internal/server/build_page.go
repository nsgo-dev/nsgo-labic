package server

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/i18n"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

// buildView is the page of one build.
type buildView struct {
	buildRow
	Commit commitHead
	Detail cloudapi.BuildDetail
	// Machine is the build as the platform runs it.
	Machine store.Build
	// Packages are what people install, and Files what comes with them, such as checksums.
	Packages, Files []packageView
	Steps           []buildStep
	// Siblings are the newest builds of the commit for each target, this one included.
	Siblings []buildRow
	// More are the packages of the siblings, for a build that succeeded.
	More []siblingPackage
	// Newer is set when a later build of the commit made the same target.
	Newer *buildRow
	// Workspace is the name of the workspace of the build when another one is selected.
	Workspace string
	// Extend is set when the person can add targets to the commit.
	Extend bool
	Log    logView
	// HelpURL explains why builds fail.
	HelpURL string
	Form    formState
}

type packageView struct{ cloudapi.Package }

func (p packageView) SizeText() string { return sizeText(p.Size) }

// siblingPackage is a package of another build of the commit.
type siblingPackage struct {
	packageView
	Build buildRow
}

// buildStep is one of the stops of a build.
type buildStep struct {
	Name string
	// At is nil until the build gets there.
	At *time.Time
	// After is the time since the stop before.
	After string
	// Now marks the stop where the build is.
	Now bool
}

func packageViews(all []cloudapi.Package) []packageView {
	views := make([]packageView, len(all))
	for i, p := range all {
		views[i] = packageView{p}
	}
	return views
}

// stepsOf returns the stops of a build with their times.
func stepsOf(b store.Build) []buildStep {
	steps := []buildStep{{Name: "Queued", At: &b.CreatedAt}, {Name: "Machine", At: b.LaunchedAt}, {Name: "Building", At: b.ClaimedAt}, {Name: "Packages"}}
	switch b.Status {
	case store.BuildAwaitingApproval:
	case store.BuildQueued:
		// The time of a machine that did not start says nothing.
		steps[0].Now, steps[1].At = true, nil
	case store.BuildLaunching:
		steps[1].Now = true
	case store.BuildRunning:
		steps[2].Now = true
	case store.BuildSucceeded:
		steps[3].At = b.FinishedAt
	default:
		steps[3] = buildStep{Name: stateWords[string(b.Status)], At: b.FinishedAt}
	}
	// An approval comes before the queue.
	if b.ApprovalAskedAt != nil {
		steps[0].At = b.ApprovedAt
		steps = slices.Insert(steps, 0, buildStep{Name: "Approval", At: b.ApprovalAskedAt, Now: b.Status == store.BuildAwaitingApproval})
	}
	last := b.CreatedAt
	for i := range steps {
		if at := steps[i].At; at != nil {
			if i > 0 {
				steps[i].After = took(at.Sub(last))
			}
			last = *at
		}
	}
	return steps
}

// siblingsOf returns the newest build of the commit for each target and channel, in the order of all targets. The build of the page stands for its own target, and newer is the newest later one of it.
func siblingsOf(build store.Build, commit []store.Build) (siblings []store.Build, newer *store.Build) {
	siblings = []store.Build{build}
	for _, other := range commit {
		if other.Target == build.Target && other.Channel == build.Channel {
			if other.ID > build.ID && newer == nil {
				newer = &other
			}
			continue
		}
		if !slices.ContainsFunc(siblings, func(b store.Build) bool { return b.Target == other.Target && b.Channel == other.Channel }) {
			siblings = append(siblings, other)
		}
	}
	place := func(b store.Build) int {
		return slices.IndexFunc(allBuildTargets, func(t buildTarget) bool { return t.ID == b.Target })
	}
	slices.SortStableFunc(siblings, func(a, b store.Build) int {
		if by := place(a) - place(b); by != 0 {
			return by
		}
		return strings.Compare(a.Channel, b.Channel)
	})
	return siblings, newer
}

// loadSiblings adds the other builds of the commit to the page, and their packages to that of a finished build.
func (s *Server) loadSiblings(ctx context.Context, view *buildView, workspace store.Workspace, paused bool) error {
	commit, err := s.store.CommitBuilds(ctx, view.Machine)
	if err != nil {
		return err
	}
	siblings, newer := siblingsOf(view.Machine, commit)
	lines := s.queueLines()
	if newer != nil {
		row, err := s.rowOf(ctx, lines, workspace, paused, *newer)
		if err != nil {
			return err
		}
		view.Newer = &row
	}
	for _, sibling := range siblings {
		row, err := s.rowOf(ctx, lines, workspace, paused, sibling)
		if err != nil {
			return err
		}
		view.Siblings = append(view.Siblings, row)
		if view.Machine.Status != store.BuildSucceeded || sibling.Status != store.BuildSucceeded || sibling.ID == view.Machine.ID {
			continue
		}
		artifacts, err := s.store.BuildArtifacts(ctx, sibling.ID)
		if err != nil {
			return err
		}
		packages, _ := cloudapi.SortPackages(apiAll(artifacts, apiPackage))
		for _, p := range packages {
			view.More = append(view.More, siblingPackage{packageView: packageView{p}, Build: row})
		}
	}
	return nil
}

func (s *Server) renderBuild(w http.ResponseWriter, r *http.Request, user store.User, build store.Build, role store.Role, form formState) {
	ctx := r.Context()
	workspace, err := s.store.WorkspaceByID(ctx, build.WorkspaceID)
	if err != nil {
		s.buildFailure(w, r, "Could not load the workspace.", err)
		return
	}
	view := &buildView{Commit: commitOf(build), Machine: build, Steps: stepsOf(build), Form: form}
	pause := s.buildPause(ctx)
	if view.buildRow, err = s.rowOf(ctx, s.queueLines(), workspace, pause != "", build); err != nil {
		s.buildFailure(w, r, "Could not load the build.", err)
		return
	}
	if view.Detail, err = s.buildDetail(ctx, build, role); err != nil {
		s.buildFailure(w, r, "Could not load the packages.", err)
		return
	}
	// The page already shows a pause of all builds.
	if build.Status == store.BuildQueued && pause == "" {
		if view.Detail.Reason, err = s.waitReason(ctx, build); err != nil {
			s.buildFailure(w, r, "Could not load the build.", err)
			return
		}
	}
	view.Signing = view.Detail.Signing
	packages, files := cloudapi.SortPackages(view.Detail.Packages)
	view.Packages, view.Files = packageViews(packages), packageViews(files)
	if err := s.loadSiblings(ctx, view, workspace, pause != ""); err != nil {
		s.buildFailure(w, r, "Could not load the builds of the commit.", err)
		return
	}
	log, err := s.buildLog(ctx, build, "", maxBuildLogLines)
	if err != nil {
		s.buildFailure(w, r, "Could not load the log.", err)
		return
	}
	excerpt := []store.BuildLogLine{}
	if build.Status == store.BuildFailed {
		view.HelpURL = s.docsURL("builds", "when-a-build-fails")
		if excerpt, err = s.store.BuildFailureLines(ctx, build.ID); err != nil {
			s.buildFailure(w, r, "Could not load the log.", err)
			return
		}
	}
	view.Log = readLog(log, excerpt)
	if selected, err := s.currentWorkspace(r, user.ID); err == nil && selected.ID != build.WorkspaceID {
		view.Workspace = workspace.Name
	}
	view.Extend = view.Workspace == "" && role.AtLeast(store.RoleDeveloper)
	s.allowGitHubRedirect(w)
	s.render(w, r, "build", pageData{
		Title:  buildTitle(s.languageOf(r), build, view.Commit.Name()),
		Status: form.status(), User: &user, ActiveNav: "builds", CSRF: s.ensureCSRF(w, r), Build: view, BuildPause: pause,
	})
}

// buildTitle is the text of the browser's tab: Windows x64 failed, main.
func buildTitle(lang i18n.Lang, build store.Build, commit string) string {
	state := lang.T(stateWords[string(build.Status)])
	if lang == i18n.English {
		state = strings.ToLower(state)
	}
	return lang.T(targetName(build.Target)) + " " + state + ", " + commit
}
