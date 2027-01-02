package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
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

// platformOS returns the system of the platform's machines that build the target for the workspace.
func (s *Server) platformOS(target buildTarget, workspaceID int64) string {
	// What watchOS apps need is compiled from Swift, which takes a Mac.
	if target.OS == store.OSMacOS && target.ID != "watchos" && slices.Contains(s.cfg.Builds.AppleOnLinux, workspaceID) {
		return store.OSLinux
	}
	return target.OS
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
		platform[host.OS] = host.OS != store.OSMacOS || plan.Apple && s.sellsApple()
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
		slog.ErrorContext(r.Context(), "record build host failed", "error", err)
		writeJSONError(w, http.StatusInternalServerError, "could not load the host")
		return
	}
	resp, err := s.syncBuildHost(ctx, host, req)
	if err != nil {
		slog.ErrorContext(r.Context(), "sync build host failed", "host", host.ID, "error", err)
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
			s.relaunchBuild(ctx, build)
			continue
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
	held, err := s.heldBuilds(ctx, host.OS, host.Pool(), host.WorkspaceID)
	if err != nil {
		return resp, err
	}
	url := s.cfg.Builds.RunnerURL
	if host.WorkspaceID != 0 {
		url = s.cfg.BaseURL
	}
	paid := map[int64]bool{}
	for busy < req.Slots {
		token, err := randomToken()
		if err != nil {
			return resp, err
		}
		build, err := s.store.LaunchHostBuild(ctx, 0, host, store.Launch{
			TokenHash: hashToken(token), RunnerSuffix: randomSuffix(4), Held: held,
			LimitsOf: func(w store.Workspace) store.LaunchLimits {
				if host.WorkspaceID != 0 && !runningPlan(w).SelfHosted {
					return store.LaunchLimits{}
				}
				limits := s.launchLimits(w)
				paid[w.ID] = limits.Paid
				return limits
			},
		}, s.now())
		if errors.Is(err, store.ErrNotFound) {
			break
		}
		if err != nil {
			return resp, err
		}
		s.metrics.wait(build, paid[build.WorkspaceID], s.now())
		resp.Launch = append(resp.Launch, buildhost.Machine{ID: build.RunnerID, URL: url, LaunchToken: token, MaxMinutes: build.MaxMinutes})
		busy++
	}
	return resp, nil
}

// workspaceHosts lists the workspace's own build hosts.
func (s *Server) workspaceHosts(ctx context.Context, workspace store.Membership) ([]cloudapi.Host, error) {
	return s.buildHosts(ctx, workspace.ID)
}

// buildHosts lists the hosts of a workspace, or those of the platform for a zero id.
func (s *Server) buildHosts(ctx context.Context, workspaceID int64) ([]cloudapi.Host, error) {
	hosts, err := s.store.BuildHosts(ctx, workspaceID)
	if err != nil || len(hosts) == 0 {
		return []cloudapi.Host{}, err
	}
	open, err := s.store.OpenBuilds(ctx)
	if err != nil {
		return nil, err
	}
	running := map[int64]int{}
	for _, build := range open {
		running[build.HostID]++
	}
	return apiAll(hosts, func(host store.BuildHost) cloudapi.Host {
		return cloudapi.Host{
			ID: apiID(host.ID), Name: host.Name, OS: host.OS, Slots: host.Slots, Running: running[host.ID], LastSeenAt: apiTime(host.LastSeenAt),
			Online: host.LastSeenAt != nil && s.now().Sub(*host.LastSeenAt) < hostOnline,
		}
	}), nil
}

// NewBuildHostToken returns a host's token and the hash that is stored.
func NewBuildHostToken() (token, hash string, err error) {
	token, err = randomToken()
	return token, hashToken(token), err
}

func (s *Server) handleCreateBuildHost(w http.ResponseWriter, r *http.Request) {
	user, workspace, ok := s.workspaceUser(w, r, store.RoleViewer)
	if !ok {
		return
	}
	token, err := s.addBuildHost(r.Context(), user, workspace, strings.TrimSpace(r.PostFormValue("name")), r.PostFormValue("os"))
	if err != nil {
		s.refuseOnWorkspace(w, r, user, workspace, "hosts", "host", "Could not add the build host.", err)
		return
	}
	s.renderWorkspace(w, r, user, workspace, formState{}, token)
}

// addBuildHost returns the token of a new host, which is stored nowhere.
func (s *Server) addBuildHost(ctx context.Context, user store.User, workspace store.Membership, name, system string) (string, error) {
	if err := requireRole(workspace.Role, store.RoleAdmin); err != nil {
		return "", err
	}
	if !plans.ForWorkspace(workspace.Workspace).SelfHosted {
		return "", refuse(cloudapi.CodePlanRequired, "Your own build hosts need the Enterprise plan.")
	}
	if !workspaceNamePattern.MatchString(name) || (system != store.OSLinux && system != store.OSMacOS) {
		return "", refuseField(cloudapi.CodeInvalidField, "name", "Enter a name and choose a system.")
	}
	hosts, err := s.store.BuildHosts(ctx, workspace.ID)
	if err != nil {
		return "", err
	}
	if len(hosts) >= maxWorkspaceHosts {
		return "", refuse(cloudapi.CodeLimitReached, "This workspace has the most build hosts allowed.")
	}
	token, hash, err := NewBuildHostToken()
	if err != nil {
		return "", err
	}
	if _, err := s.store.CreateBuildHost(ctx, store.BuildHost{WorkspaceID: workspace.ID, Name: name, OS: system}, hash, s.now()); err != nil {
		return "", err
	}
	s.auditWorkspace(ctx, workspace.ID, user.Login, "build_host_added", name)
	return token, nil
}

func (s *Server) handleRevokeBuildHost(w http.ResponseWriter, r *http.Request) {
	user, workspace, ok := s.workspaceUser(w, r, store.RoleViewer)
	if !ok {
		return
	}
	if err := s.revokeBuildHost(r.Context(), user, workspace, r.PathValue("id")); err != nil {
		s.refuseOnWorkspace(w, r, user, workspace, "hosts", "revoke", "Could not revoke the build host.", err)
		return
	}
	http.Redirect(w, r, "/workspace#hosts", http.StatusSeeOther)
}

func (s *Server) revokeBuildHost(ctx context.Context, user store.User, workspace store.Membership, id string) error {
	if err := requireRole(workspace.Role, store.RoleAdmin); err != nil {
		return err
	}
	host, err := s.store.RevokeBuildHost(ctx, workspace.ID, idOf(id), s.now())
	if errors.Is(err, store.ErrNotFound) {
		return refuse(cloudapi.CodeNotFound, "That build host does not exist.")
	}
	if err != nil {
		return err
	}
	if err := s.endRevokedHostBuilds(ctx); err != nil {
		return err
	}
	s.auditWorkspace(ctx, workspace.ID, user.Login, "build_host_revoked", host.Name)
	return nil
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
