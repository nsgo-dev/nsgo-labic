package server

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/plans"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

// FreeBuildKey names a GitHub account in the list of people whose free builds of a month are used. Without the server's key, nobody can tell whom it names.
func FreeBuildKey(secretKey []byte, githubID int64) string {
	mac := hmac.New(sha256.New, secretKey)
	mac.Write([]byte("free-builds:" + strconv.FormatInt(githubID, 10)))
	return hex.EncodeToString(mac.Sum(nil))
}

// freeBuildHold keeps the person from free builds until the next month.
func (s *Server) freeBuildHold(user store.User) store.FreeBuildHold {
	return store.FreeBuildHold{Key: FreeBuildKey(s.cfg.SecretKey, user.GitHubID), EndsAt: buildPeriodStart(s.now()).AddDate(0, 1, 0)}
}

// mayEnd refuses to end a workspace that someone pays for, or that an operator suspended. The caller holds stripeMu, so no event changes the plan in between.
func (s *Server) mayEnd(ctx context.Context, workspaceID int64) error {
	workspace, err := s.store.WorkspaceByID(ctx, workspaceID)
	if errors.Is(err, store.ErrNotFound) {
		return refuse(cloudapi.CodeNotFound, "That workspace does not exist.")
	}
	if err != nil {
		return err
	}
	if workspace.Suspended != "" {
		return refuse(cloudapi.CodeWorkspaceSuspended, "Builds of this workspace are stopped, so only support can delete it.")
	}
	active, endsAt := workspace.PlanFromStripe && plans.ForWorkspace(workspace).Paid(), workspace.PlanEndsAt
	// The stored plan is late when a webhook is, so Stripe is asked too.
	if !active && s.stripe != nil && s.hasStripeCustomer(workspace) {
		subscriptions, err := s.stripe.Subscriptions(ctx, workspace.StripeCustomer)
		if err != nil {
			return fmt.Errorf("read subscriptions: %w", err)
		}
		if active = len(subscriptions) > 0; active {
			endsAt = subscriptions[0].EndsAt
		}
	}
	switch {
	case active && endsAt != nil:
		return refuse(cloudapi.CodeSubscriptionActive, "The subscription runs until "+endsAt.UTC().Format(time.DateOnly)+". You can delete it after that.")
	case active:
		return refuse(cloudapi.CodeSubscriptionActive, "The workspace has a subscription. Cancel it under Manage subscription first. You can delete the workspace when the paid time has ended.")
	}
	return nil
}

// deleteWorkspace deletes a team when its owner typed the name. What people can use goes at once, and MaintainExits deletes the rest.
func (s *Server) deleteWorkspace(ctx context.Context, user store.User, workspace store.Membership, name string) error {
	if err := requireRole(workspace.Role, store.RoleOwner); err != nil {
		return err
	}
	if workspace.Personal() {
		return refuse(cloudapi.CodePersonalWorkspace, "Your personal workspace goes with your account. Delete the account instead.")
	}
	if name != workspace.Name {
		return refuseField(cloudapi.CodeInvalidField, "name", "That is not the name of this workspace. Nothing was deleted.")
	}
	s.stripeMu.Lock()
	defer s.stripeMu.Unlock()
	if err := s.mayEnd(ctx, workspace.ID); err != nil {
		return err
	}
	err := s.store.DeleteWorkspace(ctx, workspace.ID, user.ID, s.now())
	if errors.Is(err, store.ErrNotFound) {
		return refuse(cloudapi.CodeNotFound, "That workspace does not exist.")
	}
	if err != nil {
		return err
	}
	slog.Info("a workspace was deleted", "workspace", workspace.ID)
	s.stopWorkspace(ctx, workspace.ID)
	return nil
}

// stopWorkspace ends the builds of a deleted workspace after the request. Maintenance does the same when the process stops before.
func (s *Server) stopWorkspace(ctx context.Context, id int64) {
	background := context.WithoutCancel(ctx)
	s.background(func() {
		open, err := s.store.OpenBuilds(background)
		if err != nil {
			slog.Error("load builds of a deleted workspace failed", "workspace", id, "error", err)
			return
		}
		for _, build := range open {
			if build.WorkspaceID == id {
				s.endBuild(background, build.ID, store.BuildCancelled, workspaceDeleted)
			}
		}
	})
}

const workspaceDeleted = "The workspace was deleted."

// convertWorkspace makes a team of a personal workspace. The workspace keeps its id, so its signing credentials still open, and its plan, builds and credits. The person gets a new personal workspace.
func (s *Server) convertWorkspace(ctx context.Context, user store.User, workspace store.Membership, name string) (cloudapi.WorkspaceRef, error) {
	refused := func(err error) (cloudapi.WorkspaceRef, error) { return cloudapi.WorkspaceRef{}, err }
	if err := requireRole(workspace.Role, store.RoleOwner); err != nil {
		return refused(err)
	}
	isTeam := func() error { return refuse(cloudapi.CodeAlreadyExists, "This workspace is a team already.") }
	if !workspace.Personal() {
		return refused(isTeam())
	}
	if err := checkWorkspaceName(name); err != nil {
		return refused(err)
	}
	// The new personal workspace would not be suspended.
	if workspace.Suspended != "" {
		return refused(refuse(cloudapi.CodeWorkspaceSuspended, "Builds of this workspace are stopped: "+workspace.Suspended))
	}
	if err := s.mayOwnAnother(ctx, user); err != nil {
		return refused(err)
	}
	team, err := s.store.ConvertWorkspace(ctx, store.Conversion{
		WorkspaceID: workspace.ID, UserID: user.ID, Name: name, Paid: plans.ForWorkspace(workspace.Workspace).Paid(),
		PeriodStart: buildPeriodStart(s.now()), Hold: s.freeBuildHold(user),
	})
	switch {
	case errors.Is(err, store.ErrFreeBuildsUsed):
		return refused(refuse(cloudapi.CodePlanRequired, "This workspace used free builds this month. Choose a paid plan first, or convert it next month."))
	case errors.Is(err, store.ErrNotFound):
		return refused(isTeam())
	case err != nil:
		return refused(err)
	}
	s.auditWorkspace(ctx, team.ID, user.Login, "workspace_converted", name)
	return workspaceRef(store.Membership{Workspace: team, Role: store.RoleOwner}), nil
}

// deleteAccount deletes a person's account with the personal workspace when the person typed the login.
func (s *Server) deleteAccount(ctx context.Context, user store.User, login string) error {
	if !strings.EqualFold(login, user.Login) {
		return refuseField(cloudapi.CodeInvalidField, "login", "That is not your GitHub user name. Nothing was deleted.")
	}
	inUse, err := AccountInUse(ctx, s.store, user.ID, s.now())
	if err != nil {
		return err
	}
	if inUse {
		return refuse(cloudapi.CodeAccountInUse, "The account still has agents, cloud accounts or jobs. Revoke the agents and cloud accounts, and wait for the jobs to end.")
	}
	personal, err := s.store.PersonalWorkspace(ctx, user.ID)
	if err != nil {
		return err
	}
	s.stripeMu.Lock()
	defer s.stripeMu.Unlock()
	if err := s.mayEnd(ctx, personal.ID); err != nil {
		return err
	}
	now := s.now()
	exit, err := s.store.DeleteAccount(ctx, store.AccountDeletion{UserID: user.ID, PeriodStart: buildPeriodStart(now), Hold: s.freeBuildHold(user)}, now)
	var needed *store.SoleOwnerError
	if errors.As(err, &needed) {
		return soleOwner(needed)
	}
	if err != nil {
		return err
	}
	slog.Info("an account was deleted", "user", user.ID, "workspace", exit.PersonalID)
	for _, team := range exit.Teams {
		s.auditWorkspace(ctx, team, user.Login, "account_deleted", "")
	}
	s.stopWorkspace(ctx, exit.PersonalID)
	background := context.WithoutCancel(ctx)
	s.background(func() {
		if err := s.finishAccount(background, store.DeletedAccount{UserID: user.ID, DeletedAt: now}); err != nil {
			slog.Warn("revoke the github authorization of a deleted account failed", "user", user.ID, "error", err)
		}
	})
	return nil
}

// ownedWorkspace names a workspace in the details of CodeLastOwner.
type ownedWorkspace struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func soleOwner(needed *store.SoleOwnerError) error {
	owned, names := []ownedWorkspace{}, []string{}
	for _, workspace := range needed.Workspaces {
		owned, names = append(owned, ownedWorkspace{ID: apiID(workspace.ID), Name: workspace.Name}), append(names, workspace.Name)
	}
	refused := refuse(cloudapi.CodeLastOwner, "You are the only owner of "+strings.Join(names, ", ")+". Make someone else an owner, or delete the workspace first.")
	details, err := json.Marshal(owned)
	if err != nil {
		return err
	}
	refused.Details = details
	return refused
}

// AccountInUse reports whether the account still runs machines for GitHub Actions jobs, whose credentials go with the account.
func AccountInUse(ctx context.Context, st store.Store, userID int64, now time.Time) (bool, error) {
	agents, err := st.AgentsByUser(ctx, userID)
	if err != nil {
		return false, err
	}
	accounts, err := st.CloudAccountsByUser(ctx, userID)
	if err != nil {
		return false, err
	}
	active, err := st.ActiveJobsByUser(ctx, userID)
	if err != nil {
		return false, err
	}
	pending, err := st.PendingJobs(ctx, userID)
	if err != nil {
		return false, err
	}
	machines, err := st.MachinesByUser(ctx, userID, now)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(accounts, store.CloudAccount.IsOpen) || len(agents)+len(active)+len(pending)+len(machines) > 0, nil
}
