package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path"
	"slices"
	"sync"

	"golang.org/x/mod/modfile"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/buildrunner"
	"github.com/nsgo-dev/nsgo-labic/internal/githubclient"
	"github.com/nsgo-dev/nsgo-labic/internal/plans"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

const (
	// maxSources is how many other repositories the builds of one may read.
	maxSources  = 20
	fieldSource = "source_repository_id"

	nsgoModule = "github.com/nsgo-dev/nsgo"
	// oldestNSGo is the first version with "nsgo sign".
	oldestNSGo = "v0.6.0"
)

// appNSGoVersion returns the version of NSGo that the app requires, or an empty string when its go.mod names none, replaces it or cannot be read. The go command looks in the parent directories too.
func (s *Server) appNSGoVersion(ctx context.Context, repo store.WorkspaceRepository, build store.Build) (string, error) {
	files := []string{}
	for dir := path.Clean(build.AppDir); ; dir = path.Dir(dir) {
		files = append(files, path.Join(dir, "go.mod"))
		if dir == "." {
			break
		}
	}
	name, content, err := s.github.FirstFile(ctx, repo.InstallationGitHubID, repo.GitHubID, repo.FullName, build.CommitSHA, files)
	if err != nil || name == "" {
		return "", err
	}
	// The build says what is wrong with a broken file.
	mod, err := modfile.Parse(name, content, nil)
	if err != nil {
		return "", nil
	}
	// The version of a replaced module says nothing about the code that is built. It is often v0.0.0.
	if slices.ContainsFunc(mod.Replace, func(replace *modfile.Replace) bool { return replace.Old.Path == nsgoModule }) {
		return "", nil
	}
	for _, require := range mod.Require {
		if require.Mod.Path == nsgoModule {
			return require.Mod.Version, nil
		}
	}
	return "", nil
}

// allowSource lets the builds of a repository read another private one. The admin must be able to read both on GitHub, and every build checks again whether they still can.
func (s *Server) allowSource(ctx context.Context, user store.User, workspace store.Membership, repositoryID, sourceID string) error {
	if err := requireRole(workspace.Role, store.RoleAdmin); err != nil {
		return err
	}
	if !plans.ForWorkspace(workspace.Workspace).Private {
		return refuse(cloudapi.CodePrivatePlanRequired, "Reading private repositories needs a paid plan.")
	}
	if idOf(repositoryID) == idOf(sourceID) {
		return refuseField(cloudapi.CodeInvalidField, fieldSource, "Choose two different repositories. A build reads its own one without this.")
	}
	source, _, err := s.readableRepository(ctx, user.ID, workspace.ID, idOf(sourceID), fieldSource)
	if err != nil {
		return err
	}
	repo, _, err := s.readableRepository(ctx, user.ID, workspace.ID, idOf(repositoryID), fieldRepository)
	if err != nil {
		return err
	}
	if source.InstallationGitHubID != repo.InstallationGitHubID {
		return refuseField(cloudapi.CodeInvalidField, fieldSource, fmt.Sprintf(
			"%s and %s belong to different accounts on GitHub. A build can only read private repositories of the account that its own one belongs to.", source.FullName, repo.FullName))
	}
	if err := s.store.SaveWorkspaceRepository(ctx, repo); err != nil {
		return err
	}
	err = s.store.AllowSourceRepository(ctx, store.SourceRepository{
		WorkspaceID: workspace.ID, RepositoryGitHubID: repo.GitHubID, GitHubID: source.GitHubID, FullName: source.FullName, UserID: user.ID, CreatedAt: s.now(),
	}, maxSources)
	var quota *store.QuotaError
	if errors.As(err, &quota) {
		return refuse(quota.Code, quota.Reason)
	}
	if err != nil {
		return err
	}
	s.auditWorkspace(ctx, workspace.ID, user.Login, "source_repository_allowed", source.FullName+" for "+repo.FullName)
	return nil
}

func (s *Server) disallowSource(ctx context.Context, user store.User, workspace store.Membership, repositoryID, sourceID string) error {
	if err := requireRole(workspace.Role, store.RoleAdmin); err != nil {
		return err
	}
	source, err := s.store.DeleteSourceRepository(ctx, workspace.ID, idOf(repositoryID), idOf(sourceID))
	if errors.Is(err, store.ErrNotFound) {
		return refuse(cloudapi.CodeNotFound, "Builds of that repository may not read the other one anyway.")
	}
	if err != nil {
		return err
	}
	s.auditWorkspace(ctx, workspace.ID, user.Login, "source_repository_removed", source.FullName+" for "+repositoryID)
	return nil
}

// addSources gives the build the names of the other repositories that it may read now, and returns their ids for the token. The build goes on without one that it may not read any more, and the log says why.
func (s *Server) addSources(ctx context.Context, build store.Build, plan plans.Plan, spec *buildrunner.Spec) ([]int64, error) {
	sources, err := s.store.SourceRepositories(ctx, build.WorkspaceID)
	if err != nil {
		return nil, err
	}
	sources = slices.DeleteFunc(sources, func(source store.SourceRepository) bool { return source.RepositoryGitHubID != build.RepositoryGitHubID })
	refusals, errs := make([]string, len(sources)), make([]error, len(sources))
	var checks sync.WaitGroup
	for i, source := range sources {
		if !plan.Private {
			refusals[i] = "the plan does not include private repositories"
			continue
		}
		checks.Go(func() { refusals[i], errs[i] = s.sourceRefusal(ctx, build, source) })
	}
	checks.Wait()
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	ids := []int64{}
	for i, source := range sources {
		if refusals[i] != "" {
			spec.Notes = append(spec.Notes, fmt.Sprintf("This build cannot read %s: %s. An admin who can read it on GitHub can allow it again on the Workspace page.", source.FullName, refusals[i]))
			continue
		}
		ids, spec.Repositories = append(ids, source.GitHubID), append(spec.Repositories, source.FullName)
	}
	return ids, nil
}

// sourceRefusal says why a build may not read a repository that was allowed before, or returns an empty string.
func (s *Server) sourceRefusal(ctx context.Context, build store.Build, source store.SourceRepository) (string, error) {
	member, err := s.store.WorkspaceMember(ctx, build.WorkspaceID, source.UserID)
	if errors.Is(err, store.ErrNotFound) || err == nil && !member.Role.AtLeast(store.RoleAdmin) {
		return source.Login + ", who allowed it, is no admin of this workspace any more", nil
	}
	if err != nil {
		return "", err
	}
	user, err := s.store.UserByID(ctx, source.UserID)
	if err != nil {
		return "", err
	}
	access, err := s.github.Access(ctx, build.InstallationGitHubID, source.GitHubID, source.FullName, githubclient.User{ID: user.GitHubID, Login: user.Login})
	switch {
	case errors.Is(err, githubclient.ErrGone):
		return "the GitHub App has no access to it there", nil
	case errors.Is(err, githubclient.ErrRefused):
		slog.WarnContext(ctx, "github refused to check the access for a source repository", "build", build.ID, "error", err)
		return "GitHub did not confirm access to it", nil
	case err != nil:
		return "", err
	case access < githubclient.Read:
		return source.Login + ", who allowed it, cannot read it on GitHub any more", nil
	}
	return "", nil
}

// sourcesView is the card about repositories that builds of others may read.
type sourcesView struct {
	Allowed []allowedSource
	// Repositories can be built, and Private ones can be allowed.
	Repositories []cloudapi.Repository
	Private      []cloudapi.Repository
	// Repository and Source are what the form starts with. Without a source there is nothing to allow.
	Repository, Source string
}

type allowedSource struct {
	store.SourceRepository
	Repository string
}

func (s *Server) sourcesOf(ctx context.Context, user store.User, workspace store.Membership) (sourcesView, error) {
	view := sourcesView{}
	sources, err := s.store.SourceRepositories(ctx, workspace.ID)
	if err != nil {
		return view, err
	}
	joined, err := s.store.WorkspaceRepositories(ctx, workspace.ID)
	if err != nil {
		return view, err
	}
	names := map[int64]string{}
	for _, repo := range joined {
		names[repo.GitHubID] = repo.FullName
	}
	for _, source := range sources {
		view.Allowed = append(view.Allowed, allowedSource{source, names[source.RepositoryGitHubID]})
	}
	if !plans.ForWorkspace(workspace.Workspace).Private {
		return view, nil
	}
	repos, err := s.buildRepositories(ctx, user.ID, workspace.ID)
	for _, repo := range repos {
		view.Repositories = append(view.Repositories, apiRepository(repo))
		if repo.Private {
			view.Private = append(view.Private, apiRepository(repo))
		}
		if view.Repository == "" && names[repo.GitHubID] != "" {
			view.Repository = apiID(repo.GitHubID)
		}
	}
	if view.Repository == "" && len(view.Repositories) > 0 {
		view.Repository = view.Repositories[0].ID
	}
	if other := slices.IndexFunc(view.Private, func(repo cloudapi.Repository) bool { return repo.ID != view.Repository }); other >= 0 {
		view.Source = view.Private[other].ID
	}
	return view, err
}

func (s *Server) handleAllowSource(w http.ResponseWriter, r *http.Request) {
	s.changeSource(w, r, "allow", s.allowSource)
}

func (s *Server) handleDisallowSource(w http.ResponseWriter, r *http.Request) {
	s.changeSource(w, r, "disallow", s.disallowSource)
}

func (s *Server) changeSource(w http.ResponseWriter, r *http.Request, form string, change func(ctx context.Context, user store.User, workspace store.Membership, repositoryID, sourceID string) error) {
	user, workspace, ok := s.workspaceUser(w, r, store.RoleViewer)
	if !ok {
		return
	}
	if err := change(r.Context(), user, workspace, r.PostFormValue("repository"), r.PostFormValue("source")); err != nil {
		s.refuseOnWorkspace(w, r, user, workspace, "sources", form, "Could not change what builds may read.", err)
		return
	}
	http.Redirect(w, r, "/workspace#sources", http.StatusSeeOther)
}
