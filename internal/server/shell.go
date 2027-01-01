package server

import (
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/plans"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

// shellView is what stands around every page of a signed-in person.
type shellView struct {
	// Operator is set on the pages for self-hosted runners, whose side bar has no workspace.
	Operator bool
	// Workspace is the selected one. It is nil on the operator's pages, on a server without builds, and when it could not be loaded.
	Workspace  *cloudapi.Workspace
	Workspaces []cloudapi.WorkspaceRef
	Plan       plans.Plan
	// PastDue is set while Stripe retries a failed payment.
	PastDue bool
	// Invitations are those that the person has not answered.
	Invitations []cloudapi.Invitation
	Credits     creditMeter
}

// CanBuild and CanManage are the rights of the person in the selected workspace.
func (v *shellView) CanBuild() bool  { return v.Workspace != nil && v.Workspace.Rights.Build }
func (v *shellView) CanManage() bool { return v.Workspace != nil && v.Workspace.Rights.Manage }

// creditMeter is what a workspace has of its credits in the month.
type creditMeter struct {
	// Unlimited is set for a plan without a limit, which has nothing left to show.
	Unlimited                         bool
	Used, Reserved, Included, Balance int64
	ResetsAt                          time.Time
}

func creditsOf(usage cloudapi.Usage) creditMeter {
	m := creditMeter{Used: usage.Credits, Reserved: usage.Reserved, Balance: usage.Balance, ResetsAt: usage.ResetsAt, Unlimited: usage.IncludedCredits == nil}
	if !m.Unlimited {
		m.Included = *usage.IncludedCredits
	}
	return m
}

// Left is what the plan still has for builds that have not started.
func (m creditMeter) Left() int64 { return max(m.Included-m.Used-m.Reserved, 0) }

// Available is Left with the prepaid credits, which builds use after those of the plan.
func (m creditMeter) Available() int64 { return m.Left() + max(m.Balance, 0) }

// UsedWidth, HeldStart and HeldWidth are the parts of the meter, as attributes of an SVG, because the content security policy forbids styles.
func (m creditMeter) UsedWidth() string { return percent(m.Used, m.Included) }
func (m creditMeter) HeldStart() string { return percent(m.Used, m.Included) }
func (m creditMeter) HeldWidth() string {
	return percent(min(m.Reserved, max(m.Included-m.Used, 0)), m.Included)
}

// percent is a part of a whole as a width. It never goes over the whole.
func percent(part, whole int64) string {
	if whole <= 0 || part <= 0 {
		return "0%"
	}
	return fmt.Sprintf("%.1f%%", 100*float64(min(part, whole))/float64(whole))
}

// shellOf loads the shell of a page. The page matters more than what stands around it, so an error only leaves parts out.
func (s *Server) shellOf(r *http.Request, user store.User, operator bool) *shellView {
	shell := &shellView{Operator: operator || !s.cfg.Builds.Enabled}
	if shell.Operator {
		return shell
	}
	ctx := r.Context()
	workspace, err := s.currentWorkspace(r, user.ID)
	if err == nil {
		var detail cloudapi.Workspace
		if detail, err = s.workspaceDetail(ctx, workspace); err == nil {
			shell.Workspace, shell.Plan, shell.PastDue, shell.Credits = &detail, plans.ForWorkspace(workspace.Workspace), workspace.PlanPastDue, creditsOf(detail.Usage)
		}
	}
	if err != nil {
		slog.WarnContext(ctx, "load the workspace of the shell failed", "error", err)
	}
	if shell.Workspaces, err = s.workspaceRefs(ctx, user); err != nil {
		slog.WarnContext(ctx, "load the workspaces of the shell failed", "error", err)
	}
	if shell.Invitations, err = s.receivedInvitations(ctx, user); err != nil {
		slog.WarnContext(ctx, "load the invitations of the shell failed", "error", err)
	}
	return shell
}

// buildPages are the pages, by their entry in the navigation, that say when builds of the workspace do not start.
var buildPages = []string{"builds", "releases", "triggers", "signing", "billing"}

// IsOwner reports whether the person can choose the plan of the selected workspace.
func (v *shellView) IsOwner() bool {
	return v.Workspace != nil && store.Role(v.Workspace.Role) == store.RoleOwner
}

// ShowsPlanNeeded reports whether the page is about starting builds and the workspace cannot build before it has a plan. The first visit makes that its first step.
func (d pageData) ShowsPlanNeeded() bool {
	return d.Shell.Workspace != nil && d.Shell.Plan.ID == plans.None.ID && (d.BuildsPage != nil && !d.BuildsPage.FirstVisit() || d.NewBuild != nil || d.TriggersPage != nil)
}

// ShowsPause and the ones after it choose the notices above a page.
func (d pageData) ShowsPause() bool {
	return d.BuildPause != "" && slices.Contains(buildPages, d.ActiveNav)
}

func (d pageData) ShowsSuspension() bool {
	return d.Shell.Workspace != nil && d.Shell.Workspace.Suspended != "" && slices.Contains(buildPages, d.ActiveNav)
}

// ShowsSigningPause is false on the page for signing, whose own switch says it.
func (d pageData) ShowsSigningPause() bool {
	return d.Shell.Workspace != nil && d.Shell.Workspace.SigningPaused && slices.Contains([]string{"builds", "releases", "triggers"}, d.ActiveNav)
}

// ShowsPastDue is false on the billing page, which says more about it.
func (d pageData) ShowsPastDue() bool {
	return d.Shell.PastDue && d.Shell.CanManage() && d.ActiveNav != "billing"
}

// Heading is the text of the browser's tab.
func (d pageData) Heading() string {
	if d.Title == "" {
		return d.Brand
	}
	return d.Title + " - " + d.Brand
}

// switchedPage is where the switch of the workspace leads: to the page it was used on, if the person may open it in the other workspace. The pages of a build and of a new build lead to the list, because they belong to the workspace that the person leaves.
func switchedPage(next string, role store.Role) string {
	if !slices.Contains([]string{"releases", "triggers", "signing", "workspace", "repositories", "billing"}, next) || !role.AtLeast(store.RoleAdmin) && (next == "signing" || next == "billing") {
		next = "builds"
	}
	return "/" + next
}
