package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/mod/semver"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/githubclient"
	"github.com/nsgo-dev/nsgo-labic/internal/logging"
	"github.com/nsgo-dev/nsgo-labic/internal/plans"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

// The functions in this file and in workspace_operations.go do what the pages and the API offer. They check the member's role, refuse with a cloudapi.Error and return the types of the API, so a handler only reads its request and writes the answer.

const (
	defaultListLimit = 30
	maxListLimit     = 100
	maxBuildLogPage  = 500
	// projectFile is what nsgo needs in an app's directory.
	projectFile = "nsgo.yaml"
	// projectFileWait is short, so that a slow answer leaves the request time to create the build.
	projectFileWait = 5 * time.Second
)

func apiID(id int64) string { return strconv.FormatInt(id, 10) }

// idOf reads an id. Nothing has the id 0, which it returns for any other text.
func idOf(value string) int64 {
	id, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return 0
	}
	return id
}

func apiTime(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	utc := t.UTC()
	return &utc
}

func apiBuild(b store.Build) cloudapi.Build {
	return cloudapi.Build{
		ID: apiID(b.ID), Number: b.ID, Workspace: apiID(b.WorkspaceID), Repository: b.Repository, Private: b.Private,
		Ref: b.Ref, CommitSHA: b.CommitSHA, Target: b.Target, Channel: b.Channel, Status: cloudapi.BuildStatus(b.Status),
		CreatedBy: b.CreatedBy, OnPush: b.OnPush, CreatedAt: b.CreatedAt.UTC(), StartedAt: apiTime(b.ClaimedAt), FinishedAt: apiTime(b.FinishedAt),
		MaxMinutes: b.MaxMinutes, BilledCredits: b.BilledCredits, Signing: b.Signing, Publication: b.Publication, Review: b.Review, ReviewCheckedAt: b.ReviewCheckedAt,
	}
}

func apiPackage(a store.BuildArtifact) cloudapi.Package {
	p := cloudapi.Package{ID: apiID(a.ID), Name: a.Name, Size: a.Size, SHA256: a.SHA256, ExpiresAt: a.ExpiresAt.UTC()}
	if a.SignerSHA256 != "" {
		p.Signer = &cloudapi.Signer{Name: a.SignerName, SHA256: a.SignerSHA256}
	}
	return p
}

func apiRepository(r store.WorkspaceRepository) cloudapi.Repository {
	return cloudapi.Repository{ID: apiID(r.GitHubID), FullName: r.FullName, Private: r.Private, DefaultBranch: r.DefaultBranch}
}

// cursorOf reads the cursor of a list: the id of the last row of the page before.
func cursorOf(value string) (int64, error) {
	if value == "" {
		return 0, nil
	}
	id := idOf(value)
	if id <= 0 {
		return 0, refuseField(cloudapi.CodeInvalidField, "before", "That page of the list does not exist.")
	}
	return id, nil
}

// storeFilter checks the filter of a list.
func storeFilter(user store.User, f cloudapi.BuildFilter) (store.BuildFilter, error) {
	if f.Limit == 0 {
		f.Limit = defaultListLimit
	}
	if f.Limit < 0 || f.Limit > maxListLimit {
		return store.BuildFilter{}, refuseField(cloudapi.CodeInvalidField, "limit", fmt.Sprintf("A page has between 1 and %d builds.", maxListLimit))
	}
	before, err := cursorOf(f.Before)
	if err != nil {
		return store.BuildFilter{}, err
	}
	filter := store.BuildFilter{Releases: f.Releases, RepositoryGitHubID: idOf(f.RepositoryID), Target: f.Target, Before: before, Limit: f.Limit}
	if f.RepositoryID != "" && filter.RepositoryGitHubID <= 0 {
		return filter, refuseField(cloudapi.CodeInvalidField, "repository", "That repository does not exist.")
	}
	if f.Mine {
		filter.UserID = user.ID
	}
	for _, status := range f.Status {
		filter.Statuses = append(filter.Statuses, store.BuildStatus(status))
	}
	return filter, nil
}

func (s *Server) listBuilds(ctx context.Context, user store.User, workspace store.Membership, f cloudapi.BuildFilter) (cloudapi.Page[cloudapi.Build], error) {
	page := cloudapi.Page[cloudapi.Build]{Items: []cloudapi.Build{}}
	filter, err := storeFilter(user, f)
	if err != nil {
		return page, err
	}
	// One more row than asked for tells whether another page follows.
	f.Limit = filter.Limit
	filter.Limit++
	builds, err := s.store.BuildsByWorkspace(ctx, workspace.ID, filter)
	if err != nil {
		return page, err
	}
	if len(builds) > f.Limit {
		builds = builds[:f.Limit]
		page.Next = apiID(builds[f.Limit-1].ID)
	}
	for _, build := range builds {
		page.Items = append(page.Items, apiBuild(build))
	}
	return page, nil
}

// memberBuild loads a build of any workspace of the user, who needs at least the role there.
func (s *Server) memberBuild(ctx context.Context, user store.User, id string, min store.Role) (store.Build, store.Role, error) {
	build, role, err := s.store.BuildForMember(ctx, user.ID, idOf(id))
	if errors.Is(err, store.ErrNotFound) {
		return build, role, refuse(cloudapi.CodeNotFound, "That build does not exist.")
	}
	if err != nil {
		return build, role, err
	}
	logging.NoteBuild(ctx, build.ID)
	return build, role, requireRole(role, min)
}

func (s *Server) buildDetail(ctx context.Context, build store.Build, role store.Role) (cloudapi.BuildDetail, error) {
	mayBuild := role.AtLeast(store.RoleDeveloper)
	detail := cloudapi.BuildDetail{
		Build: apiBuild(build), Reason: build.Reason, CancelledBy: cancelledBy(build), FailureExcerpt: []cloudapi.LogLine{}, Packages: []cloudapi.Package{},
		SignedWith: append([]string{}, build.SignedWith...),
		ApprovedBy: build.ApprovedBy, Rejection: rejectionOf(build),
		Rights: cloudapi.BuildRights{
			Cancel: mayBuild && !build.Status.Terminal(), Retry: mayBuild && build.Status.Terminal(),
			Approve: role.AtLeast(store.RoleAdmin) && build.Status == store.BuildAwaitingApproval,
		},
	}
	if build.Status == store.BuildAwaitingApproval {
		plan, err := s.workspacePlan(ctx, build.WorkspaceID)
		if err != nil {
			return detail, err
		}
		signs, err := s.planSigning(ctx, build, plan)
		if err != nil {
			return detail, err
		}
		detail.Reason, detail.Signing, detail.SignedWith = awaitsApproval, signs.state, append([]string{}, signs.uses()...)
	}
	artifacts, err := s.store.BuildArtifacts(ctx, build.ID)
	if err != nil {
		return detail, err
	}
	detail.Packages = apiAll(artifacts, apiPackage)
	return detail, nil
}

// buildLog returns up to limit lines after a line. The build was loaded before them, so an ended build without more lines has none to come.
func (s *Server) buildLog(ctx context.Context, build store.Build, after string, limit int) (cloudapi.LogPage, error) {
	page := cloudapi.LogPage{Lines: []cloudapi.LogLine{}, Status: cloudapi.BuildStatus(build.Status), Next: after}
	lines, err := s.store.BuildLogsAfter(ctx, build.ID, idOf(after), limit)
	if err != nil {
		return page, err
	}
	for _, line := range lines {
		page.Lines = append(page.Lines, cloudapi.LogLine{ID: apiID(line.ID), Text: line.Text})
		page.Next = apiID(line.ID)
	}
	page.Done = build.Status.Terminal() && len(lines) == 0
	return page, nil
}

// buildPackage returns a package that can still be downloaded.
func (s *Server) buildPackage(ctx context.Context, build store.Build, id string) (store.BuildArtifact, error) {
	artifacts, err := s.store.BuildArtifacts(ctx, build.ID)
	if err != nil {
		return store.BuildArtifact{}, err
	}
	at := slices.IndexFunc(artifacts, func(a store.BuildArtifact) bool { return a.ID == idOf(id) && a.ExpiresAt.After(s.now()) })
	if at < 0 {
		return store.BuildArtifact{}, refuse(cloudapi.CodeNotFound, "That package does not exist or has expired.")
	}
	return artifacts[at], nil
}

// cancelledReason starts the reason of a build that a person cancelled. Their login and a full stop follow.
const cancelledReason = "Cancelled by "

// cancelledBy is who cancelled the build, or empty when no person did.
func cancelledBy(build store.Build) string {
	login, ok := strings.CutPrefix(build.Reason, cancelledReason)
	if !ok || build.Status != store.BuildCancelled {
		return ""
	}
	return strings.TrimSuffix(login, ".")
}

func (s *Server) cancelBuild(ctx context.Context, user store.User, id string) (cloudapi.BuildDetail, error) {
	build, role, err := s.memberBuild(ctx, user, id, store.RoleDeveloper)
	if err != nil {
		return cloudapi.BuildDetail{}, err
	}
	ctx = context.WithoutCancel(ctx)
	cancelled := s.endBuild(ctx, build.ID, store.BuildCancelled, cancelledReason+user.Login+".")
	if build, err = s.store.BuildByID(ctx, build.WorkspaceID, build.ID); err != nil {
		return cloudapi.BuildDetail{}, err
	}
	switch {
	case cancelled:
		return s.buildDetail(ctx, build, role)
	case build.Status.Terminal():
		return cloudapi.BuildDetail{}, refuse(cloudapi.CodeAlreadyEnded, "That build has already ended.")
	}
	return cloudapi.BuildDetail{}, fmt.Errorf("server: build %d was not cancelled", build.ID)
}

// buildRepositories lists the workspace's repositories and those the user
// turned on but has not used here yet. Paused repositories are left out. One
// that waits for a choice stays when the workspace already uses it.
func (s *Server) buildRepositories(ctx context.Context, userID, workspaceID int64) ([]store.WorkspaceRepository, error) {
	repos, err := s.store.WorkspaceRepositories(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	mirror, err := s.store.RepositoriesByUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	installations, err := s.store.InstallationsByUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	githubIDs := map[int64]int64{}
	for _, installation := range installations {
		githubIDs[installation.ID] = installation.GitHubID
	}
	for _, repo := range mirror {
		at := slices.IndexFunc(repos, func(r store.WorkspaceRepository) bool { return r.GitHubID == repo.GitHubID })
		switch {
		case at >= 0 && repo.Paused():
			repos = slices.Delete(repos, at, at+1)
		case at >= 0:
			// Installing the App again gives a new id.
			repos[at].InstallationGitHubID = githubIDs[repo.InstallationID]
			if repo.DefaultBranch != "" {
				repos[at].DefaultBranch = repo.DefaultBranch
			}
		case at < 0 && repo.Active:
			repos = append(repos, store.WorkspaceRepository{
				WorkspaceID: workspaceID, GitHubID: repo.GitHubID, InstallationGitHubID: githubIDs[repo.InstallationID],
				FullName: repo.FullName, Private: repo.Private, DefaultBranch: repo.DefaultBranch,
			})
		}
	}
	slices.SortFunc(repos, func(a, b store.WorkspaceRepository) int { return strings.Compare(a.FullName, b.FullName) })
	return repos, nil
}

// buildRepository returns a repository the user can still read, and adds it to
// the workspace. It asks GitHub with the user's own authorization, because the
// stored list may be stale and the App could read a repository the user has
// lost.
func (s *Server) buildRepository(ctx context.Context, userID, workspaceID, githubID int64) (store.WorkspaceRepository, githubclient.Access, error) {
	repo, access, err := s.readableRepository(ctx, userID, workspaceID, githubID, fieldRepository)
	if err != nil {
		return repo, 0, err
	}
	return repo, access, s.store.SaveWorkspaceRepository(ctx, repo)
}

// readableRepository is buildRepository without the change to the workspace. field names the repository in the request.
func (s *Server) readableRepository(ctx context.Context, userID, workspaceID, githubID int64, field string) (store.WorkspaceRepository, githubclient.Access, error) {
	const message = "GitHub did not confirm your access. Try again."
	missing := refuseField(cloudapi.CodeNotFound, field, "Repository not found, paused, or you no longer have access to it.")
	repos, err := s.buildRepositories(ctx, userID, workspaceID)
	if err != nil {
		return store.WorkspaceRepository{}, 0, err
	}
	at := slices.IndexFunc(repos, func(r store.WorkspaceRepository) bool { return r.GitHubID == githubID })
	if at < 0 {
		return store.WorkspaceRepository{}, 0, missing
	}
	repo := repos[at]
	token, err := s.userGitHubToken(ctx, userID)
	if errors.Is(err, errGitHubAccess) || errors.Is(err, errReauthorize) {
		return repo, 0, unconfirmed(message, err)
	}
	if err != nil {
		return repo, 0, err
	}
	visible, err := s.github.InstallationRepositories(ctx, token, repo.InstallationGitHubID)
	if err != nil {
		return repo, 0, unconfirmed(message, err)
	}
	for _, candidate := range visible {
		if candidate.ID == githubID {
			repo.FullName, repo.Private, repo.DefaultBranch = candidate.FullName, candidate.Private, candidate.DefaultBranch
			return repo, candidate.Access(), nil
		}
	}
	return repo, 0, missing
}

// buildTargets lists what the workspace can build, and whose machines can do it.
func (s *Server) buildTargets(ctx context.Context, workspace store.Membership) ([]cloudapi.Target, error) {
	platform, own, err := s.offeredTargets(ctx, workspace.ID, plans.ForWorkspace(workspace.Workspace))
	if err != nil {
		return nil, err
	}
	targets := []cloudapi.Target{}
	for _, target := range allBuildTargets {
		pools := []cloudapi.Pool{}
		if platform[s.platformOS(target, workspace.ID)] {
			pools = append(pools, cloudapi.PoolPlatform)
		}
		if own[target.OS] {
			pools = append(pools, cloudapi.PoolSelf)
		}
		if len(pools) > 0 {
			targets = append(targets, cloudapi.Target{ID: target.ID, Name: target.Label, Store: target.Store, Pools: pools})
		}
	}
	return targets, nil
}

// buildRequest checks the form of what to build. It leaves out the ref, which a
// trigger replaces with a pattern.
func buildRequest(in cloudapi.StartBuild) (store.Build, error) {
	target, ok := lookupTarget(in.Target)
	if !ok {
		return store.Build{}, refuseField(cloudapi.CodeTargetUnavailable, "target", "That target is not available.")
	}
	build := store.Build{Target: target.ID, Channel: in.Channel, Pool: store.PoolPlatform, AppDir: in.AppDir, SigningPolicy: in.Signing}
	if build.Channel != "" && (build.Channel != channelStore || !target.Store) {
		return store.Build{}, refuseField(cloudapi.CodeInvalidField, "channel", "That target has no app store package.")
	}
	switch in.Pool {
	case "", cloudapi.PoolPlatform:
	case cloudapi.PoolSelf:
		build.Pool = store.PoolSelf
	default:
		return store.Build{}, refuseField(cloudapi.CodeInvalidField, "pool", "Choose NSGo Cloud or your build hosts.")
	}
	if !slices.Contains([]cloudapi.SigningPolicy{"", cloudapi.SigningRequired, cloudapi.SigningOptional}, build.SigningPolicy) {
		return store.Build{}, refuseField(cloudapi.CodeInvalidField, "signing", "Choose whether the packages must be signed.")
	}
	if build.AppDir == "" {
		build.AppDir = "."
	}
	if build.AppDir != "." && !validRepoPath(build.AppDir) {
		return store.Build{}, refuseField(cloudapi.CodeInvalidField, "app_dir", "Enter the app directory as a path inside the repository, such as apps/notes.")
	}
	return build, nil
}

func validRef(ref string) bool {
	return buildRefPattern.MatchString(ref) && !strings.Contains(ref, "..")
}

// createBuilds starts a build for every target of the request, or none.
func (s *Server) createBuilds(ctx context.Context, user store.User, workspace store.Membership, in cloudapi.StartBuilds) ([]store.Build, error) {
	builds, err := newBuilds(workspace, in)
	if err != nil {
		return nil, err
	}
	return s.startMemberBuilds(ctx, user, workspace, idOf(in.RepositoryID), builds)
}

// newBuilds is newBuild for several targets.
func newBuilds(workspace store.Membership, in cloudapi.StartBuilds) ([]store.Build, error) {
	if err := requireRole(workspace.Role, store.RoleDeveloper); err != nil {
		return nil, err
	}
	if len(in.Targets) == 0 {
		return nil, refuseField(cloudapi.CodeInvalidField, "target", "Choose at least one target.")
	}
	builds := []store.Build{}
	for i, target := range in.Targets {
		if slices.Contains(in.Targets[:i], target) {
			return nil, refuseField(cloudapi.CodeInvalidField, "target", "Choose each target once.")
		}
		build, err := newBuild(workspace, cloudapi.StartBuild{
			RepositoryID: in.RepositoryID, Ref: in.Ref, Target: target, Channel: in.Channel, AppDir: in.AppDir, Pool: in.Pool, Signing: in.Signing,
		})
		var refused *cloudapi.Error
		if errors.As(err, &refused) {
			return nil, forTarget(refused, target, len(in.Targets))
		}
		if err != nil {
			return nil, err
		}
		builds = append(builds, build)
	}
	return builds, nil
}

// forTarget says which one of several targets a refusal is about: in its text for pages, and in its details for the API.
func forTarget(refused *cloudapi.Error, id string, targets int) *cloudapi.Error {
	if targets == 1 || !slices.Contains([]string{"target", "channel", "signing"}, refused.Field) {
		return refused
	}
	named := *refused
	if target, ok := lookupTarget(id); ok {
		named.Details = json.RawMessage(fmt.Sprintf(`{"target":%q}`, target.ID))
		id = target.Label
	}
	named.Message = id + ": " + refused.Message
	return &named
}

// newBuild checks who asks for a build and what for. startMemberBuild checks the rest.
func newBuild(workspace store.Membership, in cloudapi.StartBuild) (store.Build, error) {
	if err := requireRole(workspace.Role, store.RoleDeveloper); err != nil {
		return store.Build{}, err
	}
	if idOf(in.RepositoryID) <= 0 {
		return store.Build{}, refuseField(cloudapi.CodeInvalidField, fieldRepository, "Choose a repository.")
	}
	build, err := buildRequest(in)
	if err != nil {
		return store.Build{}, err
	}
	if !validRef(in.Ref) {
		return store.Build{}, refuseField(cloudapi.CodeInvalidField, "ref", "Enter a branch, tag or commit.")
	}
	build.Ref = in.Ref
	build.ExpectedCommit = in.ExpectedCommit
	return build, nil
}

// retryBuild builds again what an earlier build built.
func (s *Server) retryBuild(ctx context.Context, user store.User, id string, in cloudapi.RetryBuild) (cloudapi.BuildDetail, error) {
	workspace, repositoryID, build, err := s.repeatedBuild(ctx, user, id, in)
	if err != nil {
		return cloudapi.BuildDetail{}, err
	}
	return s.startMemberBuild(ctx, user, workspace, repositoryID, build)
}

// repeatedBuild returns what an earlier build built: the same commit, or what its ref points at now. startMemberBuild checks everything else again, because access and plan can have changed.
func (s *Server) repeatedBuild(ctx context.Context, user store.User, id string, in cloudapi.RetryBuild) (workspace store.Membership, repositoryID int64, build store.Build, err error) {
	earlier, _, err := s.memberBuild(ctx, user, id, store.RoleDeveloper)
	if err != nil {
		return workspace, 0, build, err
	}
	if workspace, err = s.store.WorkspaceMember(ctx, earlier.WorkspaceID, user.ID); err != nil {
		return workspace, 0, build, err
	}
	// The stored kind says what the ref was on GitHub, and decides about signing. Without it, a build of a branch would count as one of a commit id.
	build = store.Build{Ref: earlier.Ref, RefKind: earlier.RefKind, Target: earlier.Target, Channel: earlier.Channel, Pool: earlier.Pool, AppDir: earlier.AppDir, SigningPolicy: earlier.SigningPolicy}
	if in.SameCommit {
		build.CommitSHA = earlier.CommitSHA
	}
	return workspace, earlier.RepositoryGitHubID, build, nil
}

// startMemberBuild starts a build for a member who can read the repository now.
func (s *Server) startMemberBuild(ctx context.Context, user store.User, workspace store.Membership, repositoryID int64, build store.Build) (cloudapi.BuildDetail, error) {
	created, err := s.startMemberBuilds(ctx, user, workspace, repositoryID, []store.Build{build})
	if err != nil {
		return cloudapi.BuildDetail{}, err
	}
	return s.buildDetail(ctx, created[0], workspace.Role)
}

// startMemberBuilds does the same for builds of several targets.
func (s *Server) startMemberBuilds(ctx context.Context, user store.User, workspace store.Membership, repositoryID int64, builds []store.Build) ([]store.Build, error) {
	repo, access, err := s.buildRepository(ctx, user.ID, workspace.ID, repositoryID)
	if err != nil {
		return nil, err
	}
	for i := range builds {
		builds[i].UserID, builds[i].CreatedBy, builds[i].CommitStatus = user.ID, user.Login, s.commitStatus(repo, access, builds[i])
	}
	return s.startBuilds(ctx, workspace.Workspace, repo, builds, user.Login)
}

// oldEnoughForFree makes it costly to collect free credits with new accounts.
func (s *Server) oldEnoughForFree(user store.User) bool {
	days := s.cfg.Builds.FreeAccountDays
	return days <= 0 || user.GitHubCreatedAt != nil && !user.GitHubCreatedAt.After(s.now().AddDate(0, 0, -days))
}

// startBuilds applies the plan, creates the builds and starts them when slots are free. The builds differ only in their target and are of one commit. When one of them is refused, none is created, so nobody gets half a release and pays for it. The caller has checked the request's form and the user's access. actor is who the audit log names. A RefKind comes from GitHub or from an earlier build, never from a request, because it decides about signing.
func (s *Server) startBuilds(ctx context.Context, workspace store.Workspace, repo store.WorkspaceRepository, builds []store.Build, actor string) ([]store.Build, error) {
	build, targets := builds[0], []string{}
	for _, b := range builds {
		targets = append(targets, b.Target)
	}
	refused := func(err *cloudapi.Error) ([]store.Build, error) {
		// The refusal of a push is recorded for its trigger.
		if !build.OnPush {
			s.auditWorkspace(ctx, workspace.ID, actor, "build_refused", repo.FullName+" "+strings.Join(targets, " ")+": "+err.Message)
		}
		return nil, err
	}
	if workspace.Suspended != "" {
		return refused(refuse(cloudapi.CodeWorkspaceSuspended, "Builds of this workspace are stopped: "+workspace.Suspended))
	}
	plan := plans.ForWorkspace(workspace)
	if plan.ID == plans.None.ID {
		return refused(refuse(cloudapi.CodePlanRequired, "Team workspaces need a paid plan to build."))
	}
	limits := plan.Limits()
	if !plan.Paid() {
		user, err := s.store.UserByID(ctx, build.UserID)
		if err != nil {
			return nil, err
		}
		limits.Free = &store.FreeAllowance{UserID: user.ID, Key: FreeBuildKey(s.cfg.SecretKey, user.GitHubID)}
		if !s.oldEnoughForFree(user) {
			return refused(refuse(cloudapi.CodeAccountTooNew, fmt.Sprintf(
				"Free builds need a GitHub account that is at least %d days old. If yours is, sign out and in again. Paid plans have no such limit.", s.cfg.Builds.FreeAccountDays)))
		}
	}
	platform, own, err := s.offeredTargets(ctx, workspace.ID, plan)
	if err != nil {
		return nil, err
	}
	for i := range builds {
		target, ok := lookupTarget(builds[i].Target)
		hostOS := target.OS
		if build.Pool == store.PoolPlatform {
			hostOS = s.platformOS(target, workspace.ID)
		}
		var refusal *cloudapi.Error
		switch {
		case hostOS == store.OSMacOS && build.Pool == store.PoolPlatform && !s.sellsApple():
			refusal = s.appleClosed()
		case hostOS == store.OSMacOS && build.Pool == store.PoolPlatform && !plan.Apple:
			refusal = refuseField(cloudapi.CodeApplePlanRequired, "target", "Apple targets need a paid plan.")
		case !ok || (build.Pool == store.PoolPlatform && !platform[hostOS]) || (build.Pool == store.PoolSelf && !own[hostOS]):
			refusal = refuseField(cloudapi.CodeTargetUnavailable, "target", "No build machines for that target are available.")
		}
		if refusal != nil {
			return refused(forTarget(refusal, builds[i].Target, len(builds)))
		}
		builds[i].HostOS = hostOS
		builds[i].CreditsPerMinute = 0 // A workspace's own hosts cost no credits.
		if build.Pool == store.PoolPlatform {
			if builds[i].CreditsPerMinute, ok = s.cfg.RateForOS(hostOS); !ok || builds[i].CreditsPerMinute <= 0 {
				builds[i].CreditsPerMinute = 1
			}
		}
	}
	if repo.Private && !plan.Private {
		return refused(refuseField(cloudapi.CodePrivatePlanRequired, fieldRepository, "Private repositories need a paid plan. The "+plan.Name+" plan builds public repositories."))
	}
	resumes, paused, err := s.freeBuildsPaused(ctx, plan)
	if err != nil {
		return nil, err
	}
	if paused {
		return refused(refuse(cloudapi.CodeFreeBuildsPaused, fmt.Sprintf(
			"Free builds are paused until %s (UTC), because the spending limit for them is reached. Paid plans build as usual.", resumes.Format(time.DateOnly))))
	}
	// A build that cannot store its package would only cost credits.
	packages, err := s.store.PackageUsage(ctx, workspace.ID, buildPeriodStart(s.now()))
	if err != nil {
		return nil, err
	}
	var full *store.QuotaError
	if errors.As(plan.Packages().Full(packages), &full) {
		return refused(refuse(full.Code, full.Reason))
	}
	if build.CommitSHA == "" {
		build, err = s.resolveBuildRef(ctx, repo, build)
		if errors.Is(err, githubclient.ErrRefNotFound) {
			return refused(refuseField(cloudapi.CodeRefNotFound, "ref", "That branch, tag or commit does not exist."))
		}
		if errors.Is(err, githubclient.ErrAmbiguousRef) {
			return refused(refuseField(cloudapi.CodeRefAmbiguous, "ref", fmt.Sprintf("%s is the name of a branch and of a tag. Enter refs/heads/%[1]s or refs/tags/%[1]s.", build.Ref)))
		}
		if err != nil {
			slog.WarnContext(ctx, "resolve build ref failed", "error", err)
			return refused(refuse(cloudapi.CodeGitHubUnconfirmed, "Could not read the repository on GitHub. Try again."))
		}
	}
	if build.ExpectedCommit != "" && build.ExpectedCommit != build.CommitSHA {
		return refused(refuseField(cloudapi.CodeInvalidField, "expected_commit", "The tag changed after authorization."))
	}
	for i := range builds {
		b := &builds[i]
		b.ExpectedCommit = ""
		b.Ref, b.RefKind, b.CommitSHA = build.Ref, build.RefKind, build.CommitSHA
		b.WorkspaceID, b.RetentionDays = workspace.ID, plan.RetentionDays
		b.RepositoryGitHubID, b.Repository, b.InstallationGitHubID, b.Private = repo.GitHubID, repo.FullName, repo.InstallationGitHubID, repo.Private
		signs, err := s.planSigning(ctx, *b, plan)
		if err != nil {
			return nil, err
		}
		if refusal := signs.refusal(*b); refusal != nil {
			return refused(forTarget(refusal, b.Target, len(builds)))
		}
		waits, err := s.needsApproval(ctx, *b, signs)
		if err != nil {
			return nil, err
		}
		if waits {
			b.Status = store.BuildAwaitingApproval
		}
	}
	// Without the file the build fails after a machine started and cost credits. No answer from GitHub is no reason to refuse.
	file := path.Join(build.AppDir, projectFile)
	lookup, stop := context.WithTimeout(ctx, projectFileWait)
	defer stop()
	switch found, err := s.github.HasFile(lookup, repo.InstallationGitHubID, repo.GitHubID, repo.FullName, build.CommitSHA, file); {
	case err != nil:
		slog.WarnContext(ctx, "look up project file failed", "error", err)
	case !found:
		return refused(refuseField(cloudapi.CodeInvalidField, "app_dir", fmt.Sprintf(
			"%s has no %s at %s. Enter the app directory that holds this file.", repo.FullName, file, build.Ref)))
	}
	if build.NSGoVersion, err = s.appNSGoVersion(lookup, repo, build); err != nil {
		slog.WarnContext(ctx, "look up the NSGo version failed", "error", err)
	}
	if build.NSGoVersion != "" && semver.Compare(build.NSGoVersion, oldestNSGo) < 0 {
		return refused(refuseField(cloudapi.CodeNSGoOutdated, "app_dir", fmt.Sprintf(
			"The app requires NSGo %s, and NSGo Cloud builds with %s or later. Run \"go get %s@latest\" and commit go.mod and go.sum.", build.NSGoVersion, oldestNSGo, nsgoModule)))
	}
	for i := range builds {
		builds[i].NSGoVersion = build.NSGoVersion
	}
	now := s.now()
	created, err := s.store.CreateBuilds(ctx, builds, limits, buildPeriodStart(now), now)
	var quota *store.QuotaError
	if errors.As(err, &quota) {
		reason := quota.Reason
		if len(builds) > 1 {
			reason = fmt.Sprintf("Not all %d builds fit, so none was started. %s", len(builds), reason)
		}
		return refused(refuse(quota.Code, reason))
	}
	if errors.Is(err, store.ErrNotFound) {
		return nil, refuse(cloudapi.CodeNotFound, "That workspace does not exist.")
	}
	if err != nil {
		return nil, err
	}
	for _, b := range created {
		s.auditWorkspace(ctx, workspace.ID, actor, "build_created", buildSubject(b.ID))
	}
	s.scheduleBuilds()
	s.inBackground(ctx, s.sendStatuses)
	return created, nil
}

// resolveBuildRef fills in the commit and the kind of the build's ref. The full name of a branch or tag, such as refs/heads/main, names its kind. A build with a kind already has the short name.
func (s *Server) resolveBuildRef(ctx context.Context, repo store.WorkspaceRepository, build store.Build) (store.Build, error) {
	if build.RefKind == "" {
		if kind, name := refName(build.Ref); kind != "" {
			if !validRef(name) {
				return build, githubclient.ErrRefNotFound
			}
			build.RefKind, build.Ref = kind, name
		}
	}
	ref, err := s.github.ResolveRef(ctx, repo.InstallationGitHubID, repo.GitHubID, repo.FullName, build.RefKind, build.Ref)
	if err != nil {
		return build, err
	}
	build.CommitSHA, build.RefKind = ref.CommitSHA, ref.Kind
	return build, nil
}
