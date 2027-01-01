package server

import (
	"cmp"
	"context"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/plans"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

// statusFilters are the states that the list of builds can be narrowed to. The one that people look for comes first.
var statusFilters = []store.BuildStatus{
	store.BuildAwaitingApproval, store.BuildFailed, store.BuildRunning, store.BuildQueued, store.BuildLaunching, store.BuildSucceeded, store.BuildCancelled, store.BuildError,
}

// buildsView is the page with the list of builds.
type buildsView struct {
	Workspace cloudapi.Workspace
	Plan      plans.Plan
	// Composer is the sentence that starts a build. It is nil for people who cannot build, and without a repository or a target.
	Composer *newBuildView
	Commits  []commitGroup
	List     buildList
	// First leads to the first package. It is nil once the workspace has one.
	First *firstSteps
}

// FirstVisit reports whether the page leads to the first build instead of listing builds.
func (v *buildsView) FirstVisit() bool { return v.First != nil && v.First.Latest == nil }

// firstSteps is how far a workspace without packages has come.
type firstSteps struct {
	// NeedsPlan is set for a team without a plan, which cannot build.
	NeedsPlan bool
	Connected bool
	// Waiting is set when nothing is connected because the person has yet to turn a repository on.
	Waiting bool
	// Latest is nil before the first build.
	Latest *cloudapi.Build
}

// Building reports whether the first package may still come from the latest build.
func (f firstSteps) Building() bool { return f.Latest != nil && !f.Latest.Status.Ended() }

// Number is what stands before a step. The choice of a plan comes before the first one, where it is needed.
func (f firstSteps) Number(step int) int {
	if f.NeedsPlan {
		return step + 1
	}
	return step
}

// Step is the step to take now: 0 is the choice of a plan, 1 the repository, 2 the build and 3 the packages.
func (f firstSteps) Step() int {
	switch {
	case f.NeedsPlan:
		return 0
	case !f.Connected:
		return 1
	case !f.Building():
		return 2
	}
	return 3
}

// buildList is what the page of builds shows besides the rows.
type buildList struct {
	Repository, Target, Status string
	Repositories               []cloudapi.Repository
	Targets                    []buildTarget
	Statuses                   []store.BuildStatus
	NewestURL, OlderURL        string
}

// Filtered reports whether the list leaves builds out.
func (l buildList) Filtered() bool { return l.Repository != "" || l.Target != "" || l.Status != "" }

// StatusURL is the list with another state, or with all states, and the other filters.
func (l buildList) StatusURL(status any) string {
	query := url.Values{}
	for name, value := range map[string]string{"repository": l.Repository, "target": l.Target, "status": statusText(status)} {
		if value != "" {
			query.Set(name, value)
		}
	}
	return listURL(query)
}

func statusText(status any) string {
	if s, ok := status.(store.BuildStatus); ok {
		return string(s)
	}
	return ""
}

func listURL(query url.Values) string {
	if len(query) == 0 {
		return "/builds"
	}
	return "/builds?" + query.Encode()
}

// link sets the addresses of the other parts of the list, which keep the filters.
func (l *buildList) link(r *http.Request, before, next string) {
	query := r.URL.Query()
	address := func(before string) string {
		query.Del("before")
		if before != "" {
			query.Set("before", before)
		}
		return listURL(query)
	}
	if before != "" {
		l.NewestURL = address("")
	}
	if next != "" {
		l.OlderURL = address(next)
	}
}

// commitHead names a commit and where it comes from.
type commitHead struct {
	Repository, RepositoryID string
	// Ref is the branch or tag, or the commit id itself when RefKind is empty.
	Ref, RefKind, CommitSHA string
}

func commitOf(b store.Build) commitHead {
	return commitHead{Repository: b.Repository, RepositoryID: apiID(b.RepositoryGitHubID), Ref: b.Ref, RefKind: b.RefKind, CommitSHA: b.CommitSHA}
}

// Name is the headline of a commit: its tag or branch, or a short commit id.
func (c commitHead) Name() string {
	if c.RefKind == "" && c.Ref == c.CommitSHA {
		return shortCommit(c.CommitSHA)
	}
	return c.Ref
}

// Icon is the symbol of the kind of ref.
func (c commitHead) Icon() string {
	switch c.RefKind {
	case store.RefTag:
		return "tag"
	case store.RefBranch:
		return "git-branch"
	}
	return "git-commit-horizontal"
}

func (c commitHead) RepositoryURL() string { return "https://github.com/" + c.Repository }
func (c commitHead) CommitURL() string     { return c.RepositoryURL() + "/commit/" + c.CommitSHA }

// commitGroup is the builds of one commit in the list, newest first.
type commitGroup struct {
	commitHead
	// Day is set for the first group of each day in UTC.
	Day    *time.Time
	Builds []buildRow
}

// Latest is the newest build of the group, whose start and author stand for all.
func (g commitGroup) Latest() buildRow { return g.Builds[0] }

// buildRow is a build with what only pages show.
type buildRow struct {
	cloudapi.Build
	// Wait says in a few words why a queued build has not started.
	Wait string
	// Seconds is how long a running build has been running.
	Seconds int64
}

// Duration is how long the machine worked on the build. It is empty until the build has ended.
func (b buildRow) Duration() string {
	if b.StartedAt == nil || b.FinishedAt == nil {
		return ""
	}
	return took(b.FinishedAt.Sub(*b.StartedAt))
}

// SoFar is the time of a running build when the page was made. A script goes on counting.
func (b buildRow) SoFar() string {
	if b.Status != cloudapi.BuildRunning || b.StartedAt == nil {
		return ""
	}
	return took(time.Duration(b.Seconds) * time.Second)
}

// Signed reports whether the packages carry the customer's signature.
func (b buildRow) Signed() bool {
	return b.Status == cloudapi.BuildSucceeded && b.Signing == cloudapi.SigningSigned
}

// SigningNote says in a few words what kept a build from signing, when someone can change it for this repository.
func (b buildRow) SigningNote() string {
	switch b.Signing {
	case cloudapi.SigningMissing:
		return "No credentials"
	case cloudapi.SigningExpired:
		return "Credential expired"
	case cloudapi.SigningRefNotAllowed:
		return "May not sign"
	}
	return ""
}

// rowOf adds what the page shows of a build at the moment. The lines are shared by all builds of a page.
func (s *Server) rowOf(ctx context.Context, lines *queueLines, workspace store.Workspace, paused bool, build store.Build) (buildRow, error) {
	row := buildRow{Build: apiBuild(build)}
	if build.Status == store.BuildRunning && build.ClaimedAt != nil {
		row.Seconds = max(int64(s.now().Sub(*build.ClaimedAt)/time.Second), 0)
	}
	// Above the list stands why none of its builds starts.
	if build.Status != store.BuildQueued || paused || workspace.Suspended != "" {
		return row, nil
	}
	if waits, err := s.holds(ctx, workspace, build); waits || err != nil {
		row.Wait = "signing paused"
		return row, err
	}
	if wait, err := s.budgetWait(ctx, build); wait != "" || err != nil {
		row.Wait = "free builds paused"
		return row, err
	}
	turn, err := lines.turn(ctx, workspace, build)
	if err != nil {
		return row, err
	}
	switch turn.waits {
	case waitsForRetry:
		row.Wait = "next try " + turn.retry.UTC().Format("15:04")
	case waitsForPlan:
		row.Wait = "after another"
	case waitsForProvider:
		row.Wait = "no machine yet"
	case waitsForMachine:
		if row.Wait = "next"; turn.ahead > 0 {
			row.Wait = commas(turn.ahead) + " ahead"
		}
	}
	return row, nil
}

// commitGroups returns a page of the list. No commit is split over two pages.
func (s *Server) commitGroups(ctx context.Context, user store.User, workspace store.Membership, f cloudapi.BuildFilter, paused bool) (groups []commitGroup, next string, err error) {
	filter, err := storeFilter(user, f)
	if err != nil {
		return nil, "", err
	}
	commits, more, err := s.store.BuildsByCommit(ctx, workspace.ID, filter)
	if err != nil {
		return nil, "", err
	}
	lines, last := s.queueLines(), time.Time{}
	for _, builds := range commits {
		group := commitGroup{commitHead: commitOf(builds[0])}
		if day := builds[0].CreatedAt.UTC().Truncate(24 * time.Hour); !day.Equal(last) {
			group.Day, last = &day, day
		}
		for _, build := range builds {
			row, err := s.rowOf(ctx, lines, workspace.Workspace, paused, build)
			if err != nil {
				return nil, "", err
			}
			group.Builds = append(group.Builds, row)
		}
		groups = append(groups, group)
	}
	if more {
		next = apiID(commits[len(commits)-1][0].ID)
	}
	return groups, next, nil
}

func (s *Server) handleBuildsPage(w http.ResponseWriter, r *http.Request) {
	user, workspace, ok := s.workspaceUser(w, r, store.RoleViewer)
	if !ok {
		return
	}
	s.renderBuilds(w, r, user, workspace, formState{})
}

func (s *Server) renderBuilds(w http.ResponseWriter, r *http.Request, user store.User, workspace store.Membership, form formState) {
	ctx, query := r.Context(), r.URL.Query()
	view := &buildsView{
		Plan: plans.ForWorkspace(workspace.Workspace),
		List: buildList{
			Repository: query.Get("repository"), Target: query.Get("target"), Status: query.Get("status"),
			Targets: allBuildTargets, Statuses: statusFilters,
		},
	}
	filter := cloudapi.BuildFilter{RepositoryID: view.List.Repository, Target: view.List.Target, Before: query.Get("before"), Limit: listPageSize}
	if view.List.Status != "" {
		filter.Status = []cloudapi.BuildStatus{cloudapi.BuildStatus(view.List.Status)}
	}
	var err error
	if view.Workspace, err = s.workspaceDetail(ctx, workspace); err != nil {
		s.buildFailure(w, r, "Could not load your usage.", err)
		return
	}
	pause := s.buildPause(ctx)
	next := ""
	if view.Commits, next, err = s.commitGroups(ctx, user, workspace, filter, pause != ""); err != nil {
		s.buildFailure(w, r, "Could not load your builds.", err)
		return
	}
	view.List.link(r, filter.Before, next)
	joined, err := s.store.WorkspaceRepositories(ctx, workspace.ID)
	if err != nil {
		s.buildFailure(w, r, "Could not load your repositories.", err)
		return
	}
	view.List.Repositories = apiAll(joined, apiRepository)
	// Most workspaces never have a build that waits for an approval. One can still wait after approvals were turned off.
	waits := view.List.Status == string(store.BuildAwaitingApproval) || slices.ContainsFunc(joined, func(repo store.WorkspaceRepository) bool { return repo.SigningApproval })
	if !waits {
		waiting, err := s.store.BuildsByWorkspace(ctx, workspace.ID, store.BuildFilter{Statuses: []store.BuildStatus{store.BuildAwaitingApproval}, Limit: 1})
		if err != nil {
			s.buildFailure(w, r, "Could not load your builds.", err)
			return
		}
		waits = len(waiting) > 0
	}
	if !waits {
		view.List.Statuses = slices.DeleteFunc(slices.Clone(statusFilters), func(status store.BuildStatus) bool { return status == store.BuildAwaitingApproval })
	}
	if workspace.Role.AtLeast(store.RoleDeveloper) {
		composer, err := s.newBuild(ctx, user, workspace, form)
		if err != nil {
			s.buildFailure(w, r, "Could not load your repositories.", err)
			return
		}
		if view.First, err = s.firstSteps(ctx, user, workspace, len(composer.Repos) > 0); err != nil {
			s.buildFailure(w, r, "Could not load your builds.", err)
			return
		}
		// The sentence builds on the platform's machines.
		composer.Grid.keep(func(t gridTarget) bool { return t.Platform })
		if len(composer.Repos) > 0 && len(composer.Grid.Systems) > 0 && view.Plan.ID != plans.None.ID {
			view.Composer = composer
		}
	}
	s.allowGitHubRedirect(w)
	s.render(w, r, "builds", pageData{
		Status: form.status(), User: &user, ActiveNav: "builds", CSRF: s.ensureCSRF(w, r), BuildsPage: view, BuildPause: pause,
	})
}

// firstSteps returns nil for a workspace that has a package, and for members who cannot start a build.
func (s *Server) firstSteps(ctx context.Context, user store.User, workspace store.Membership, connected bool) (*firstSteps, error) {
	if !workspace.Role.AtLeast(store.RoleDeveloper) {
		return nil, nil
	}
	done, err := s.listBuilds(ctx, user, workspace, cloudapi.BuildFilter{Status: []cloudapi.BuildStatus{cloudapi.BuildSucceeded}, Limit: 1})
	if err != nil || len(done.Items) > 0 {
		return nil, err
	}
	latest, err := s.listBuilds(ctx, user, workspace, cloudapi.BuildFilter{Limit: 1})
	if err != nil {
		return nil, err
	}
	steps := &firstSteps{Connected: connected, NeedsPlan: plans.ForWorkspace(workspace.Workspace).ID == plans.None.ID}
	if !connected {
		repos, err := s.store.RepositoriesByUser(ctx, user.ID)
		if err != nil {
			return nil, err
		}
		steps.Waiting = slices.ContainsFunc(repos, func(r store.Repository) bool { return r.Waiting })
	}
	if len(latest.Items) > 0 {
		steps.Latest = &latest.Items[0]
	}
	return steps, nil
}

// composerFields are the parts of a request that the sentence on the builds page has. A refusal of any other part is shown on the page for a new build.
var composerFields = []string{"", fieldRepository, "ref", "target"}

func (s *Server) handleCreateBuild(w http.ResponseWriter, r *http.Request) {
	user, workspace, ok := s.workspaceUser(w, r, store.RoleViewer)
	if !ok {
		return
	}
	ctx, cancel := contextWithTimeout(r, 20*time.Second)
	defer cancel()
	builds, err := s.createFromForm(ctx, user, workspace, r)
	if err != nil {
		if form, ok := s.refusedForm(r, "new-build", "new-build", workspace.Role, err); ok {
			if r.PostFormValue("form") == "composer" && slices.Contains(composerFields, form.Refused.Field) {
				s.renderBuilds(w, r, user, workspace, form)
				return
			}
			s.renderNewBuild(w, r, user, workspace, form)
			return
		}
		s.buildFailure(w, r, "Could not create the build.", err)
		return
	}
	if len(builds) > 1 {
		http.Redirect(w, r, "/builds", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/builds/"+apiID(builds[0].ID), http.StatusSeeOther)
}

// createFromForm starts the builds of a form. A form for more targets of an earlier commit names a build of it.
func (s *Server) createFromForm(ctx context.Context, user store.User, workspace store.Membership, r *http.Request) ([]store.Build, error) {
	in, earlier := buildForm(r), r.PostFormValue("commit_of")
	if earlier == "" {
		return s.createBuilds(ctx, user, workspace, in)
	}
	// The commit and the kind of its ref come from the earlier build, as when it is built again.
	from, repositoryID, same, err := s.repeatedBuild(ctx, user, earlier, cloudapi.RetryBuild{SameCommit: true})
	if err != nil {
		return nil, err
	}
	if from.ID != workspace.ID {
		return nil, refuse(cloudapi.CodeNotFound, "That build does not exist.")
	}
	in.RepositoryID, in.Ref = apiID(repositoryID), cmp.Or(same.Ref, same.CommitSHA)
	builds, err := newBuilds(workspace, in)
	if err != nil {
		return nil, err
	}
	for i := range builds {
		builds[i].Ref, builds[i].RefKind, builds[i].CommitSHA = same.Ref, same.RefKind, same.CommitSHA
	}
	return s.startMemberBuilds(ctx, user, workspace, repositoryID, builds)
}
