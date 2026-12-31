package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/githubclient"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

// admit refuses GitHub accounts that may not sign in. A closed deployment takes the logins of its settings, the accounts that the operator admitted, and the people whom its customers invited or already work with. An account that the operator revoked stays out in any case.
func (s *Server) admit(ctx context.Context, account githubclient.User) error {
	message := "This deployment does not allow new accounts."
	if s.cfg.Support.Email != "" {
		message = "This GitHub account has no access to " + s.cfg.Brand + "."
	}
	refused := refuse(cloudapi.CodeAccessRequired, message)
	grant, err := s.store.AccessGrant(ctx, account.ID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	if grant.RevokedAt != nil {
		return refused
	}
	if err == nil || s.cfg.AllowSignup(account.Login) {
		return nil
	}
	// Teams belong to builds. A server for jobs only stays with its list, also when an earlier setup left teams in the database.
	if !s.cfg.Builds.Enabled {
		return refused
	}
	invitations, err := s.store.InvitationsFor(ctx, account.ID, s.now())
	if err != nil || len(invitations) > 0 {
		return err
	}
	shares, err := s.store.SharesTeam(ctx, account.ID)
	if err != nil || shares {
		return err
	}
	return refused
}

// stillAdmitted asks admit about a person who signed in before. Sessions, tokens and codes need it each time, so people who lose access are out with their next request.
func (s *Server) stillAdmitted(ctx context.Context, user store.User) error {
	return s.admit(ctx, githubclient.User{ID: user.GitHubID, Login: user.Login})
}

func (s *Server) refuseSignIn(w http.ResponseWriter, r *http.Request, err error) {
	var refused *cloudapi.Error
	if !errors.As(err, &refused) {
		slog.ErrorContext(r.Context(), "check access failed", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Could not check your access. Try again.")
		return
	}
	s.failWith(w, r, refused.Status, refused.Message, s.support().contact("To ask for access, write to "+s.cfg.Support.Email, "Access to "+s.cfg.Brand))
}

// homePage is the first page of a signed-in person.
func (s *Server) homePage() string {
	if s.cfg.JobsEnabled {
		return "/dashboard"
	}
	return "/builds"
}

// firstPage is where a sign-in leads. On a server that only builds packages, that is the invitation of a person who has one, because the builds page does not show it.
func (s *Server) firstPage(ctx context.Context, user store.User) string {
	pending, err := s.termsPending(ctx, user)
	if err != nil {
		slog.Warn("load accepted terms failed", "error", err)
	}
	if pending {
		return "/terms"
	}
	if s.cfg.JobsEnabled {
		return s.homePage()
	}
	invitations, err := s.store.InvitationsFor(ctx, user.GitHubID, s.now())
	if err != nil {
		slog.WarnContext(ctx, "load invitations failed", "error", err)
	}
	if len(invitations) > 0 {
		return "/workspace"
	}
	return s.homePage()
}

// sellsApple reports whether the platform itself builds Apple targets for customers.
func (s *Server) sellsApple() bool { return s.cfg.Builds.Apple == config.AppleOn }

// appleClosed says why the platform does not build an Apple target.
func (s *Server) appleClosed() *cloudapi.Error {
	message := "No build machines for that target are available."
	if s.cfg.Builds.Apple == config.AppleWaitlist {
		message = "Apple targets have a waiting list."
		if s.cfg.Support.Email != "" {
			message += " To join it, write to " + s.cfg.Support.Email + "."
		}
	}
	return refuseField(cloudapi.CodeTargetUnavailable, "target", message)
}
