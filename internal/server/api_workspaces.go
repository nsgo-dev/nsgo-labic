package server

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

func (s *Server) routeWorkspaceAPI(signedIn, accepted signedInRoute) {
	accepted("POST /invitations/{id}/accept", cloudapi.ScopeAccount, s.apiAcceptInvitation)
	signedIn("POST /invitations/{id}/decline", cloudapi.ScopeAccount, s.apiDeclineInvitation)
	signedIn("GET /workspaces/{w}", cloudapi.ScopeRead, s.inWorkspace(s.apiWorkspace))
	accepted("POST /workspaces/{w}/projects", cloudapi.ScopeRelease, s.inWorkspace(s.apiConnectProject))
	accepted("GET /workspaces/{w}/repositories", cloudapi.ScopeRead, s.inWorkspace(s.apiRepositories))
	accepted("GET /workspaces/{w}/targets", cloudapi.ScopeRead, s.inWorkspace(s.apiTargets))
	signedIn("GET /workspaces/{w}/members", cloudapi.ScopeRead, s.inWorkspace(s.apiMembers))
	signedIn("PATCH /workspaces/{w}/members/{id}", cloudapi.ScopeManage, s.inWorkspace(s.apiSetMemberRole))
	signedIn("DELETE /workspaces/{w}/members/{id}", cloudapi.ScopeManage, s.inWorkspace(s.apiRemoveMember))
	accepted("POST /workspaces/{w}/invitations", cloudapi.ScopeManage, s.inWorkspace(s.apiInvite))
	accepted("GET /workspaces/{w}/hosts", cloudapi.ScopeRead, s.inWorkspace(s.apiHosts))
	accepted("GET /workspaces/{w}/audit", cloudapi.ScopeRead, s.inWorkspace(s.apiAudit))
	accepted("PATCH /workspaces/{w}/signing", cloudapi.ScopeManage, s.inWorkspace(s.apiSetSigning))
}

// inWorkspace loads the workspace of a route. People who are not in it learn nothing about it.
func (s *Server) inWorkspace(h func(*http.Request, apiCaller, store.Membership) (any, error)) func(*http.Request, apiCaller) (any, error) {
	return func(r *http.Request, caller apiCaller) (any, error) {
		workspace, err := s.store.WorkspaceMember(r.Context(), idOf(r.PathValue("w")), caller.user.ID)
		if errors.Is(err, store.ErrNotFound) {
			return nil, refuse(cloudapi.CodeNotFound, "That workspace does not exist.")
		}
		if err != nil {
			return nil, err
		}
		return h(r, caller, workspace)
	}
}

// pageOf makes a list that has no further pages.
func pageOf[T any](items []T, err error) (any, error) {
	return cloudapi.Page[T]{Items: items}, err
}

func (s *Server) apiAcceptInvitation(r *http.Request, caller apiCaller) (any, error) {
	return s.acceptInvitation(r.Context(), caller.user, r.PathValue("id"))
}

func (s *Server) apiDeclineInvitation(r *http.Request, caller apiCaller) (any, error) {
	return struct{}{}, s.declineInvitation(r.Context(), caller.user, r.PathValue("id"))
}

func (s *Server) apiWorkspace(r *http.Request, caller apiCaller, workspace store.Membership) (any, error) {
	detail, err := s.workspaceDetail(r.Context(), workspace)
	detail.StorePublishing = s.cfg.Builds.PublishesIn(workspace.ID)
	detail.Rights.Build = detail.Rights.Build && caller.may(cloudapi.ScopeBuild)
	detail.Rights.Approve = detail.Rights.Approve && caller.may(cloudapi.ScopeApprove)
	detail.Rights.Manage = detail.Rights.Manage && caller.may(cloudapi.ScopeManage)
	return detail, err
}

func (s *Server) apiRepositories(r *http.Request, caller apiCaller, workspace store.Membership) (any, error) {
	repositories, err := s.buildRepositories(r.Context(), caller.user.ID, workspace.ID)
	items := apiAll(repositories, apiRepository)
	if err == nil && s.cfg.Builds.PublishesIn(workspace.ID) {
		triggers, e := s.store.BuildTriggers(r.Context(), workspace.ID)
		if e != nil {
			return nil, e
		}
		for i, repo := range repositories {
			for _, t := range triggers {
				if t.RepositoryGitHubID == repo.GitHubID && t.StoreApp != "" {
					items[i].StoreApps = append(items[i].StoreApps, cloudapi.StoreApp{Identifier: t.StoreApp, Target: t.Target, Directory: t.AppDir})
				}
			}
		}
	}
	return pageOf(items, err)
}

func (s *Server) apiTargets(r *http.Request, _ apiCaller, workspace store.Membership) (any, error) {
	return pageOf(s.buildTargets(r.Context(), workspace))
}

func (s *Server) apiMembers(r *http.Request, _ apiCaller, workspace store.Membership) (any, error) {
	return pageOf(s.workspaceMembers(r.Context(), workspace))
}

func (s *Server) apiSetMemberRole(r *http.Request, caller apiCaller, workspace store.Membership) (any, error) {
	in, err := readAPI[struct {
		Role cloudapi.Role `json:"role"`
	}](r)
	if err != nil {
		return nil, err
	}
	return s.setMemberRole(r.Context(), caller.user, workspace, r.PathValue("id"), in.Role)
}

func (s *Server) apiRemoveMember(r *http.Request, caller apiCaller, workspace store.Membership) (any, error) {
	return struct{}{}, s.removeMember(r.Context(), caller.user, workspace, r.PathValue("id"))
}

func (s *Server) apiInvite(r *http.Request, caller apiCaller, workspace store.Membership) (any, error) {
	in, err := readAPI[cloudapi.Invite](r)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	return s.invite(ctx, caller.user, workspace, in)
}

func (s *Server) apiHosts(r *http.Request, _ apiCaller, workspace store.Membership) (any, error) {
	return pageOf(s.workspaceHosts(r.Context(), workspace))
}

func (s *Server) apiAudit(r *http.Request, _ apiCaller, workspace store.Membership) (any, error) {
	limit, err := listLimit(r.URL.Query())
	if err != nil {
		return nil, err
	}
	return s.eventPage(r.Context(), workspace, r.URL.Query().Get("before"), limit)
}

func (s *Server) apiSetSigning(r *http.Request, caller apiCaller, workspace store.Membership) (any, error) {
	in, err := readAPI[cloudapi.Signing](r)
	if err != nil {
		return nil, err
	}
	return in, s.pauseSigning(r.Context(), caller.user, workspace, in.Paused)
}
