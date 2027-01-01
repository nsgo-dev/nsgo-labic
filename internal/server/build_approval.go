package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

const (
	// approvalTimeout is how long a build waits for an approval.
	approvalTimeout = 7 * 24 * time.Hour
	// maxRejectionReason limits what a person writes about a rejection, in characters.
	maxRejectionReason = 300
	// rejectedReason starts the reason of a build that an admin rejected. Their login follows, and then a full stop, or a colon and what they wrote.
	rejectedReason = "Rejected by "
	awaitsApproval = "An owner or admin of the workspace has to approve this build before it gets the signing credentials."
	nobodyApproved = "Nobody approved this build within 7 days."
)

// errAwaitsApproval stops a machine that asks for credentials which nobody approved.
var errAwaitsApproval = errors.New("server: the build has to be approved before it signs")

// needsApproval reports whether an admin has to approve a build before it gets the credentials of its plan. It is asked when the build is created, and again when a machine asks for the credentials, because they or the switch of the repository can have changed in between.
func (s *Server) needsApproval(ctx context.Context, build store.Build, signs signingPlan) (bool, error) {
	if len(signs.secrets) == 0 || build.ApprovedAt != nil {
		return false, nil
	}
	return s.store.SigningApproval(ctx, build.WorkspaceID, build.RepositoryGitHubID)
}

// awaitApproval makes a launching build wait and takes its machine away.
func (s *Server) awaitApproval(ctx context.Context, build store.Build) error {
	ctx = context.WithoutCancel(ctx)
	if _, err := s.store.HoldBuild(ctx, build.ID, build.RunnerID, s.now()); err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	s.releaseLater(ctx, build.RunnerID)
	return nil
}

// uses names all that a build gets, for the person who approves it. That can be a certificate although the packages cannot be signed, because something else is missing.
func (p signingPlan) uses() []string {
	out, values := p.credentials(), []string{}
	for _, secret := range p.secrets {
		if (repoSecret{BuildSecret: secret}).Custom() {
			values = append(values, secret.Name)
		}
	}
	return append(out, values...)
}

// rejectionOf returns who rejected a build and why, or nil.
func rejectionOf(build store.Build) *cloudapi.Rejection {
	rest, ok := strings.CutPrefix(build.Reason, rejectedReason)
	if !ok || build.Status != store.BuildCancelled {
		return nil
	}
	// A login has no colon.
	if login, reason, ok := strings.Cut(rest, ": "); ok {
		return &cloudapi.Rejection{By: login, Reason: reason}
	}
	return &cloudapi.Rejection{By: strings.TrimSuffix(rest, ".")}
}

// decideBuild approves or rejects a build that waits for it. The same decision of the same person again returns the build as it is, because an answer can get lost.
func (s *Server) decideBuild(ctx context.Context, user store.User, id string, in cloudapi.Approval, approve bool) (store.Build, store.Role, error) {
	build, role, err := s.memberBuild(ctx, user, id, store.RoleAdmin)
	if err != nil {
		return build, role, err
	}
	if in.CommitSHA != build.CommitSHA || in.Target != build.Target || in.Channel != build.Channel {
		return build, role, refuse(cloudapi.CodeApprovalMismatch, "That is not what this build builds. Reload it and decide again.")
	}
	reason := strings.Join(strings.Fields(in.Reason), " ")
	if utf8.RuneCountInString(reason) > maxRejectionReason {
		return build, role, refuseField(cloudapi.CodeInvalidField, "reason", fmt.Sprintf("Enter at most %d characters.", maxRejectionReason))
	}
	// The database cannot keep these.
	if !utf8.ValidString(reason) || strings.ContainsRune(reason, 0) {
		return build, role, refuseField(cloudapi.CodeInvalidField, "reason", "Write the reason as plain text.")
	}
	ctx = context.WithoutCancel(ctx)
	if build.Status == store.BuildAwaitingApproval {
		if approve {
			err = s.approveBuild(ctx, user, build)
		} else {
			err = s.rejectBuild(ctx, user, build, reason)
		}
		if err != nil {
			return build, role, err
		}
		if build, err = s.store.BuildByID(ctx, build.WorkspaceID, build.ID); err != nil {
			return build, role, err
		}
	}
	rejection := rejectionOf(build)
	switch {
	case approve && build.ApprovedBy == user.Login, !approve && rejection != nil && rejection.By == user.Login:
		return build, role, nil
	case build.Status.Terminal():
		return build, role, refuse(cloudapi.CodeAlreadyEnded, "That build has already ended.")
	case build.Status == store.BuildAwaitingApproval:
		return build, role, fmt.Errorf("server: build %d was not decided", build.ID)
	case build.ApprovedBy != "":
		return build, role, refuse(cloudapi.CodeApprovalMismatch, build.ApprovedBy+" has approved that build already.")
	}
	return build, role, refuse(cloudapi.CodeApprovalMismatch, "That build does not wait for an approval.")
}

func (s *Server) approveBuild(ctx context.Context, user store.User, build store.Build) error {
	_, err := s.store.ApproveBuild(ctx, build.ID, user.Login, s.now())
	if errors.Is(err, store.ErrNotFound) {
		return nil // Somebody else decided at the same moment.
	}
	if err != nil {
		return err
	}
	s.auditWorkspace(ctx, build.WorkspaceID, user.Login, "build_approved", buildSubject(build.ID))
	s.scheduleBuilds()
	return nil
}

func (s *Server) rejectBuild(ctx context.Context, user store.User, build store.Build, reason string) error {
	text := rejectedReason + user.Login + "."
	if reason != "" {
		text = rejectedReason + user.Login + ": " + reason
	}
	refused, err := s.refuseBuild(ctx, build.ID, text)
	if refused {
		s.auditWorkspace(ctx, build.WorkspaceID, user.Login, "build_rejected", buildSubject(build.ID))
	}
	return err
}

// refuseBuild cancels a build unless somebody has decided about it already, and reports whether it did.
func (s *Server) refuseBuild(ctx context.Context, id int64, reason string) (bool, error) {
	build, refused, err := s.store.RefuseBuild(ctx, id, reason, s.now())
	if refused {
		s.afterBuild(ctx, build)
	}
	return refused, err
}

// requireApproval turns the switch of a repository. A build that waits already still needs a decision after it is off.
func (s *Server) requireApproval(ctx context.Context, user store.User, workspace store.Membership, repositoryID string, required bool) error {
	repo, err := s.signingRepository(ctx, user, workspace, repositoryID)
	if err != nil {
		return err
	}
	if err := s.store.SetSigningApproval(ctx, workspace.ID, repo.GitHubID, required); err != nil {
		return err
	}
	action := "signing_approval_stopped"
	if required {
		action = "signing_approval_required"
	}
	s.auditWorkspace(ctx, workspace.ID, user.Login, action, repo.FullName)
	return nil
}

// queueApprovalMessages tells the admins about builds that wait for them. The database keeps one message for each person and build.
func (s *Server) queueApprovalMessages(ctx context.Context, now time.Time) error {
	open, err := s.store.OpenBuilds(ctx)
	if err != nil {
		return err
	}
	for _, build := range open {
		if build.Status != store.BuildAwaitingApproval || now.Sub(build.WaitsSince()) > sendWindow {
			continue
		}
		repository, source := oneLine(build.Repository), oneLine(build.Ref)
		if build.RefKind != "" {
			source = build.RefKind + " " + source
		}
		message := s.message(build.WorkspaceID, 0, fmt.Sprintf("approval:%d", build.ID),
			fmt.Sprintf("Build %d waits for an approval: %s", build.ID, repository), "/builds/"+apiID(build.ID),
			fmt.Sprintf("The build of %s (%s, commit %.7s) for %s by %s uses signing credentials. It starts after an owner or admin approves it, and is cancelled after 7 days.", repository, source, build.CommitSHA, build.Target, oneLine(build.CreatedBy)))
		if err := s.store.QueueNotification(ctx, message, now); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) handleDecision(approve bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user, ok := s.buildUser(w, r)
		if !ok {
			return
		}
		in := cloudapi.Approval{CommitSHA: r.PostFormValue("commit_sha"), Target: r.PostFormValue("target"), Channel: r.PostFormValue("channel"), Reason: r.PostFormValue("reason")}
		build, role, err := s.decideBuild(r.Context(), user, r.PathValue("id"), in, approve)
		if err == nil {
			http.Redirect(w, r, "/builds/"+apiID(build.ID), http.StatusSeeOther)
			return
		}
		if form, ok := s.refusedForm(r, "build", "decision", role, err); ok && build.ID != 0 {
			s.renderBuild(w, r, user, build, role, form)
			return
		}
		s.buildFailure(w, r, "Could not decide about the build.", err)
	}
}

func (s *Server) handleSigningApproval(w http.ResponseWriter, r *http.Request) {
	user, workspace, ok := s.workspaceUser(w, r, store.RoleViewer)
	if !ok {
		return
	}
	if err := s.requireApproval(r.Context(), user, workspace, r.PostFormValue("repository"), r.PostFormValue("required") == "true"); err != nil {
		s.refuseSigning(w, r, user, workspace, "signing-approval", err)
		return
	}
	http.Redirect(w, r, signingPage(r), http.StatusSeeOther)
}

func (s *Server) apiDecideBuild(approve bool) func(*http.Request, apiCaller) (any, error) {
	return func(r *http.Request, caller apiCaller) (any, error) {
		in, err := readAPI[cloudapi.Approval](r)
		if err != nil {
			return nil, err
		}
		build, role, err := s.decideBuild(r.Context(), caller.user, r.PathValue("id"), in, approve)
		if err != nil {
			return nil, err
		}
		return s.callerDetail(r.Context(), caller, build, role)
	}
}
