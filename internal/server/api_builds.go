package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

const (
	// apiStartTime limits a request that starts a build, inside the server's write timeout.
	apiStartTime = 20 * time.Second
	// sameKeyWait is how long a request waits for another one with its key. It ends before the client gives up.
	sameKeyWait = 10 * time.Second
	sameKeyPoll = 250 * time.Millisecond
)

var idempotencyKey = regexp.MustCompile(`^[!-~]{1,200}$`)

func (s *Server) routeBuildAPI(accepted signedInRoute) {
	accepted("GET /workspaces/{w}/builds", cloudapi.ScopeRead, s.inWorkspace(s.apiBuilds))
	accepted("POST /workspaces/{w}/builds", cloudapi.ScopeBuild, s.inWorkspace(s.apiStartBuild))
	accepted("POST /workspaces/{w}/builds/batch", cloudapi.ScopeBuild, s.inWorkspace(s.apiStartBuilds))
	accepted("GET /builds/{id}", cloudapi.ScopeRead, s.apiShowBuild)
	accepted("POST /builds/{id}/cancel", cloudapi.ScopeBuild, s.apiCancelBuild)
	accepted("POST /builds/{id}/approve", cloudapi.ScopeApprove, s.apiDecideBuild(true))
	accepted("POST /builds/{id}/reject", cloudapi.ScopeApprove, s.apiDecideBuild(false))
	accepted("POST /builds/{id}/retry", cloudapi.ScopeBuild, s.apiRetryBuild)
	accepted("GET /builds/{id}/logs", cloudapi.ScopeRead, s.apiBuildLog)
	accepted("POST /builds/{id}/packages/{p}/link", cloudapi.ScopeRead, s.apiPackageLink)
}

// listLimit reads the length of a page.
func listLimit(q url.Values) (int, error) {
	value := q.Get("limit")
	if value == "" {
		return defaultListLimit, nil
	}
	limit, err := strconv.Atoi(value)
	if err != nil || limit < 1 || limit > maxListLimit {
		return 0, refuseField(cloudapi.CodeInvalidField, "limit", "That is no length of a page.")
	}
	return limit, nil
}

// buildStatuses are the states a list can be filtered by.
var buildStatuses = []cloudapi.BuildStatus{
	cloudapi.BuildAwaitingApproval, cloudapi.BuildQueued, cloudapi.BuildLaunching, cloudapi.BuildRunning,
	cloudapi.BuildSucceeded, cloudapi.BuildFailed, cloudapi.BuildCancelled, cloudapi.BuildError,
}

func (s *Server) apiBuilds(r *http.Request, caller apiCaller, workspace store.Membership) (any, error) {
	q := r.URL.Query()
	limit, err := listLimit(q)
	if err != nil {
		return nil, err
	}
	filter := cloudapi.BuildFilter{Releases: q.Get("releases") == "true", RepositoryID: q.Get("repository"), Target: q.Get("target"), Mine: q.Get("mine") == "true", Before: q.Get("before"), Limit: limit}
	for _, status := range q["status"] {
		if slices.Contains(buildStatuses, cloudapi.BuildStatus(status)) {
			filter.Status = append(filter.Status, cloudapi.BuildStatus(status))
		}
	}
	// No build has a state or a target that the server does not know.
	if _, known := lookupTarget(filter.Target); filter.Target != "" && !known || len(q["status"]) > 0 && len(filter.Status) == 0 {
		return cloudapi.Page[cloudapi.Build]{Items: []cloudapi.Build{}}, nil
	}
	return s.listBuilds(r.Context(), caller.user, workspace, filter)
}

// callerDetail is a build as the API shows it: with what this token may do, why it waits and why it failed.
func (s *Server) callerDetail(ctx context.Context, caller apiCaller, build store.Build, role store.Role) (cloudapi.BuildDetail, error) {
	detail, err := s.buildDetail(ctx, build, role)
	if err != nil {
		return detail, err
	}
	if !caller.may(cloudapi.ScopeBuild) {
		detail.Rights.Cancel, detail.Rights.Retry = false, false
	}
	detail.Rights.Approve = detail.Rights.Approve && caller.may(cloudapi.ScopeApprove)
	switch build.Status {
	case store.BuildQueued:
		detail.Reason, err = s.waitReason(ctx, build)
	case store.BuildFailed:
		var lines []store.BuildLogLine
		lines, err = s.store.BuildFailureLines(ctx, build.ID)
		detail.FailureExcerpt = apiAll(lines, apiLogLine)
	}
	return detail, err
}

func (s *Server) apiShowBuild(r *http.Request, caller apiCaller) (any, error) {
	build, role, err := s.memberBuild(r.Context(), caller.user, r.PathValue("id"), store.RoleViewer)
	if err != nil {
		return nil, err
	}
	return s.callerDetail(r.Context(), caller, build, role)
}

func (s *Server) apiCancelBuild(r *http.Request, caller apiCaller) (any, error) {
	return s.cancelBuild(r.Context(), caller.user, r.PathValue("id"))
}

func (s *Server) apiStartBuild(r *http.Request, caller apiCaller, workspace store.Membership) (any, error) {
	in, err := readAPI[cloudapi.StartBuild](r)
	if err != nil {
		return nil, err
	}
	return s.startOnce(r, caller, in, func(ctx context.Context, request int64) ([]store.Build, error) {
		build, err := newBuild(workspace, in)
		if err != nil {
			return nil, err
		}
		build.APIRequestID = request
		return s.startMemberBuilds(ctx, caller.user, workspace, idOf(in.RepositoryID), []store.Build{build})
	}, s.startedBuild)
}

// apiStartBuilds starts a build for each target, or none. A repeat with the same key gets the same builds.
func (s *Server) apiStartBuilds(r *http.Request, caller apiCaller, workspace store.Membership) (any, error) {
	in, err := readAPI[cloudapi.StartBuilds](r)
	if err != nil {
		return nil, err
	}
	return s.startOnce(r, caller, in, func(ctx context.Context, request int64) ([]store.Build, error) {
		builds, err := newBuilds(workspace, in)
		if err != nil {
			return nil, err
		}
		builds[0].APIRequestID = request
		return s.startMemberBuilds(ctx, caller.user, workspace, idOf(in.RepositoryID), builds)
	}, s.startedBuilds)
}

func (s *Server) apiRetryBuild(r *http.Request, caller apiCaller) (any, error) {
	if _, _, err := s.memberBuild(r.Context(), caller.user, r.PathValue("id"), store.RoleViewer); err != nil {
		return nil, err
	}
	in, err := readAPI[cloudapi.RetryBuild](r)
	if err != nil {
		return nil, err
	}
	return s.startOnce(r, caller, in, func(ctx context.Context, request int64) ([]store.Build, error) {
		workspace, repository, build, err := s.repeatedBuild(ctx, caller.user, r.PathValue("id"), in)
		if err != nil {
			return nil, err
		}
		build.APIRequestID = request
		return s.startMemberBuilds(ctx, caller.user, workspace, repository, []store.Build{build})
	}, s.startedBuild)
}

// startOnce starts builds for a new idempotency key and answers with the same builds for a repeated one. The database holds the key, so of two servers that get it at the same moment one starts builds. A refused request frees its key.
func (s *Server) startOnce(r *http.Request, caller apiCaller, in any, start func(ctx context.Context, request int64) ([]store.Build, error), answer func(ctx context.Context, caller apiCaller, ids []int64) (any, error)) (any, error) {
	key := r.Header.Get(cloudapi.IdempotencyHeader)
	if !idempotencyKey.MatchString(key) {
		return nil, refuseField(cloudapi.CodeInvalidField, cloudapi.IdempotencyHeader, "Send a key of up to 200 printable characters.")
	}
	body, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256([]byte(r.URL.Path + "\n" + string(body)))
	ctx, cancel := context.WithTimeout(r.Context(), apiStartTime)
	defer cancel()
	asked := store.APIRequest{UserID: caller.user.ID, Key: key, Hash: hex.EncodeToString(sum[:])}
	for waited := time.Duration(0); ; waited += sameKeyPoll {
		asked.CreatedAt = s.now()
		request, isNew, err := s.store.HoldAPIRequest(ctx, asked)
		switch {
		case err != nil:
			return nil, err
		case isNew:
			started, err := start(ctx, request.ID)
			if err != nil {
				// It keeps the key when the build was created and only the answer failed.
				if err := s.store.ReleaseAPIRequest(context.WithoutCancel(ctx), request.ID); err != nil {
					slog.WarnContext(ctx, "free an idempotency key failed", "error", err)
				}
				return nil, err
			}
			ids := []int64{}
			for _, build := range started {
				ids = append(ids, build.ID)
			}
			return answer(ctx, caller, ids)
		case request.Hash != asked.Hash:
			return nil, refuse(cloudapi.CodeIdempotencyConflict, "That key belongs to another request.")
		case request.BuildID != 0:
			return answer(ctx, caller, request.BuildIDs)
		case waited >= sameKeyWait || s.stopping.Load():
			busy := refuse(cloudapi.CodeInternal, "The first request with that key still runs.")
			busy.Status, busy.RetryAfter = http.StatusServiceUnavailable, time.Second
			return nil, busy
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(sameKeyPoll):
		}
	}
}

func (s *Server) startedBuilds(ctx context.Context, caller apiCaller, ids []int64) (any, error) {
	started := cloudapi.Page[cloudapi.Build]{Items: []cloudapi.Build{}}
	for _, id := range ids {
		build, _, err := s.memberBuild(ctx, caller.user, apiID(id), store.RoleViewer)
		if err != nil {
			return nil, err
		}
		started.Items = append(started.Items, apiBuild(build))
	}
	return apiCreated{started}, nil
}

func (s *Server) startedBuild(ctx context.Context, caller apiCaller, ids []int64) (any, error) {
	build, role, err := s.memberBuild(ctx, caller.user, apiID(ids[0]), store.RoleViewer)
	if err != nil {
		return nil, err
	}
	detail, err := s.callerDetail(ctx, caller, build, role)
	return apiCreated{detail}, err
}

func (s *Server) apiPackageLink(r *http.Request, caller apiCaller) (any, error) {
	in, err := readAPI[struct {
		Purpose cloudapi.LinkPurpose `json:"purpose"`
	}](r)
	if err != nil {
		return nil, err
	}
	if in.Purpose != cloudapi.LinkDownload && in.Purpose != cloudapi.LinkInstall {
		return nil, refuseField(cloudapi.CodeInvalidField, "purpose", "A link is for download or install.")
	}
	return s.packageLink(r.Context(), caller.user, r.PathValue("id"), r.PathValue("p"))
}
