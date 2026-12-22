package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/buildhost"
	"github.com/nsgo-dev/nsgo-labic/internal/plans"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

const (
	channelStore = "store"
	// hostOnline is how recently a host must have called to count as online.
	hostOnline        = time.Minute
	maxWorkspaceHosts = 50
	maxHostSlots      = 64
)

type buildTarget struct {
	ID    string
	Label string
	// OS is the system of the machine that can build the target.
	OS string
	// Store reports whether nsgo makes an app store package for the target.
	Store bool
}

// allBuildTargets are the nsgo targets a hosted build can deliver. Left out are
// simulator bundles, which have no package, android_x64, which only emulators
// and a few laptops use and which needs an NDK, the experimental HarmonyOS
// target, and mini programs, whose size limits few apps fit.
var allBuildTargets = []buildTarget{
	{"linux_x64", "Linux x64", store.OSLinux, true},
	{"linux_arm64", "Linux ARM64", store.OSLinux, true},
	{"windows_x64", "Windows x64", store.OSLinux, true},
	{"windows_arm64", "Windows ARM64", store.OSLinux, true},
	{"android_arm64", "Android ARM64", store.OSLinux, true},
	{"web", "Web", store.OSLinux, false},
	{"macos_universal", "macOS universal", store.OSMacOS, true},
	{"macos_arm64", "macOS Apple silicon", store.OSMacOS, true},
	{"macos_x64", "macOS Intel", store.OSMacOS, true},
	{"ios", "iOS", store.OSMacOS, true},
	{"tvos", "tvOS", store.OSMacOS, true},
	{"watchos", "watchOS", store.OSMacOS, true},
}

func lookupTarget(id string) (buildTarget, bool) {
	at := slices.IndexFunc(allBuildTargets, func(t buildTarget) bool { return t.ID == id })
	if at < 0 {
		return buildTarget{}, false
	}
	return allBuildTargets[at], true
}

// offeredTargets returns the systems that the platform and the workspace's own
// hosts can build on. A host counts while it is registered: builds wait for a
// host that is offline for a moment.
func (s *Server) offeredTargets(ctx context.Context, workspaceID int64, plan plans.Plan) (platform, own map[string]bool, err error) {
	platform, own = map[string]bool{store.OSLinux: s.launcher != nil}, map[string]bool{}
	hosts, err := s.store.BuildHosts(ctx, 0)
	if err != nil {
		return nil, nil, err
	}
	for _, host := range hosts {
		platform[host.OS] = host.OS != store.OSMacOS || plan.Apple
	}
	if plan.SelfHosted {
		if hosts, err = s.store.BuildHosts(ctx, workspaceID); err != nil {
			return nil, nil, err
		}
		for _, host := range hosts {
			own[host.OS] = true
		}
	}
	return platform, own, nil
}

// handleBuildHostSync is a host's only call: it reports the machines it runs and
// gets machines to start and to stop. Hosts ask for work, so they need no open
// port and no credentials of the platform.
func (s *Server) handleBuildHostSync(w http.ResponseWriter, r *http.Request) {
	hash := bearerHash(r)
	if hash == "" {
		writeJSONError(w, http.StatusUnauthorized, "host token required")
		return
	}
	var req buildhost.SyncRequest
	if !decodeRunnerJSON(w, r, 256<<10, &req) {
		return
	}
	if req.Slots < 0 || req.Slots > maxHostSlots || len(req.Version) > 100 || len(req.Running) > 2*maxHostSlots {
		writeJSONError(w, http.StatusBadRequest, "invalid host report")
		return
	}
	ctx := r.Context()
	host, err := s.store.TouchBuildHost(ctx, hash, req.Slots, req.Version, s.now())
	if errors.Is(err, store.ErrNotFound) {
		writeJSONError(w, http.StatusUnauthorized, "host token is not valid")
		return
	}
	if err != nil {
		slog.Error("record build host failed", "error", err)
		writeJSONError(w, http.StatusInternalServerError, "could not load the host")
		return
	}
	resp, err := s.syncBuildHost(ctx, host, req)
	if err != nil {
		slog.Error("sync build host failed", "host", host.ID, "error", err)
		writeJSONError(w, http.StatusInternalServerError, "could not sync the host")
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) syncBuildHost(ctx context.Context, host store.BuildHost, req buildhost.SyncRequest) (buildhost.SyncResponse, error) {
	resp := buildhost.SyncResponse{Launch: []buildhost.Machine{}, Stop: []string{}}
	builds, err := s.store.HostBuilds(ctx, host.ID)
	if err != nil {
		return resp, err
	}
	open := map[string]bool{}
	busy := len(req.Running)
	for _, build := range builds {
		running := slices.Contains(req.Running, build.RunnerID)
		// A machine that ended without claiming its build will never run it.
		// A claimed build is left alone: its result may still be on the way.
		if !running && build.Status == store.BuildLaunching && slices.Contains(req.Ended, build.RunnerID) {
			s.endBuild(ctx, build.ID, store.BuildError, "The build machine could not be started. This build was not charged.")
			build.Status = store.BuildError
		}
		switch {
		case !build.Status.Terminal():
			open[build.RunnerID] = true
			if !running {
				busy++
			}
		case !running:
			if err := s.store.MarkBuildReleased(ctx, build.ID); err != nil {
				return resp, err
			}
		}
	}
	for _, id := range req.Running {
		if !open[id] {
			resp.Stop = append(resp.Stop, id)
		}
	}
	if busy >= req.Slots {
		return resp, nil
	}
	workspaces, err := s.store.WaitingWorkspaces(ctx, host)
	if err != nil {
		return resp, err
	}
	url := s.cfg.Builds.RunnerURL
	if host.WorkspaceID != 0 {
		url = s.cfg.BaseURL
	}
	// Workspaces take turns, so one long queue does not hold up the others.
	for busy < req.Slots && len(workspaces) > 0 {
		id := workspaces[0]
		workspaces = workspaces[1:]
		plan, err := s.workspacePlan(ctx, id)
		if err != nil {
			return resp, err
		}
		if host.WorkspaceID != 0 && !plan.SelfHosted {
			continue
		}
		token, err := randomToken()
		if err != nil {
			return resp, err
		}
		build, err := s.store.LaunchHostBuild(ctx, id, host, store.Launch{
			WorkspaceMax: plan.Concurrency, PlatformMax: s.machinesFor(plan), TokenHash: hashToken(token), RunnerSuffix: randomSuffix(4),
		}, s.now())
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return resp, err
		}
		resp.Launch = append(resp.Launch, buildhost.Machine{ID: build.RunnerID, URL: url, LaunchToken: token, MaxMinutes: build.MaxMinutes})
		busy++
		workspaces = append(workspaces, id)
	}
	return resp, nil
}

type hostView struct {
	store.BuildHost
	Online bool
}

func (s *Server) workspaceHosts(ctx context.Context, workspaceID int64) ([]hostView, error) {
	hosts, err := s.store.BuildHosts(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	out := []hostView{}
	for _, host := range hosts {
		out = append(out, hostView{BuildHost: host, Online: host.LastSeenAt != nil && s.now().Sub(*host.LastSeenAt) < hostOnline})
	}
	return out, nil
}

// NewBuildHostToken returns a host's token and the hash that is stored.
func NewBuildHostToken() (token, hash string, err error) {
	token, err = randomToken()
	return token, hashToken(token), err
}

func (s *Server) handleCreateBuildHost(w http.ResponseWriter, r *http.Request) {
	user, workspace, ok := s.workspaceUser(w, r, store.RoleAdmin)
	if !ok {
		return
	}
	if !plans.ForWorkspace(workspace.Workspace).SelfHosted {
		s.fail(w, r, http.StatusPaymentRequired, "Your own build hosts need the Enterprise plan.")
		return
	}
	name, system := strings.TrimSpace(r.PostFormValue("name")), r.PostFormValue("os")
	if !workspaceNamePattern.MatchString(name) || (system != store.OSLinux && system != store.OSMacOS) {
		s.fail(w, r, http.StatusBadRequest, "Enter a name and choose a system.")
		return
	}
	hosts, err := s.store.BuildHosts(r.Context(), workspace.ID)
	if err != nil {
		s.buildFailure(w, r, "Could not load the build hosts.", err)
		return
	}
	if len(hosts) >= maxWorkspaceHosts {
		s.fail(w, r, http.StatusConflict, "This workspace has the most build hosts allowed.")
		return
	}
	token, hash, err := NewBuildHostToken()
	if err == nil {
		_, err = s.store.CreateBuildHost(r.Context(), store.BuildHost{WorkspaceID: workspace.ID, Name: name, OS: system}, hash, s.now())
	}
	if err != nil {
		s.buildFailure(w, r, "Could not add the build host.", err)
		return
	}
	s.auditWorkspace(r.Context(), workspace.ID, user.Login, "build_host_added", name)
	s.renderWorkspace(w, r, user, workspace, token)
}

func (s *Server) handleRevokeBuildHost(w http.ResponseWriter, r *http.Request) {
	user, workspace, ok := s.workspaceUser(w, r, store.RoleAdmin)
	if !ok {
		return
	}
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	host, err := s.store.RevokeBuildHost(r.Context(), workspace.ID, id, s.now())
	if errors.Is(err, store.ErrNotFound) {
		s.fail(w, r, http.StatusNotFound, "That build host does not exist.")
		return
	}
	if err != nil {
		s.buildFailure(w, r, "Could not revoke the build host.", err)
		return
	}
	if err := s.endRevokedHostBuilds(r.Context()); err != nil {
		s.buildFailure(w, r, "Could not end the builds of the host.", err)
		return
	}
	s.auditWorkspace(r.Context(), workspace.ID, user.Login, "build_host_revoked", host.Name)
	http.Redirect(w, r, "/workspace#hosts", http.StatusSeeOther)
}

// endRevokedHostBuilds closes the builds of hosts that can no longer report.
func (s *Server) endRevokedHostBuilds(ctx context.Context) error {
	builds, err := s.store.RevokedHostBuilds(ctx)
	if err != nil {
		return err
	}
	for _, build := range builds {
		s.endBuild(ctx, build.ID, store.BuildError, "The build host was revoked. This build was not charged.")
		if err := s.store.MarkBuildReleased(ctx, build.ID); err != nil {
			return err
		}
	}
	return nil
}
