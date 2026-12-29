package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/githubclient"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

const (
	maxTriggers = 50
	// githubActor marks audit events that a push caused.
	githubActor = "github"
)

type pushEvent struct {
	Ref        string `json:"ref"`
	Deleted    bool   `json:"deleted"`
	HeadCommit *struct {
		ID string `json:"id"`
	} `json:"head_commit"`
	Repository struct {
		ID       int64  `json:"id"`
		FullName string `json:"full_name"`
		Private  bool   `json:"private"`
		// DefaultBranch is the name without refs/heads/.
		DefaultBranch string `json:"default_branch"`
	} `json:"repository"`
	Installation struct {
		ID int64 `json:"id"`
	} `json:"installation"`
}

// refName splits a full ref into its kind and its name.
func refName(full string) (kind, name string) {
	if name, ok := strings.CutPrefix(full, "refs/heads/"); ok {
		return store.RefBranch, name
	}
	if name, ok := strings.CutPrefix(full, "refs/tags/"); ok {
		return store.RefTag, name
	}
	return "", ""
}

// handlePush starts the builds of all triggers that match a push.
func (s *Server) handlePush(ctx context.Context, body []byte) {
	var push pushEvent
	if err := json.Unmarshal(body, &push); err != nil {
		slog.Warn("ignored malformed push webhook", "error", err)
		return
	}
	kind, name := refName(push.Ref)
	// The head commit is used because the id after a push of an annotated tag
	// names the tag and not a commit.
	if push.Deleted || push.HeadCommit == nil || kind == "" || !validRef(name) {
		return
	}
	triggers, err := s.store.RepositoryTriggers(ctx, push.Repository.ID)
	if err != nil {
		slog.Error("load build triggers failed", "error", err)
		return
	}
	triggers = slices.DeleteFunc(triggers, func(t store.BuildTrigger) bool {
		matches, err := path.Match(t.Pattern, name)
		return t.RefKind != kind || !matches || err != nil
	})
	if len(triggers) == 0 {
		return
	}
	// GitHub waits ten seconds for an answer, so the builds start after it.
	background := context.WithoutCancel(ctx)
	s.background(func() {
		ctx, cancel := context.WithTimeout(background, 5*time.Minute)
		defer cancel()
		for _, trigger := range triggers {
			if err := s.runTrigger(ctx, trigger, push, name); err != nil {
				slog.Error("build on push failed", "trigger", trigger.ID, "error", err)
			}
		}
	})
}

func (s *Server) runTrigger(ctx context.Context, trigger store.BuildTrigger, push pushEvent, ref string) error {
	refuse := func(reason string) error {
		s.auditWorkspace(ctx, trigger.WorkspaceID, githubActor, "build_refused", fmt.Sprintf("%s %s: %s", push.Repository.FullName, trigger.Target, reason))
		return nil
	}
	member, err := s.store.WorkspaceMember(ctx, trigger.WorkspaceID, trigger.UserID)
	if errors.Is(err, store.ErrNotFound) || err == nil && !member.Role.AtLeast(store.RoleDeveloper) {
		return refuse("The member who made this trigger may no longer build here.")
	}
	if err != nil {
		return err
	}
	mirror, err := s.store.RepositoriesByUser(ctx, trigger.UserID)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(mirror, func(r store.Repository) bool { return r.GitHubID == push.Repository.ID && !r.Active }) {
		return refuse("The repository is paused.")
	}
	user, err := s.store.UserByID(ctx, trigger.UserID)
	if err != nil {
		return err
	}
	repo := store.WorkspaceRepository{
		WorkspaceID: trigger.WorkspaceID, GitHubID: push.Repository.ID, InstallationGitHubID: push.Installation.ID,
		FullName: push.Repository.FullName, Private: push.Repository.Private, DefaultBranch: push.Repository.DefaultBranch,
	}
	allowed, err := s.github.CanRead(ctx, repo.InstallationGitHubID, repo.GitHubID, repo.FullName, githubclient.User{ID: user.GitHubID, Login: user.Login})
	if err != nil {
		slog.Warn("check trigger access failed", "trigger", trigger.ID, "error", err)
		return refuse("GitHub did not confirm access to the repository.")
	}
	if !allowed {
		return refuse("The member who made this trigger cannot read the repository any more.")
	}
	if err := s.store.SaveWorkspaceRepository(ctx, repo); err != nil {
		return err
	}
	_, err = s.startBuild(ctx, member.Workspace, repo, store.Build{
		UserID: user.ID, CreatedBy: user.Login, OnPush: true, Ref: ref, RefKind: trigger.RefKind, CommitSHA: push.HeadCommit.ID,
		AppDir: trigger.AppDir, Target: trigger.Target, Channel: trigger.Channel, Pool: trigger.Pool,
	}, githubActor)
	var refused *buildRefusal
	if errors.As(err, &refused) {
		return nil // The audit log has the reason.
	}
	return err
}

func (s *Server) handleCreateTrigger(w http.ResponseWriter, r *http.Request) {
	user, workspace, ok := s.workspaceUser(w, r, store.RoleDeveloper)
	if !ok {
		return
	}
	request, ok := s.buildRequest(w, r)
	if !ok {
		return
	}
	kind, pattern := r.PostFormValue("ref_kind"), strings.TrimSpace(r.PostFormValue("pattern"))
	if _, err := path.Match(pattern, ""); err != nil || !signingRefPattern.MatchString(pattern) || (kind != store.RefBranch && kind != store.RefTag) {
		s.fail(w, r, http.StatusBadRequest, "Choose branch or tag and enter a name, such as main or v*.")
		return
	}
	existing, err := s.store.BuildTriggers(r.Context(), workspace.ID)
	if err != nil {
		s.buildFailure(w, r, "Could not load the triggers.", err)
		return
	}
	if len(existing) >= maxTriggers {
		s.fail(w, r, http.StatusConflict, "This workspace has the most triggers allowed.")
		return
	}
	id, _ := strconv.ParseInt(r.PostFormValue("repository"), 10, 64)
	repo, err := s.buildRepository(r.Context(), user.ID, workspace.ID, id)
	if err != nil {
		s.failRepository(w, r, err)
		return
	}
	_, err = s.store.CreateBuildTrigger(r.Context(), store.BuildTrigger{
		WorkspaceID: workspace.ID, RepositoryGitHubID: repo.GitHubID, UserID: user.ID, CreatedBy: user.Login,
		RefKind: kind, Pattern: pattern, AppDir: request.AppDir, Target: request.Target, Channel: request.Channel, Pool: request.Pool, CreatedAt: s.now(),
	})
	if errors.Is(err, store.ErrConflict) {
		s.fail(w, r, http.StatusConflict, "That trigger exists already.")
		return
	}
	if err != nil {
		s.buildFailure(w, r, "Could not save the trigger.", err)
		return
	}
	s.auditWorkspace(r.Context(), workspace.ID, user.Login, "build_trigger_added", fmt.Sprintf("%s %s %s %s", repo.FullName, kind, pattern, request.Target))
	http.Redirect(w, r, "/builds#triggers", http.StatusSeeOther)
}

func (s *Server) handleDeleteTrigger(w http.ResponseWriter, r *http.Request) {
	user, workspace, ok := s.workspaceUser(w, r, store.RoleDeveloper)
	if !ok {
		return
	}
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	trigger, err := s.store.DeleteBuildTrigger(r.Context(), workspace.ID, id)
	if errors.Is(err, store.ErrNotFound) {
		s.fail(w, r, http.StatusNotFound, "That trigger does not exist.")
		return
	}
	if err != nil {
		s.buildFailure(w, r, "Could not delete the trigger.", err)
		return
	}
	s.auditWorkspace(r.Context(), workspace.ID, user.Login, "build_trigger_deleted", fmt.Sprintf("%s %s %s", trigger.RefKind, trigger.Pattern, trigger.Target))
	http.Redirect(w, r, "/builds#triggers", http.StatusSeeOther)
}

// reportStatus shows the state of a build next to its commit on GitHub. The
// text is fixed, because everyone who sees the repository can read it.
func (s *Server) reportStatus(ctx context.Context, build store.Build) {
	if !s.cfg.Builds.CommitStatus {
		return
	}
	state, description := "pending", "The build is queued or running."
	switch build.Status {
	case store.BuildSucceeded:
		state, description = "success", "The packages are ready."
	case store.BuildFailed:
		state, description = "failure", "The build failed."
	case store.BuildCancelled:
		state, description = "error", "The build was cancelled."
	case store.BuildError:
		state, description = "error", "The build could not run and was not charged."
	}
	name := "nsgo-cloud/" + build.Target
	if build.Channel != "" {
		name += "-" + build.Channel
	}
	if build.AppDir != "." {
		name += " (" + build.AppDir + ")"
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	err := s.github.SetCommitStatus(ctx, build.InstallationGitHubID, build.RepositoryGitHubID, build.Repository, build.CommitSHA, githubclient.CommitStatus{
		State: state, Description: description, Context: name, TargetURL: s.cfg.BaseURL + "/builds/" + strconv.FormatInt(build.ID, 10),
	})
	if err != nil {
		slog.Warn("set commit status failed", "build", build.ID, "error", err)
	}
}
