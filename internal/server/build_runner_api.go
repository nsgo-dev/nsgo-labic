package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/buildrunner"
	"github.com/nsgo-dev/nsgo-labic/internal/githubclient"
	"github.com/nsgo-dev/nsgo-labic/internal/logging"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

var (
	errBuildNotRunning = refuse(cloudapi.CodeUnauthenticated, "the build is not running")
	errLaunchToken     = refuse(cloudapi.CodeUnauthenticated, "launch token is not valid")
)

// maxSentBytes is more than a machine can send at full speed until its time limit.
const maxSentBytes = 1 << 40

func refuseRunner(w http.ResponseWriter, refused *cloudapi.Error) {
	writeJSON(w, refused.Status, cloudapi.ErrorBody{Error: refused})
}

// runnerFailure answers a request that may work later.
func (s *Server) runnerFailure(w http.ResponseWriter, r *http.Request, buildID int64, action string, err error) {
	slog.ErrorContext(r.Context(), "runner request failed", "build", buildID, "action", action, "error", err)
	refuseRunner(w, refuse(cloudapi.CodeInternal, "NSGo Cloud could not "+action))
}

func bearerHash(r *http.Request) string {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || token == "" {
		return ""
	}
	return hashToken(token)
}

func decodeRunnerJSON(w http.ResponseWriter, r *http.Request, limit int64, into any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit)).Decode(into); err != nil {
		refuseRunner(w, refuse(cloudapi.CodeInvalidField, "invalid request body"))
		return false
	}
	return true
}

// sessionBuild authenticates a runner. A build that ended answers 401, which
// tells the runner to stop.
func (s *Server) sessionBuild(w http.ResponseWriter, r *http.Request) (store.Build, bool) {
	hash := bearerHash(r)
	if hash == "" {
		refuseRunner(w, refuse(cloudapi.CodeUnauthenticated, "session token required"))
		return store.Build{}, false
	}
	build, err := s.store.TouchBuild(r.Context(), hash, s.now())
	if errors.Is(err, store.ErrNotFound) {
		refuseRunner(w, errBuildNotRunning)
		return store.Build{}, false
	}
	if err != nil {
		s.runnerFailure(w, r, 0, "load the build of a session", err)
		return store.Build{}, false
	}
	logging.NoteBuild(r.Context(), build.ID)
	return build, true
}

// readClaim returns the hashes of the launch token and of the session token that the runner made up.
func readClaim(w http.ResponseWriter, r *http.Request) (launch, session string, ok bool) {
	launch = bearerHash(r)
	if launch == "" {
		refuseRunner(w, refuse(cloudapi.CodeUnauthenticated, "launch token required"))
		return "", "", false
	}
	var claim buildrunner.Claim
	if !decodeRunnerJSON(w, r, 4<<10, &claim) {
		return "", "", false
	}
	if claim.Protocol != buildrunner.Protocol {
		slog.ErrorContext(r.Context(), "a build machine speaks another protocol: use a runner image of the same release as the control plane", "machine", claim.Protocol, "control plane", buildrunner.Protocol)
		refuseRunner(w, refuse(cloudapi.CodeClientOutdated, fmt.Sprintf("this machine speaks protocol %d of the runner API and the control plane %d: use a build machine image of the same release", claim.Protocol, buildrunner.Protocol)))
		return "", "", false
	}
	if len(claim.SessionToken) < 32 {
		refuseRunner(w, refuseField(cloudapi.CodeInvalidField, "session_token", "the session token is too short"))
		return "", "", false
	}
	return launch, hashToken(claim.SessionToken), true
}

// handleBuildClaim gives a build to the first runner with its launch token. The build stays launching, so the runner can ask again when the answer is lost or the build cannot be prepared yet.
func (s *Server) handleBuildClaim(w http.ResponseWriter, r *http.Request) {
	launch, session, ok := readClaim(w, r)
	if !ok {
		return
	}
	build, err := s.store.OfferBuild(r.Context(), launch, session)
	if errors.Is(err, store.ErrNotFound) {
		refuseRunner(w, errLaunchToken)
		return
	}
	if err != nil {
		s.runnerFailure(w, r, 0, "offer a build", err)
		return
	}
	logging.NoteBuild(r.Context(), build.ID)
	spec, used, err := s.buildSpec(r.Context(), build)
	if errors.Is(err, githubclient.ErrGone) {
		slog.ErrorContext(r.Context(), "prepare build failed", "build", build.ID, "error", err)
		s.endBuild(context.WithoutCancel(r.Context()), build.ID, store.BuildError, "GitHub no longer gives access to the repository. No credits were charged.")
		refuseRunner(w, refuse(cloudapi.CodeNotFound, "GitHub no longer gives access to the repository"))
		return
	}
	if errors.Is(err, errAwaitsApproval) {
		// The credentials or the switch of the repository came after the build was created.
		if err := s.awaitApproval(r.Context(), build); err != nil {
			s.runnerFailure(w, r, build.ID, "make the build wait for an approval", err)
			return
		}
		refuseRunner(w, errLaunchToken)
		return
	}
	var unsigned *cloudapi.Error
	if errors.As(err, &unsigned) {
		// The credentials or the plan changed while the build waited.
		s.endBuild(context.WithoutCancel(r.Context()), build.ID, store.BuildError, unsigned.Message+" No credits were charged.")
		refuseRunner(w, unsigned)
		return
	}
	if err != nil {
		slog.ErrorContext(r.Context(), "prepare build failed", "build", build.ID, "error", err)
		refuseRunner(w, &cloudapi.Error{Code: cloudapi.CodeInternal, Message: "the build could not be prepared yet", Status: http.StatusServiceUnavailable})
		return
	}
	if len(used) > 0 {
		held, err := s.holdSigningBuild(r.Context(), build)
		if err != nil {
			s.runnerFailure(w, r, build.ID, "check whether the build may sign", err)
			return
		}
		if held {
			refuseRunner(w, errLaunchToken)
			return
		}
	}
	for _, label := range used {
		s.auditWorkspace(r.Context(), build.WorkspaceID, platformActor, "build_secret_used", buildSubject(build.ID)+" "+label)
	}
	for _, name := range spec.Repositories {
		s.auditWorkspace(r.Context(), build.WorkspaceID, platformActor, "source_repository_used", buildSubject(build.ID)+" "+name)
	}
	writeJSON(w, http.StatusOK, spec)
}

// handleBuildStart ends the use of the launch token, which the code of the build can read, before that code runs.
func (s *Server) handleBuildStart(w http.ResponseWriter, r *http.Request) {
	launch, session, ok := readClaim(w, r)
	if !ok {
		return
	}
	build, err := s.store.ClaimBuild(r.Context(), launch, session, s.now())
	if err == nil {
		logging.NoteBuild(r.Context(), build.ID)
		s.auditWorkspace(r.Context(), build.WorkspaceID, platformActor, "build_claimed", buildSubject(build.ID))
	} else if errors.Is(err, store.ErrNotFound) {
		// The build of this session runs already when only the answer was lost.
		_, err = s.store.TouchBuild(r.Context(), session, s.now())
	}
	switch {
	case errors.Is(err, store.ErrNotFound):
		refuseRunner(w, errLaunchToken)
	case err != nil:
		s.runnerFailure(w, r, build.ID, "start a build", err)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

// buildSpec also returns the names of the credentials in it. The error is a cloudapi.Error for a build that has to be signed and cannot be, and errAwaitsApproval for one that nobody approved.
func (s *Server) buildSpec(ctx context.Context, build store.Build) (spec buildrunner.Spec, used []string, err error) {
	spec = buildrunner.Spec{
		Protocol: buildrunner.Protocol, BuildID: build.ID, GitHubAPI: s.cfg.GitHub.APIBaseURL,
		GitHub: strings.TrimSuffix(strings.TrimRight(s.cfg.GitHub.OAuthBaseURL, "/"), "/login/oauth"), Repository: build.Repository, CommitSHA: build.CommitSHA,
		AppDir: build.AppDir, Target: build.Target, Channel: build.Channel, MaxMinutes: build.MaxMinutes,
	}
	// The plan is read again: a downgrade after queueing stops secret use.
	plan, err := s.workspacePlan(ctx, build.WorkspaceID)
	if err != nil {
		return spec, nil, err
	}
	signs, err := s.planSigning(ctx, build, plan)
	if err != nil {
		return spec, nil, err
	}
	waits, err := s.needsApproval(ctx, build, signs)
	if err != nil {
		return spec, nil, err
	}
	if waits {
		return spec, nil, errAwaitsApproval
	}
	if err := s.store.SetBuildSigning(ctx, build.ID, signs.state, signs.signedWith()); err != nil {
		return spec, nil, err
	}
	if refused := signs.refusal(build); refused != nil {
		return spec, nil, refused
	}
	if used, err = s.addSigning(ctx, signs, &spec); err != nil {
		return spec, nil, err
	}
	repositories, err := s.addSources(ctx, build, plan, &spec)
	if err != nil {
		return spec, nil, err
	}
	spec.SourceToken, err = s.github.SourceToken(ctx, build.InstallationGitHubID, append([]int64{build.RepositoryGitHubID}, repositories...)...)
	return spec, used, err
}

func (s *Server) handleBuildLogs(w http.ResponseWriter, r *http.Request) {
	build, ok := s.sessionBuild(w, r)
	if !ok {
		return
	}
	var req buildrunner.Logs
	if !decodeRunnerJSON(w, r, buildrunner.MaxLogBytes, &req) {
		return
	}
	if len(req.Lines) > buildrunner.MaxLogLines {
		refuseRunner(w, refuseField(cloudapi.CodeInvalidField, "lines", "too many lines"))
		return
	}
	if len(req.Lines) > 0 {
		lines := make([]string, 0, len(req.Lines))
		for _, line := range req.Lines {
			lines = append(lines, redactLogLine(strings.ReplaceAll(line, "\x00", "")))
		}
		if err := s.store.AppendBuildLogs(r.Context(), build.ID, lines, maxBuildLogLines); err != nil {
			s.runnerFailure(w, r, build.ID, "store the log", err)
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleBuildFinish(w http.ResponseWriter, r *http.Request) {
	build, ok := s.sessionBuild(w, r)
	if !ok {
		return
	}
	var req buildrunner.Finish
	if !decodeRunnerJSON(w, r, 16<<10, &req) {
		return
	}
	status, reason := store.BuildSucceeded, ""
	if !req.Succeeded {
		status = store.BuildFailed
		reason = sanitizeLogLine(strings.ReplaceAll(req.Reason, "\x00", ""))
	}
	ctx := context.WithoutCancel(r.Context())
	if status == store.BuildFailed {
		s.markFailure(ctx, build.ID)
	}
	// The number is the runner's word, and only reports show it.
	if req.SentBytes > 0 && req.SentBytes <= maxSentBytes {
		if err := s.store.SetBuildSent(ctx, build.ID, req.SentBytes); err != nil {
			slog.ErrorContext(r.Context(), "record what a machine sent failed", "build", build.ID, "error", err)
		}
	}
	ended, changed, err := s.store.FinishBuild(ctx, build.ID, status, reason, s.now())
	if err != nil {
		s.runnerFailure(w, r, build.ID, "save the result", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
	if !changed {
		return
	}
	// The answer goes out before the caller's machine is destroyed.
	_ = http.NewResponseController(w).Flush()
	s.inBackground(ctx, func(ctx context.Context) error {
		s.afterBuild(ctx, ended)
		return nil
	})
}
