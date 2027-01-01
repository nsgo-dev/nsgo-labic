package store

import (
	"context"
	"errors"
	"time"
)

// Role is what a member may do in a workspace.
type Role string

const (
	RoleOwner     Role = "owner"
	RoleAdmin     Role = "admin"
	RoleDeveloper Role = "developer"
	RoleViewer    Role = "viewer"
)

// Roles lists the roles from the strongest to the weakest.
var Roles = []Role{RoleOwner, RoleAdmin, RoleDeveloper, RoleViewer}

// AtLeast reports whether r includes everything min allows. An unknown role
// allows nothing.
func (r Role) AtLeast(min Role) bool {
	rank := func(role Role) int {
		for i, known := range Roles {
			if known == role {
				return i
			}
		}
		return len(Roles)
	}
	return rank(r) < len(Roles) && rank(r) <= rank(min)
}

// ErrLastOwner reports a change that would leave a workspace without an owner.
var ErrLastOwner = errors.New("store: last owner")

// Workspace owns builds, signing secrets and a plan. A personal workspace
// belongs to one user and takes no other members.
type Workspace struct {
	ID   int64
	Name string
	// PersonalUserID is zero for team workspaces.
	PersonalUserID int64
	Plan           string
	// PlanPastDue is set while Stripe retries a failed payment.
	PlanPastDue bool
	// PlanEndsAt is set when the subscription was cancelled and still runs.
	PlanEndsAt *time.Time
	// PlanFromStripe is set when a subscription set the plan, not an operator.
	PlanFromStripe bool
	StripeCustomer string
	// StripeLive says whether StripeCustomer is from live mode.
	StripeLive bool
	CreatedAt  time.Time
	// Suspended says why the workspace may not build. Empty means it may.
	Suspended string
	// SigningPaused keeps builds that would sign waiting. SigningChangedAt is when that changed last.
	SigningPaused    bool
	SigningChangedAt *time.Time
	// DeletedAt is set after the owner deleted the workspace. Only WorkspaceByStripeCustomer and DeletedWorkspaces return such a workspace.
	DeletedAt *time.Time
}

func (w Workspace) Personal() bool { return w.PersonalUserID != 0 }

// Membership is a workspace with one user's role in it.
type Membership struct {
	Workspace
	Role Role
}

type Member struct {
	UserID int64
	Login  string
	Role   Role
}

// Invitation is bound to a GitHub account id, because a login can be renamed
// and then taken by someone else.
type Invitation struct {
	ID          int64
	WorkspaceID int64
	Workspace   string
	GitHubID    int64
	Login       string
	Role        Role
	InvitedBy   string
	ExpiresAt   time.Time
}

type WorkspaceRepository struct {
	WorkspaceID          int64
	GitHubID             int64
	InstallationGitHubID int64
	FullName             string
	Private              bool
	// DefaultBranch is empty until GitHub has named it.
	DefaultBranch string
	// CommitStatuses is set when an admin of the repository allows results on commits from members who cannot push to it.
	CommitStatuses bool
	// SigningApproval is set when a build gets signing credentials only after an admin approved it.
	SigningApproval bool
}

// SigningRule names refs of a repository whose builds may use its signing credentials. A repository without rules signs nothing.
type SigningRule struct {
	RepositoryGitHubID int64
	// RefKind is RefBranch or RefTag.
	RefKind string
	Pattern string
}

type WorkspaceEvent struct {
	ID          int64
	WorkspaceID int64
	// Actor is a login, or the name of the platform part that acted.
	Actor     string
	Action    string
	Subject   string
	CreatedAt time.Time
}

type WorkspaceStore interface {
	// PersonalWorkspace returns the user's own workspace and creates it on
	// first use.
	PersonalWorkspace(ctx context.Context, userID int64) (Workspace, error)
	CreateWorkspace(ctx context.Context, userID int64, name string, now time.Time) (Workspace, error)
	// WorkspaceMember returns ErrNotFound for users who are not members.
	WorkspaceMember(ctx context.Context, workspaceID, userID int64) (Membership, error)
	WorkspacesByUser(ctx context.Context, userID int64) ([]Membership, error)
	WorkspaceByID(ctx context.Context, id int64) (Workspace, error)
	RenameWorkspace(ctx context.Context, id int64, name string) error
	// SetWorkspacePlan sets a plan that no subscription pays for.
	SetWorkspacePlan(ctx context.Context, id int64, plan string) error
	// SetSubscriptionPlan sets the plan that the subscriptions pay for.
	SetSubscriptionPlan(ctx context.Context, id int64, plan string, pastDue bool, endsAt *time.Time) error
	// SuspendWorkspace stops builds for a reason. An empty reason allows them.
	SuspendWorkspace(ctx context.Context, id int64, reason string) error
	// SetSigningPause pauses or resumes signing. Resuming also ends the delays of queued builds, such as one whose machine was refused the credentials.
	SetSigningPause(ctx context.Context, id int64, paused bool, now time.Time) error
	SetStripeCustomer(ctx context.Context, id int64, customerID string, live bool) error
	WorkspaceByStripeCustomer(ctx context.Context, customerID string) (Workspace, error)

	WorkspaceMembers(ctx context.Context, id int64) ([]Member, error)
	// SetMemberRole and RemoveMember return ErrLastOwner instead of leaving the
	// workspace without an owner.
	SetMemberRole(ctx context.Context, id, userID int64, role Role) error
	RemoveMember(ctx context.Context, id, userID int64) error

	// Invite creates or replaces the invitation of one GitHub account, and returns it with its id.
	Invite(ctx context.Context, invitation Invitation) (Invitation, error)
	WorkspaceInvitations(ctx context.Context, id int64, now time.Time) ([]Invitation, error)
	InvitationsFor(ctx context.Context, githubID int64, now time.Time) ([]Invitation, error)
	// AcceptInvitation makes the invited user a member. maxMembers limits the
	// members of the workspace; a negative value means no limit.
	AcceptInvitation(ctx context.Context, invitationID int64, user User, maxMembers int, now time.Time) (Membership, error)
	DeclineInvitation(ctx context.Context, invitationID, githubID int64) error
	DeleteInvitation(ctx context.Context, workspaceID, invitationID int64) error

	// SaveWorkspaceRepository keeps the stored default branch when repo has none, and never changes CommitStatuses and SigningApproval.
	SaveWorkspaceRepository(ctx context.Context, repo WorkspaceRepository) error
	// SetSigningRules replaces the rules of one repository, which must differ from each other.
	SetSigningRules(ctx context.Context, workspaceID, githubID int64, rules []SigningRule) error
	SigningRules(ctx context.Context, workspaceID int64) ([]SigningRule, error)
	// SetSigningApproval returns ErrNotFound for a repository that is not in the workspace, and SigningApproval false.
	SetSigningApproval(ctx context.Context, workspaceID, githubID int64, required bool) error
	SigningApproval(ctx context.Context, workspaceID, githubID int64) (bool, error)
	WorkspaceRepositories(ctx context.Context, workspaceID int64) ([]WorkspaceRepository, error)
	DeleteWorkspaceRepository(ctx context.Context, workspaceID, githubID int64) error

	// AddWorkspaceEvent writes nothing for a deleted workspace.
	AddWorkspaceEvent(ctx context.Context, event WorkspaceEvent) error
	// WorkspaceEvents returns events before beforeID, newest first. A zero
	// beforeID starts at the newest event.
	WorkspaceEvents(ctx context.Context, workspaceID, beforeID int64, limit int) ([]WorkspaceEvent, error)
}
