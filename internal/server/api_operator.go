package server

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

// maxReason is how many characters a text for customers may have.
const maxReason = 500

// operatorActor is what customers see in their audit log. The operator's own log names the person.
const operatorActor = "operator"

func (s *Server) routeOperatorAPI(signedIn signedInRoute) {
	operator := func(pattern string, h func(*http.Request, apiCaller) (any, error)) {
		signedIn(pattern, cloudapi.ScopeOperator, func(r *http.Request, caller apiCaller) (any, error) {
			// The list can have become shorter since the sign-in.
			if !s.isOperator(caller.user) {
				return nil, refuse(cloudapi.CodeNotFound, "This server has no such route.")
			}
			return h(r, caller)
		})
	}
	operator("GET /operator/health", func(r *http.Request, _ apiCaller) (any, error) { return s.operatorHealth(r.Context()) })
	operator("GET /operator/queue", func(r *http.Request, _ apiCaller) (any, error) { return s.operatorQueue(r.Context()) })
	operator("GET /operator/hosts", func(r *http.Request, _ apiCaller) (any, error) { return pageOf(s.buildHosts(r.Context(), 0)) })
	operator("GET /operator/activity", func(r *http.Request, _ apiCaller) (any, error) {
		minutes, err := s.store.BuildMinutesSince(r.Context(), buildPeriodStart(s.now()))
		return cloudapi.OperatorActivity{Minutes: minutes}, err
	})
	operator("POST /operator/workspaces/{w}/suspend", s.apiSuspendWorkspace)
	operator("POST /operator/workspaces/{w}/resume", s.apiResumeWorkspace)
	operator("PUT /operator/launches", s.apiSetLaunches)
}

// isOperator reports whether the settings of the deployment name the person.
func (s *Server) isOperator(user store.User) bool {
	return slices.Contains(s.cfg.Builds.Operators, user.GitHubID)
}

func (s *Server) operatorHealth(ctx context.Context) (cloudapi.OperatorHealth, error) {
	health := cloudapi.OperatorHealth{Database: s.store.Ping(ctx) == nil, LaunchFailures: int64(s.machines.failures(buildLaunches))}
	if !health.Database {
		return health, nil
	}
	pause, err := s.store.BuildPause(ctx)
	health.LaunchesStopped = pause.Reason != ""
	return health, err
}

func (s *Server) operatorQueue(ctx context.Context) (cloudapi.OperatorQueue, error) {
	open, err := s.store.OpenBuilds(ctx)
	queue := cloudapi.OperatorQueue{}
	for _, build := range open {
		if build.Status == store.BuildQueued {
			if since := build.QueuedSince(); queue.OldestWaitSince == nil || since.Before(*queue.OldestWaitSince) {
				queue.OldestWaitSince = apiTime(&since)
			}
			queue.Waiting++
		}
	}
	return queue, err
}

// readReason reads a text for customers. The database cannot keep every character that JSON can.
func readReason(text string) (string, error) {
	text = strings.TrimSpace(text)
	if text == "" || utf8.RuneCountInString(text) > maxReason || strings.ContainsRune(text, 0) {
		return "", refuseField(cloudapi.CodeInvalidField, "reason", "Write what the customers see, in up to 500 characters.")
	}
	return text, nil
}

type reasonBody struct {
	Reason string `json:"reason"`
}

// apiSuspendWorkspace stops the builds of a workspace. Maintenance ends the open ones within a minute.
func (s *Server) apiSuspendWorkspace(r *http.Request, caller apiCaller) (any, error) {
	in, err := readAPI[reasonBody](r)
	if err != nil {
		return nil, err
	}
	reason, err := readReason(in.Reason)
	if err != nil {
		return nil, err
	}
	return struct{}{}, s.suspendWorkspace(r, caller, "workspace_suspended", reason, reason)
}

// apiResumeWorkspace allows the builds again. The reason goes only into the audit log.
func (s *Server) apiResumeWorkspace(r *http.Request, caller apiCaller) (any, error) {
	in, err := readAPI[reasonBody](r)
	if err != nil {
		return nil, err
	}
	reason := ""
	if in.Reason != "" {
		if reason, err = readReason(in.Reason); err != nil {
			return nil, err
		}
	}
	return struct{}{}, s.suspendWorkspace(r, caller, "workspace_resumed", "", reason)
}

func (s *Server) suspendWorkspace(r *http.Request, caller apiCaller, action, suspended, reason string) error {
	ctx, id := r.Context(), idOf(r.PathValue("w"))
	err := s.store.SuspendWorkspace(ctx, id, suspended)
	if errors.Is(err, store.ErrNotFound) {
		return refuse(cloudapi.CodeNotFound, "That workspace does not exist.")
	}
	if err != nil {
		return err
	}
	s.scheduleBuilds()
	s.auditWorkspace(ctx, id, operatorActor, action, reason)
	s.auditUser(ctx, caller.user, action, "workspace:"+apiID(id))
	return nil
}

// apiSetLaunches stops the launch of machines for everyone, or lets the queued builds start again. Builds with a machine go on.
func (s *Server) apiSetLaunches(r *http.Request, caller apiCaller) (any, error) {
	in, err := readAPI[cloudapi.Launches](r)
	if err != nil {
		return nil, err
	}
	reason, action := "", "launches_resumed"
	if in.Stopped {
		action = "launches_stopped"
		if reason, err = readReason(in.Reason); err != nil {
			return nil, err
		}
	}
	if err := s.store.SetBuildPause(r.Context(), reason, s.now()); err != nil {
		return nil, err
	}
	s.scheduleBuilds()
	s.auditUser(r.Context(), caller.user, action, reason)
	return struct{}{}, nil
}
