package server

import (
	"errors"
	"net/http"
	"slices"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/plans"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

// triggersView is the page of the pushes that start builds.
type triggersView struct {
	Plan       plans.Plan
	Publishing bool
	Releases   []store.Build
	// Rows have the targets of one pattern together.
	Rows  []triggerRow
	Repos []cloudapi.Repository
	Grid  targetGrid
	// SelfHosted is set when the workspace has build hosts to choose.
	SelfHosted bool
	// Refused are the latest pushes that started no build.
	Refused []refusedPush
	// Form has what was typed into a refused form. Its ID is trigger or delete.
	Form formState
}

// triggerRow is what a push of a matching branch or tag builds. The triggers differ only in their target.
type triggerRow struct {
	store.BuildTrigger
	// Repository is empty for a repository that is paused or removed.
	Repository string
	Triggers   []store.BuildTrigger
}

// refusedPush is a push that started no build for one or more targets, for the same reason.
type refusedPush struct {
	store.RefusedPush
	Targets []store.RefusedPush
	// Fix leads to where the reason can be removed.
	Fix pageLink
}

// Icon is the symbol of the kind of ref.
func (p refusedPush) Icon() string { return commitHead{RefKind: p.RefKind}.Icon() }

// refusedPushes puts the targets together that a push did not start for the same reason, which are next to each other in the list.
func (s *Server) refusedPushes(pushes []store.RefusedPush, role store.Role) []refusedPush {
	rows := []refusedPush{}
	for _, p := range pushes {
		if last := len(rows) - 1; last >= 0 && rows[last].Repository == p.Repository && rows[last].RefKind == p.RefKind && rows[last].Ref == p.Ref &&
			rows[last].CommitSHA == p.CommitSHA && rows[last].AppDir == p.AppDir && rows[last].Code == p.Code && rows[last].Reason == p.Reason {
			rows[last].Targets = append(rows[last].Targets, p)
			continue
		}
		rows = append(rows, refusedPush{RefusedPush: p, Targets: []store.RefusedPush{p}, Fix: s.fixFor(refuse(p.Code, p.Reason), role)})
	}
	return rows
}

// OpensForm reports whether the form for a new trigger is what the person came for: the page has nothing else yet, or the form was refused.
func (v *triggersView) OpensForm() bool {
	return len(v.Rows) == 0 || v.Form.Refused != nil && v.Form.ID == "trigger"
}

// Icon is the symbol of the kind of ref.
func (t triggerRow) Icon() string { return commitHead{RefKind: t.RefKind}.Icon() }

// triggerRows puts the triggers of one pattern together. Rows and targets stay in the order in which they come first.
func triggerRows(triggers []store.BuildTrigger, repos []store.WorkspaceRepository) []triggerRow {
	rows := []triggerRow{}
	for _, t := range triggers {
		at := slices.IndexFunc(rows, func(r triggerRow) bool {
			return (r.StoreApp == "") == (t.StoreApp == "") && r.RepositoryGitHubID == t.RepositoryGitHubID && r.RefKind == t.RefKind && r.Pattern == t.Pattern && r.AppDir == t.AppDir &&
				r.Channel == t.Channel && r.Pool == t.Pool && r.SigningPolicy == t.SigningPolicy && r.UserID == t.UserID
		})
		if at < 0 {
			row := triggerRow{BuildTrigger: t}
			if known := slices.IndexFunc(repos, func(r store.WorkspaceRepository) bool { return r.GitHubID == t.RepositoryGitHubID }); known >= 0 {
				row.Repository = repos[known].FullName
			}
			at, rows = len(rows), append(rows, row)
		}
		rows[at].Triggers = append(rows[at].Triggers, t)
	}
	return rows
}

func (s *Server) handleTriggersPage(w http.ResponseWriter, r *http.Request) {
	user, workspace, ok := s.workspaceUser(w, r, store.RoleViewer)
	if !ok {
		return
	}
	s.renderTriggers(w, r, user, workspace, formState{})
}

// refuseOnTriggers shows a refused form of the page for triggers again.
func (s *Server) refuseOnTriggers(w http.ResponseWriter, r *http.Request, user store.User, workspace store.Membership, id, message string, err error) {
	if form, ok := s.refusedForm(r, "triggers", id, workspace.Role, err); ok {
		s.renderTriggers(w, r, user, workspace, form)
		return
	}
	s.buildFailure(w, r, message, err)
}

func (s *Server) renderTriggers(w http.ResponseWriter, r *http.Request, user store.User, workspace store.Membership, form formState) {
	ctx := r.Context()
	view := &triggersView{Publishing: s.cfg.Builds.PublishesIn(workspace.ID), Plan: plans.ForWorkspace(workspace.Workspace), Form: form}
	repos, err := s.buildRepositories(ctx, user.ID, workspace.ID)
	if err != nil {
		s.buildFailure(w, r, "Could not load your repositories.", err)
		return
	}
	view.Repos = apiAll(repos, apiRepository)
	if view.Grid, err = s.targetGrid(ctx, workspace, func(id string) bool { return form.Has("trigger", "target", id) }); err != nil {
		s.buildFailure(w, r, "Could not load the build hosts.", err)
		return
	}
	view.SelfHosted = slices.ContainsFunc(view.Grid.Targets(), func(t gridTarget) bool { return t.Own })
	triggers, err := s.store.BuildTriggers(ctx, workspace.ID)
	if err != nil {
		s.buildFailure(w, r, "Could not load your triggers.", err)
		return
	}
	name := "triggers"
	if r.URL.Path == "/releases" {
		name = "releases"
	}
	triggers = slices.DeleteFunc(triggers, func(t store.BuildTrigger) bool { return (t.StoreApp != "") != (name == "releases") })
	view.Rows = triggerRows(triggers, repos)
	if name == "releases" {
		view.Releases, err = s.store.BuildsByWorkspace(ctx, workspace.ID, store.BuildFilter{Releases: true, Limit: 30})
		if err != nil {
			s.buildFailure(w, r, "Could not load releases.", err)
			return
		}
	}
	refused, err := s.store.RefusedPushes(ctx, workspace.ID, maxRefusedPushes)
	if err != nil {
		s.buildFailure(w, r, "Could not load your triggers.", err)
		return
	}
	if name == "releases" {
		refused = slices.DeleteFunc(refused, func(p store.RefusedPush) bool {
			return !slices.ContainsFunc(triggers, func(t store.BuildTrigger) bool { return t.ID == p.TriggerID })
		})
	}
	view.Refused = s.refusedPushes(refused, workspace.Role)
	s.allowGitHubRedirect(w)
	s.render(w, r, name, pageData{
		Status: form.status(), User: &user, ActiveNav: name, CSRF: s.ensureCSRF(w, r), TriggersPage: view, BuildPause: s.buildPause(ctx),
	})
}

// handleDeleteTriggers deletes the triggers of a row together. Each has its id in the form. One that somebody else has deleted in the meantime does not keep the others.
func (s *Server) handleDeleteTriggers(w http.ResponseWriter, r *http.Request) {
	user, workspace, ok := s.workspaceUser(w, r, store.RoleViewer)
	if !ok {
		return
	}
	deleted, missing := false, error(nil)
	for _, id := range r.PostForm["id"] {
		err := s.deleteTrigger(r.Context(), user, workspace, id)
		var refused *cloudapi.Error
		switch {
		case err == nil:
			deleted = true
			continue
		case errors.As(err, &refused) && refused.Code == cloudapi.CodeNotFound:
			missing = err
			continue
		}
		s.refuseOnTriggers(w, r, user, workspace, "delete", "Could not delete the trigger.", err)
		return
	}
	if missing != nil && !deleted {
		s.refuseOnTriggers(w, r, user, workspace, "delete", "Could not delete the trigger.", missing)
		return
	}
	if r.PostFormValue("return") == "releases" {
		http.Redirect(w, r, "/releases", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/triggers", http.StatusSeeOther)
}
