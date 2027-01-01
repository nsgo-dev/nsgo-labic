package server

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/githubclient"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

const (
	outboxInterval = 15 * time.Second
	// A lease is longer than the work it covers, and says how long the work of a process that stopped has to wait.
	pushTime, pushLease     = time.Minute, 90 * time.Second
	phoneTime, phoneLease   = 30 * time.Second, time.Minute
	statusTime, statusLease = 15 * time.Second, time.Minute
	// sendWindow is how long a commit status or a message is worth another try.
	sendWindow = 24 * time.Hour
	// afterRequestTime ends work after a request that takes too long. RunOutbox does the rest.
	afterRequestTime = 5 * time.Minute
	// outboxRetention is how long refused pushes are shown and messages are known as sent.
	outboxRetention = 90 * 24 * time.Hour
)

// outboxPasses is what the loop did when. Only the loop uses it.
type outboxPasses struct{ credits, certificates, prune time.Time }

// inBackground works on what a request recorded, after the request. RunOutbox does it when this fails or the process stops.
func (s *Server) inBackground(ctx context.Context, work func(context.Context) error) {
	ctx = context.WithoutCancel(ctx)
	s.background(func() {
		ctx, cancel := context.WithTimeout(ctx, afterRequestTime)
		defer cancel()
		if err := work(ctx); err != nil {
			slog.ErrorContext(ctx, "work after a request failed", "error", err)
		}
	})
}

// RunOutbox does what was recorded and not done yet, until the context ends: builds of pushes, commit statuses and mail.
func (s *Server) RunOutbox(ctx context.Context) {
	ticker := time.NewTicker(outboxInterval)
	defer ticker.Stop()
	for {
		// A shutdown waits for the message that is on its way.
		s.working.Add(1)
		s.workOutbox(ctx)
		s.working.Add(-1)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Server) workOutbox(ctx context.Context) {
	for _, step := range []struct {
		name string
		run  func(context.Context) error
	}{
		{"pushes", s.runPushes}, {"commit statuses", s.sendStatuses}, {"notifications", s.queueNotifications}, {"mail", s.sendMail}, {"phones", s.tellPhones}, {"cleanup", s.pruneOutbox},
	} {
		s.guard("outbox", func() {
			if err := step.run(ctx); err != nil && ctx.Err() == nil {
				slog.ErrorContext(ctx, "outbox failed", "step", step.name, "error", err)
			}
		})
	}
}

func (s *Server) pruneOutbox(ctx context.Context) error {
	now := s.now()
	if now.Sub(s.outbox.prune) < time.Hour {
		return nil
	}
	s.outbox.prune = now
	return s.store.PruneEvents(ctx, now.Add(-sendWindow), now.Add(-outboxRetention))
}

// runPushes starts the builds of all pushes that are due.
func (s *Server) runPushes(ctx context.Context) error {
	for {
		now := s.now()
		push, err := s.store.ClaimPush(ctx, now, now.Add(pushLease))
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		work, cancel := context.WithTimeout(ctx, pushTime)
		err = s.startTriggers(work, push)
		cancel()
		if err != nil {
			slog.WarnContext(ctx, "build on push failed and will be tried again", "delivery", push.DeliveryID, "attempt", push.Attempts, "error", err)
			err = s.store.RetryPush(ctx, push.DeliveryID, retryDelay{failures: push.Attempts - 1}.after(s.now()).until)
		} else {
			err = s.store.FinishPush(ctx, push.DeliveryID)
		}
		if err != nil {
			return err
		}
	}
}

// commitStatus returns the context under which GitHub shows the result of a build next to its commit, or nothing when it must not. People who can only read a repository could otherwise put a mark on its commits.
func (s *Server) commitStatus(repo store.WorkspaceRepository, access githubclient.Access, build store.Build) string {
	if !s.cfg.Builds.CommitStatus || access < githubclient.Write && !repo.CommitStatuses {
		return ""
	}
	name := "nsgo-cloud/" + build.Target
	if build.Channel != "" {
		name += "-" + build.Channel
	}
	if build.AppDir != "." {
		name += " (" + build.AppDir + ")"
	}
	return name
}

// sendStatuses tells GitHub every result that is due.
func (s *Server) sendStatuses(ctx context.Context) error {
	if !s.cfg.Builds.CommitStatus {
		return nil
	}
	for {
		now := s.now()
		status, err := s.store.ClaimCommitStatus(ctx, now, now.Add(statusLease))
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := s.store.ReleaseCommitStatus(ctx, status, s.sendStatus(ctx, status)); err != nil {
			return err
		}
	}
}

// sendStatus returns when to try again, or nil. The text is fixed, because everyone who sees the repository can read it.
func (s *Server) sendStatus(ctx context.Context, status store.CommitStatus) *time.Time {
	state, description, page := "pending", "The build is waiting or running.", "/builds/"+apiID(status.BuildID)
	switch status.State {
	case "":
		state, description, page = "error", "No build was started. Open NSGo Cloud for the reason.", "/triggers"
	case store.BuildSucceeded:
		state, description = "success", "The packages are ready."
		switch status.Signing {
		case "", cloudapi.SigningNotNeeded:
		case cloudapi.SigningSigned:
			description = "The packages are ready and signed."
		default:
			description = "The packages are ready. The build had no signing credentials."
		}
	case store.BuildFailed:
		state, description = "failure", "The build failed."
	case store.BuildCancelled:
		state, description = "error", "The build was cancelled."
	case store.BuildError:
		state, description = "error", "The build could not run and was not charged."
	}
	ctx, cancel := context.WithTimeout(ctx, statusTime)
	defer cancel()
	err := s.github.SetCommitStatus(ctx, status.InstallationGitHubID, status.RepositoryGitHubID, status.Repository, status.CommitSHA, githubclient.CommitStatus{
		State: state, Description: description, Context: status.Context, TargetURL: s.cfg.BaseURL + page,
	})
	if err == nil {
		return nil
	}
	now := s.now()
	giveUp := errors.Is(err, githubclient.ErrRefused) || now.Sub(status.Since) > sendWindow
	slog.WarnContext(ctx, "set commit status failed", "build", status.BuildID, "repository", status.Repository, "attempt", status.Attempts, "given_up", giveUp, "error", err)
	if giveUp {
		return nil
	}
	next := retryDelay{failures: status.Attempts - 1}.after(now).until
	return &next
}

// allowCommitStatuses lets results of members who cannot push to the repository appear on its commits, or stops that. Only an admin of the repository on GitHub can allow it, because everyone who sees the repository sees the marks.
func (s *Server) allowCommitStatuses(ctx context.Context, user store.User, workspace store.Membership, id string, allowed bool) error {
	if err := requireRole(workspace.Role, store.RoleAdmin); err != nil {
		return err
	}
	action := "commit_statuses_stopped"
	if allowed {
		_, access, err := s.buildRepository(ctx, user.ID, workspace.ID, idOf(id))
		if err != nil {
			return err
		}
		if access < githubclient.Admin {
			return refuse(cloudapi.CodeForbiddenRole, "Only an admin of the repository on GitHub can allow this.")
		}
		action = "commit_statuses_allowed"
	}
	err := s.store.SetCommitStatuses(ctx, workspace.ID, idOf(id), allowed)
	if errors.Is(err, store.ErrNotFound) {
		return refuse(cloudapi.CodeNotFound, "That repository is not in this workspace.")
	}
	if err != nil {
		return err
	}
	s.auditWorkspace(ctx, workspace.ID, user.Login, action, id)
	return nil
}
