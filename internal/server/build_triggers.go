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
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/githubclient"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

func (s *Server) canPublish(t store.BuildTrigger) bool {
	b := s.cfg.Builds
	return b.Publishing || t.Pattern == path.Join(t.AppDir, "v*") && b.Publishes(t.WorkspaceID, t.RepositoryGitHubID, t.AppDir, t.Target, t.StoreApp)
}

const (
	maxTriggers = 50
	// maxRefusedPushes is how many the page of triggers shows.
	maxRefusedPushes = 20
	// githubActor marks audit events that a push caused.
	githubActor = "github"
	// pushWindow is how long a push may wait for GitHub to answer again.
	pushWindow = 6 * time.Hour
)

type pushEvent struct {
	Ref        string `json:"ref"`
	Deleted    bool   `json:"deleted"`
	HeadCommit *struct {
		ID string `json:"id"`
	} `json:"head_commit"`
	Repository struct {
		ID            int64  `json:"id"`
		FullName      string `json:"full_name"`
		Private       bool   `json:"private"`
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

// parsePush reads a push that can start builds. It is false for one that cannot, such as the end of a branch.
func parsePush(body []byte) (store.PushEvent, bool) {
	var push pushEvent
	if err := json.Unmarshal(body, &push); err != nil {
		slog.Warn("ignored malformed push webhook", "error", err)
		return store.PushEvent{}, false
	}
	kind, name := refName(push.Ref)
	// The head commit is used because the id after a push of an annotated tag
	// names the tag and not a commit.
	if push.Deleted || push.HeadCommit == nil || kind == "" || !validRef(name) {
		return store.PushEvent{}, false
	}
	return store.PushEvent{
		RepositoryGitHubID: push.Repository.ID, InstallationGitHubID: push.Installation.ID, Repository: push.Repository.FullName,
		Private: push.Repository.Private, DefaultBranch: push.Repository.DefaultBranch, RefKind: kind, Ref: name, CommitSHA: push.HeadCommit.ID,
	}, true
}

// matchingTriggers returns the triggers that a push runs.
func (s *Server) matchingTriggers(ctx context.Context, push store.PushEvent) ([]store.BuildTrigger, error) {
	triggers, err := s.store.RepositoryTriggers(ctx, push.RepositoryGitHubID)
	return slices.DeleteFunc(triggers, func(t store.BuildTrigger) bool {
		matches, err := path.Match(t.Pattern, push.Ref)
		return (t.StoreApp != "" && (push.RefKind != store.RefTag || t.ReleaseVersion(push.Ref) == "")) || t.RefKind != push.RefKind || !matches || err != nil || t.CreatedAt.After(push.ReceivedAt)
	}), err
}

// recordPush stores a delivery, and with it the push when a trigger waits for it. GitHub waits ten seconds for an answer, so the builds start after it.
func (s *Server) recordPush(ctx context.Context, delivery string, body []byte) error {
	push, ok := parsePush(body)
	push.DeliveryID, push.ReceivedAt = delivery, s.now()
	if ok {
		triggers, err := s.matchingTriggers(ctx, push)
		if err != nil {
			return err
		}
		ok = len(triggers) > 0
	}
	if !ok {
		_, err := s.store.InsertWebhookDelivery(ctx, delivery, "push", push.ReceivedAt)
		return err
	}
	inserted, err := s.store.InsertPush(ctx, push)
	if err != nil || !inserted {
		return err
	}
	s.inBackground(ctx, s.runPushes)
	return nil
}

// startTriggers runs the triggers of a push that did not run yet. An error leaves the others alone.
func (s *Server) startTriggers(ctx context.Context, push store.PushEvent) error {
	triggers, err := s.matchingTriggers(ctx, push)
	if err != nil {
		return err
	}
	ran, err := s.store.TriggersRun(ctx, push.DeliveryID)
	if err != nil {
		return err
	}
	var failed error
	for _, trigger := range triggers {
		if slices.Contains(ran, trigger.ID) {
			continue
		}
		err := s.runTrigger(ctx, trigger, push)
		if err != nil && s.now().Sub(push.ReceivedAt) > pushWindow {
			slog.ErrorContext(ctx, "gave up a build on push", "trigger", trigger.ID, "error", err)
			refusal := &cloudapi.Error{Code: cloudapi.CodeInternal, Message: "The build could not be started because of a fault of the server."}
			errors.As(err, &refusal)
			err = s.refusePush(ctx, trigger, push, refusal, "")
		}
		if err != nil {
			failed = errors.Join(failed, fmt.Errorf("trigger %d: %w", trigger.ID, err))
		}
	}
	return failed
}

// refusePush records why a trigger starts no build, for the page of triggers and the audit log.
func (s *Server) refusePush(ctx context.Context, trigger store.BuildTrigger, push store.PushEvent, refusal *cloudapi.Error, commitStatus string) error {
	recorded, err := s.store.RefusePush(ctx, push, trigger, store.Refusal{Code: refusal.Code, Reason: refusal.Message, CommitStatus: commitStatus}, s.now())
	if recorded {
		s.auditWorkspace(ctx, trigger.WorkspaceID, githubActor, "build_refused", fmt.Sprintf("%s %s: %s", push.Repository, trigger.Target, refusal.Message))
	}
	return err
}

// runTrigger starts the build of a trigger or records why there is none. After an error it can run again.
func (s *Server) runTrigger(ctx context.Context, trigger store.BuildTrigger, push store.PushEvent) error {
	build := store.Build{
		OnPush: true, DeliveryID: push.DeliveryID, TriggerID: trigger.ID, Ref: push.Ref, RefKind: push.RefKind, CommitSHA: push.CommitSHA,
		AppDir: trigger.AppDir, Target: trigger.Target, Channel: trigger.Channel, Pool: trigger.Pool, SigningPolicy: trigger.SigningPolicy,
	}
	repo := store.WorkspaceRepository{
		WorkspaceID: trigger.WorkspaceID, GitHubID: push.RepositoryGitHubID, InstallationGitHubID: push.InstallationGitHubID,
		FullName: push.Repository, Private: push.Private, DefaultBranch: push.DefaultBranch,
	}
	joined, err := s.store.WorkspaceRepositories(ctx, trigger.WorkspaceID)
	if err != nil {
		return err
	}
	repo.CommitStatuses = slices.ContainsFunc(joined, func(r store.WorkspaceRepository) bool { return r.GitHubID == repo.GitHubID && r.CommitStatuses })
	access := githubclient.NoAccess
	refused := func(refusal *cloudapi.Error) error {
		return s.refusePush(ctx, trigger, push, refusal, s.commitStatus(repo, access, build))
	}
	member, err := s.store.WorkspaceMember(ctx, trigger.WorkspaceID, trigger.UserID)
	if errors.Is(err, store.ErrNotFound) || err == nil && !member.Role.AtLeast(store.RoleDeveloper) {
		return refused(refuse(cloudapi.CodeForbiddenRole, "The member who made this trigger may no longer build here."))
	}
	if err != nil {
		return err
	}
	if trigger.StoreApp != "" {
		if !s.canPublish(trigger) {
			return refused(refuse(cloudapi.CodeForbiddenRole, "Store publishing is disabled."))
		}
		if member.Role != store.RoleOwner || push.RefKind != store.RefTag || trigger.ReleaseVersion(push.Ref) == "" || trigger.Channel != "store" || trigger.SigningPolicy != cloudapi.SigningRequired {
			return refused(refuse(cloudapi.CodeForbiddenRole, "This tag has no active release authorization."))
		}
		build.Publication = "pending"
	}
	mirror, err := s.store.RepositoriesByUser(ctx, trigger.UserID)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(mirror, func(r store.Repository) bool { return r.GitHubID == repo.GitHubID && r.Paused() }) {
		return refused(refuseField(cloudapi.CodeNotFound, fieldRepository, "The repository is paused."))
	}
	user, err := s.store.UserByID(ctx, trigger.UserID)
	if err != nil {
		return err
	}
	access, err = s.github.Access(ctx, repo.InstallationGitHubID, repo.GitHubID, repo.FullName, githubclient.User{ID: user.GitHubID, Login: user.Login})
	if err != nil {
		const message = "GitHub did not confirm access to the repository."
		if errors.Is(err, githubclient.ErrRefused) {
			slog.WarnContext(ctx, "github refused to check the access for a trigger", "trigger", trigger.ID, "error", err)
			return refused(refuse(cloudapi.CodeGitHubUnconfirmed, message))
		}
		return unconfirmed(message, err)
	}
	if access < githubclient.Read || trigger.StoreApp != "" && access < githubclient.Write {
		return refused(refuseField(cloudapi.CodeNotFound, fieldRepository, "The member who made this trigger cannot read the repository any more."))
	}
	if err := s.store.SaveWorkspaceRepository(ctx, repo); err != nil {
		return err
	}
	build.UserID, build.CreatedBy, build.CommitStatus = user.ID, user.Login, s.commitStatus(repo, access, build)
	_, err = s.startBuilds(ctx, member.Workspace, repo, []store.Build{build}, githubActor)
	var refusal *cloudapi.Error
	switch {
	case errors.Is(err, store.ErrConflict):
		return nil // Another worker started it.
	case errors.As(err, &refusal):
		return refused(refusal)
	}
	return err
}

func (s *Server) handleCreateTrigger(w http.ResponseWriter, r *http.Request) {
	user, workspace, ok := s.workspaceUser(w, r, store.RoleViewer)
	if !ok {
		return
	}
	kind, pattern := r.PostFormValue("ref_kind"), strings.TrimSpace(r.PostFormValue("pattern"))
	if err := s.addTriggers(r.Context(), user, workspace, buildForm(r), kind, pattern); err != nil {
		s.refuseOnTriggers(w, r, user, workspace, "trigger", "Could not save the trigger.", err)
		return
	}
	http.Redirect(w, r, "/triggers", http.StatusSeeOther)
}

// addTriggers builds the targets at every push of a matching branch or tag, with one trigger for each, or adds none. The ref of the request is not used.
func (s *Server) addTriggers(ctx context.Context, user store.User, workspace store.Membership, in cloudapi.StartBuilds, kind, pattern string) error {
	if err := requireRole(workspace.Role, store.RoleDeveloper); err != nil {
		return err
	}
	in.Ref = "main" // Any valid name, because the pattern takes its place.
	requests, err := newBuilds(workspace, in)
	if err != nil {
		return err
	}
	if _, err := path.Match(pattern, ""); err != nil || !signingRefPattern.MatchString(pattern) || (kind != store.RefBranch && kind != store.RefTag) {
		return refuseField(cloudapi.CodeInvalidField, "pattern", "Choose branch or tag and enter a name, such as main or v*.")
	}
	existing, err := s.store.BuildTriggers(ctx, workspace.ID)
	if err != nil {
		return err
	}
	if len(existing)+len(requests) > maxTriggers {
		return refuse(cloudapi.CodeLimitReached, "This workspace has the most triggers allowed.")
	}
	repo, _, err := s.buildRepository(ctx, user.ID, workspace.ID, idOf(in.RepositoryID))
	if err != nil {
		return err
	}
	triggers := []store.BuildTrigger{}
	for _, request := range requests {
		triggers = append(triggers, store.BuildTrigger{
			WorkspaceID: workspace.ID, RepositoryGitHubID: repo.GitHubID, UserID: user.ID, CreatedBy: user.Login,
			RefKind: kind, Pattern: pattern, AppDir: request.AppDir, Target: request.Target, Channel: request.Channel, Pool: request.Pool, CreatedAt: s.now(), SigningPolicy: request.SigningPolicy,
		})
	}
	err = s.store.CreateBuildTriggers(ctx, triggers)
	if errors.Is(err, store.ErrConflict) {
		if len(triggers) > 1 {
			return refuse(cloudapi.CodeAlreadyExists, "A trigger for one of these targets exists already, so none was added.")
		}
		return refuse(cloudapi.CodeAlreadyExists, "That trigger exists already.")
	}
	if err != nil {
		return err
	}
	for _, t := range triggers {
		s.auditWorkspace(ctx, workspace.ID, user.Login, "build_trigger_added", fmt.Sprintf("%s %s %s %s", repo.FullName, kind, pattern, t.Target))
	}
	return nil
}

func (s *Server) handleDeleteTrigger(w http.ResponseWriter, r *http.Request) {
	user, workspace, ok := s.workspaceUser(w, r, store.RoleViewer)
	if !ok {
		return
	}
	if err := s.deleteTrigger(r.Context(), user, workspace, r.PathValue("id")); err != nil {
		s.refuseOnTriggers(w, r, user, workspace, "delete", "Could not delete the trigger.", err)
		return
	}
	http.Redirect(w, r, "/triggers", http.StatusSeeOther)
}

func (s *Server) deleteTrigger(ctx context.Context, user store.User, workspace store.Membership, id string) error {
	if err := requireRole(workspace.Role, store.RoleDeveloper); err != nil {
		return err
	}
	if workspace.Role != store.RoleOwner {
		all, err := s.store.BuildTriggers(ctx, workspace.ID)
		if err != nil {
			return err
		}
		for _, t := range all {
			if t.ID == idOf(id) && t.StoreApp != "" {
				return refuse(cloudapi.CodeForbiddenRole, "Only the workspace owner can disable publishing.")
			}
		}
	}
	trigger, err := s.store.DeleteBuildTrigger(ctx, workspace.ID, idOf(id))
	if errors.Is(err, store.ErrNotFound) {
		return refuse(cloudapi.CodeNotFound, "That trigger does not exist.")
	}
	if err != nil {
		return err
	}
	s.auditWorkspace(ctx, workspace.ID, user.Login, "build_trigger_deleted", fmt.Sprintf("%s %s %s", trigger.RefKind, trigger.Pattern, trigger.Target))
	return nil
}
