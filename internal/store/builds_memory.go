package store

import (
	"bytes"
	"context"
	"slices"
	"sort"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/signing"
)

type buildRow struct {
	Build
	launchHash  string
	sessionHash string
}

type memoryBuilds struct {
	builds    []*buildRow
	logs      map[int64][]BuildLogLine
	failures  map[int64]memoryFailure
	artifacts []BuildArtifact
	secrets   []BuildSecret
	hosts     []*memoryHost
	triggers  []BuildTrigger
	credits   []CreditEntry
	machines  []*BuildMachine
	pause     BuildPause
	downloads map[downloadKey]PackageUsage
}

func (m *Memory) buildUsageLocked(workspaceID int64, periodStart time.Time) BuildUsage {
	var u BuildUsage
	for _, e := range m.builds.credits {
		if e.WorkspaceID == workspaceID {
			u.Balance += e.Credits
		}
	}
	for _, b := range m.builds.builds {
		if b.WorkspaceID != workspaceID {
			continue
		}
		if !b.CreatedAt.Before(periodStart) && b.CreatedAt.Before(periodStart.AddDate(0, 1, 0)) {
			if b.Status != BuildError {
				u.Builds++
			}
			u.Credits += b.BilledCredits
			u.PrepaidUsed += b.PrepaidCredits
		}
		if !b.Status.Terminal() {
			u.Reserved += b.MaxMinutes * b.CreditsPerMinute
		}
	}
	return u
}

func (m *Memory) BuildUsage(_ context.Context, workspaceID int64, periodStart time.Time) (BuildUsage, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.buildUsageLocked(workspaceID, periodStart), nil
}

func (m *Memory) CreateBuild(_ context.Context, b Build, limits BuildLimits, periodStart, now time.Time) (Build, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	w := m.liveWorkspaceLocked(b.WorkspaceID)
	if w == nil {
		return Build{}, ErrNotFound
	}
	if b.DeliveryID != "" && m.events.ran(b.DeliveryID, b.TriggerID) {
		return Build{}, ErrConflict
	}
	if limits.Free != nil {
		if err := freeAllowanceError(w.PersonalUserID == limits.Free.UserID, m.exit.holds[limits.Free.Key].After(now)); err != nil {
			return Build{}, err
		}
	}
	minutes, err := admitBuild(limits, m.buildUsageLocked(b.WorkspaceID, periodStart), b.CreditsPerMinute)
	if err != nil {
		return Build{}, err
	}
	request, err := m.apiRequestLocked(b.APIRequestID)
	if err != nil {
		return Build{}, err
	}
	asked := b
	b.DeliveryID, b.TriggerID, b.CommitStatus, b.APIRequestID = "", 0, "", 0
	b.ID, b.Status, b.MaxMinutes, b.CreatedAt, b.IncludedCredits = m.id(), BuildQueued, minutes, now, limits.Credits
	if request != nil {
		request.BuildID = b.ID
	}
	m.builds.builds = append(m.builds.builds, &buildRow{Build: b})
	m.linkBuildLocked(b.ID, asked, now)
	return b, nil
}

func (m *Memory) launchLocked(workspaceID, hostID int64, os string, pool BuildPool, l Launch, now time.Time) (Build, error) {
	var next *buildRow
	own, platform := 0, 0
	for _, b := range m.builds.builds {
		if b.Status == BuildLaunching || b.Status == BuildRunning {
			if b.Pool == PoolPlatform && b.HostID != 0 {
				platform++
			}
			if b.WorkspaceID == workspaceID {
				own++
			}
		}
		if next == nil && b.WorkspaceID == workspaceID && b.Status == BuildQueued && b.HostOS == os && b.Pool == pool && (b.NotBefore == nil || !b.NotBefore.After(now)) && !slices.Contains(l.Held, b.ID) {
			next = b
		}
	}
	for _, machine := range m.builds.machines {
		if machine.DeletedAt == nil {
			platform++
		}
	}
	if m.builds.pause.Reason != "" || next == nil || m.liveWorkspaceLocked(workspaceID) == nil || own >= l.WorkspaceMax || (pool == PoolPlatform && platform >= l.PlatformMax) {
		return Build{}, ErrNotFound
	}
	if hostID == 0 && !l.Budget.Admits(m.machineUseLocked(now).Reserved, next.MaxMinutes, now) {
		return Build{}, ErrNotFound
	}
	next.Status, next.launchHash, next.LaunchedAt, next.HostID = BuildLaunching, l.TokenHash, &now, hostID
	next.RunnerID = buildRunnerID(next.ID, l.RunnerSuffix)
	if hostID == 0 {
		m.builds.machines = append(m.builds.machines, &BuildMachine{Name: next.RunnerID, BuildID: next.ID, CreatedAt: now})
	}
	return next.Build, nil
}

func (m *Memory) LaunchNextBuild(_ context.Context, workspaceID int64, l Launch, now time.Time) (Build, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.launchLocked(workspaceID, 0, OSLinux, PoolPlatform, l, now)
}

func (m *Memory) LaunchHostBuild(_ context.Context, workspaceID int64, host BuildHost, l Launch, now time.Time) (Build, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if host.WorkspaceID != 0 && host.WorkspaceID != workspaceID {
		return Build{}, ErrNotFound
	}
	return m.launchLocked(workspaceID, host.ID, host.OS, host.Pool(), l, now)
}

func (m *Memory) WaitingWorkspaces(_ context.Context, host BuildHost) ([]int64, error) {
	out, seen := []int64{}, map[int64]bool{}
	for _, b := range m.selectBuilds(func(b Build) bool {
		return b.Status == BuildQueued && b.HostOS == host.OS && b.Pool == host.Pool() && (host.WorkspaceID == 0 || b.WorkspaceID == host.WorkspaceID)
	}) {
		if !seen[b.WorkspaceID] {
			seen[b.WorkspaceID] = true
			out = append(out, b.WorkspaceID)
		}
	}
	return out, nil
}

func (m *Memory) HostBuilds(_ context.Context, hostID int64) ([]Build, error) {
	return m.selectBuilds(func(b Build) bool { return hostID != 0 && b.HostID == hostID && !b.RunnerReleased }), nil
}

func (m *Memory) RevokedHostBuilds(context.Context) ([]Build, error) {
	return m.selectBuilds(func(b Build) bool {
		return !b.RunnerReleased && slices.ContainsFunc(m.builds.hosts, func(h *memoryHost) bool { return h.ID == b.HostID && h.RevokedAt != nil })
	}), nil
}

type memoryHost struct {
	BuildHost
	tokenHash string
}

func (m *Memory) CreateBuildHost(_ context.Context, h BuildHost, tokenHash string, now time.Time) (BuildHost, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if h.WorkspaceID != 0 && m.liveWorkspaceLocked(h.WorkspaceID) == nil {
		return BuildHost{}, ErrNotFound
	}
	h.ID, h.CreatedAt = m.id(), now
	m.builds.hosts = append(m.builds.hosts, &memoryHost{BuildHost: h, tokenHash: tokenHash})
	return h, nil
}

func (m *Memory) TouchBuildHost(_ context.Context, tokenHash string, slots int, version string, now time.Time) (BuildHost, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, h := range m.builds.hosts {
		if h.tokenHash == tokenHash && h.RevokedAt == nil {
			h.Slots, h.Version, h.LastSeenAt = slots, version, &now
			return h.BuildHost, nil
		}
	}
	return BuildHost{}, ErrNotFound
}

func (m *Memory) BuildHosts(_ context.Context, workspaceID int64) ([]BuildHost, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []BuildHost{}
	for _, h := range m.builds.hosts {
		if h.WorkspaceID == workspaceID && h.RevokedAt == nil {
			out = append(out, h.BuildHost)
		}
	}
	return out, nil
}

func (m *Memory) RevokeBuildHost(_ context.Context, workspaceID, id int64, now time.Time) (BuildHost, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, h := range m.builds.hosts {
		if h.ID == id && h.WorkspaceID == workspaceID && h.RevokedAt == nil {
			h.RevokedAt = &now
			return h.BuildHost, nil
		}
	}
	return BuildHost{}, ErrNotFound
}

func (m *Memory) RequeueBuild(_ context.Context, id int64, runnerID string, notBefore time.Time, counted bool) (Build, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, b := range m.builds.builds {
		if b.ID != id || b.RunnerID != runnerID || b.Status != BuildLaunching {
			continue
		}
		b.Status, b.launchHash, b.sessionHash, b.LaunchedAt, b.HostID, b.RunnerID, b.NotBefore = BuildQueued, "", "", nil, 0, "", &notBefore
		if counted {
			b.LaunchAttempts++
		}
		return b.Build, nil
	}
	return Build{}, ErrNotFound
}

func (m *Memory) offerLocked(launchTokenHash, sessionTokenHash string) (*buildRow, error) {
	for _, b := range m.builds.builds {
		if b.Status == BuildLaunching && b.launchHash == launchTokenHash && (b.sessionHash == "" || b.sessionHash == sessionTokenHash) {
			b.sessionHash = sessionTokenHash
			return b, nil
		}
	}
	return nil, ErrNotFound
}

func (m *Memory) OfferBuild(_ context.Context, launchTokenHash, sessionTokenHash string) (Build, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, err := m.offerLocked(launchTokenHash, sessionTokenHash)
	if err != nil {
		return Build{}, err
	}
	return b.Build, nil
}

func (m *Memory) ClaimBuild(_ context.Context, launchTokenHash, sessionTokenHash string, now time.Time) (Build, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, err := m.offerLocked(launchTokenHash, sessionTokenHash)
	if err != nil {
		return Build{}, err
	}
	b.Status, b.launchHash = BuildRunning, ""
	b.ClaimedAt, b.LastSeenAt = &now, &now
	return b.Build, nil
}

func (m *Memory) TouchBuild(_ context.Context, sessionTokenHash string, now time.Time) (Build, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, b := range m.builds.builds {
		if b.Status == BuildRunning && b.sessionHash == sessionTokenHash {
			b.LastSeenAt = &now
			return b.Build, nil
		}
	}
	return Build{}, ErrNotFound
}

func (m *Memory) FinishBuild(_ context.Context, id int64, status BuildStatus, reason string, now time.Time) (Build, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, b := range m.builds.builds {
		if b.ID != id {
			continue
		}
		if b.Status.Terminal() {
			return b.Build, false, nil
		}
		if status == BuildFailed && b.PlatformFault {
			status, reason = BuildError, faultReason
		}
		minutes := buildCharge(b.Build, status, now)
		prepaid := prepaidShare(b.Build, minutes*b.CreditsPerMinute, m.buildUsageLocked(b.WorkspaceID, MonthStart(b.CreatedAt)))
		if prepaid > 0 {
			if _, err := m.setCreditsLocked(buildCreditEntry(b.Build, prepaid, now)); err != nil {
				return Build{}, false, err
			}
		}
		b.BilledMinutes, b.BilledCredits, b.PrepaidCredits = minutes, minutes*b.CreditsPerMinute, prepaid
		b.Status, b.Reason, b.FinishedAt = status, reason, &now
		b.launchHash, b.sessionHash = "", ""
		m.endStatusLocked(id, status, now)
		return b.Build, true, nil
	}
	return Build{}, false, ErrNotFound
}

func (m *Memory) BuildByID(_ context.Context, workspaceID, id int64) (Build, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, b := range m.builds.builds {
		if b.ID == id && b.WorkspaceID == workspaceID {
			return b.Build, nil
		}
	}
	return Build{}, ErrNotFound
}

func (m *Memory) BuildForMember(_ context.Context, userID, id int64) (Build, Role, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, b := range m.builds.builds {
		if b.ID == id {
			if member := m.workspaces.member(b.WorkspaceID, userID); member != nil {
				return b.Build, member.Role, nil
			}
		}
	}
	return Build{}, "", ErrNotFound
}

// selectBuilds returns copies of the matching builds, oldest first.
func (m *Memory) selectBuilds(match func(Build) bool) []Build {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []Build{}
	for _, b := range m.builds.builds {
		if match(b.Build) {
			out = append(out, b.Build)
		}
	}
	return out
}

func (m *Memory) BuildsByWorkspace(_ context.Context, workspaceID int64, f BuildFilter) ([]Build, error) {
	out := m.selectBuilds(func(b Build) bool {
		return b.WorkspaceID == workspaceID && (f.RepositoryGitHubID == 0 || b.RepositoryGitHubID == f.RepositoryGitHubID) &&
			(f.Target == "" || b.Target == f.Target) && (len(f.Statuses) == 0 || slices.Contains(f.Statuses, b.Status)) &&
			(f.UserID == 0 || b.UserID == f.UserID) && (f.Before == 0 || b.ID < f.Before)
	})
	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	return out[:min(len(out), f.Limit)], nil
}

func (m *Memory) OpenBuilds(context.Context) ([]Build, error) {
	return m.selectBuilds(func(b Build) bool { return !b.Status.Terminal() }), nil
}

func (m *Memory) MarkBuildReleased(_ context.Context, id int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, b := range m.builds.builds {
		if b.ID == id {
			b.RunnerReleased = true
		}
	}
	return nil
}

func (m *Memory) AppendBuildLogs(_ context.Context, buildID int64, lines []string, maxLines int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.builds.logs == nil {
		m.builds.logs = map[int64][]BuildLogLine{}
	}
	log := m.builds.logs[buildID]
	for _, line := range lines {
		log = append(log, BuildLogLine{ID: m.id(), Text: line})
	}
	m.builds.logs[buildID] = log[max(0, len(log)-maxLines):]
	return nil
}

func (m *Memory) BuildLogsAfter(_ context.Context, buildID, afterID int64, limit int) ([]BuildLogLine, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []BuildLogLine{}
	for _, line := range m.builds.logs[buildID] {
		if line.ID > afterID && len(out) < limit {
			out = append(out, line)
		}
	}
	return out, nil
}

func (m *Memory) PruneBuildLogs(_ context.Context, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, b := range m.builds.builds {
		if b.FinishedAt != nil && b.FinishedAt.AddDate(0, 0, b.RetentionDays).Before(now) {
			delete(m.builds.logs, b.ID)
		}
	}
	return nil
}

func (m *Memory) runningLocked(buildID int64) *buildRow {
	for _, b := range m.builds.builds {
		if b.ID == buildID && b.Status == BuildRunning {
			return b
		}
	}
	return nil
}

func (m *Memory) ReserveBuildArtifact(_ context.Context, a BuildArtifact, limits ArtifactLimits) (BuildArtifact, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	build := m.runningLocked(a.BuildID)
	if build == nil {
		return BuildArtifact{}, ErrNotFound
	}
	packages := []BuildArtifact{}
	for _, other := range m.builds.artifacts {
		if other.BuildID == a.BuildID {
			packages = append(packages, other)
		}
	}
	existing, err := limits.reserve(a, packages)
	if err != nil {
		return BuildArtifact{}, err
	}
	if existing == nil {
		if err := limits.Packages.admit(a, m.packageUsageLocked(build.WorkspaceID, limits.PeriodStart)); err != nil {
			return BuildArtifact{}, err
		}
		a.ID, a.Pending = m.id(), true
		m.builds.artifacts = append(m.builds.artifacts, a)
		return a, nil
	}
	for i := range m.builds.artifacts {
		if stored := &m.builds.artifacts[i]; stored.ID == existing.ID && stored.Pending {
			stored.ExpiresAt = a.ExpiresAt
			return *stored, nil
		}
	}
	return *existing, nil
}

func (m *Memory) BuildArtifact(_ context.Context, buildID int64, name string) (BuildArtifact, error) {
	found := m.selectArtifacts(func(a BuildArtifact) bool { return a.BuildID == buildID && a.Name == name })
	if len(found) == 0 {
		return BuildArtifact{}, ErrNotFound
	}
	return found[0], nil
}

func (m *Memory) CommitBuildArtifact(_ context.Context, id int64, expiresAt time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.builds.artifacts {
		a := &m.builds.artifacts[i]
		if a.ID != id {
			continue
		}
		b := m.runningLocked(a.BuildID)
		if b == nil {
			break
		}
		a.Pending, a.ExpiresAt, b.PlatformFault = false, expiresAt, false
		return nil
	}
	return ErrNotFound
}

func (m *Memory) SetBuildSigning(_ context.Context, id int64, state cloudapi.SigningState, signedWith []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, b := range m.builds.builds {
		if b.ID == id && !b.Status.Terminal() {
			b.Signing, b.SignedWith = state, signedWith
		}
	}
	return nil
}

func (m *Memory) SetBuildFault(_ context.Context, buildID int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if b := m.runningLocked(buildID); b != nil {
		b.PlatformFault = true
	}
	return nil
}

func (m *Memory) selectArtifacts(match func(BuildArtifact) bool) []BuildArtifact {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []BuildArtifact{}
	for _, a := range m.builds.artifacts {
		if match(a) {
			out = append(out, a)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (m *Memory) BuildArtifacts(_ context.Context, buildID int64) ([]BuildArtifact, error) {
	return m.selectArtifacts(func(a BuildArtifact) bool { return a.BuildID == buildID && !a.Pending }), nil
}

func (m *Memory) ExpiredBuildArtifacts(_ context.Context, now time.Time) ([]BuildArtifact, error) {
	return m.selectArtifacts(func(a BuildArtifact) bool { return !a.ExpiresAt.After(now) }), nil
}

func (m *Memory) DeleteBuildArtifact(_ context.Context, id int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, a := range m.builds.artifacts {
		if a.ID == id {
			m.builds.artifacts = append(m.builds.artifacts[:i], m.builds.artifacts[i+1:]...)
			return nil
		}
	}
	return nil
}

func (m *Memory) SetBuildSecret(_ context.Context, s BuildSecret) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.liveWorkspaceLocked(s.WorkspaceID) == nil {
		return ErrNotFound
	}
	for i, other := range m.builds.secrets {
		if other.WorkspaceID == s.WorkspaceID && other.RepositoryGitHubID == s.RepositoryGitHubID && other.Kind == s.Kind && other.Name == s.Name {
			s.ID = other.ID
			m.builds.secrets[i] = s
			return nil
		}
	}
	s.ID = m.id()
	m.builds.secrets = append(m.builds.secrets, s)
	return nil
}

func (m *Memory) SetBuildSecretScope(_ context.Context, workspaceID, id int64, scope signing.Scope) (BuildSecret, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.builds.secrets {
		if s := &m.builds.secrets[i]; s.ID == id && s.WorkspaceID == workspaceID && (s.Kind == signing.Variable || s.Kind == signing.File) {
			s.Scope = scope
			return *s, nil
		}
	}
	return BuildSecret{}, ErrNotFound
}

func (m *Memory) BuildSecrets(_ context.Context, workspaceID, repositoryGitHubID int64) ([]BuildSecret, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []BuildSecret{}
	for _, s := range m.builds.secrets {
		if s.WorkspaceID == workspaceID && s.RepositoryGitHubID == repositoryGitHubID {
			out = append(out, s)
		}
	}
	return out, nil
}

func (m *Memory) AllBuildSecrets(context.Context) ([]BuildSecret, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.builds.secrets), nil
}

func (m *Memory) ReplaceBuildSecretCiphertext(_ context.Context, old []byte, secret BuildSecret) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.builds.secrets {
		if s := &m.builds.secrets[i]; s.ID == secret.ID && bytes.Equal(s.Ciphertext, old) {
			s.Ciphertext, s.KeyID, s.WrappedKey = secret.Ciphertext, secret.KeyID, secret.WrappedKey
		}
	}
	return nil
}

func (m *Memory) DeleteBuildSecret(_ context.Context, workspaceID, id int64) (BuildSecret, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, s := range m.builds.secrets {
		if s.ID == id && s.WorkspaceID == workspaceID {
			m.builds.secrets = append(m.builds.secrets[:i], m.builds.secrets[i+1:]...)
			return s, nil
		}
	}
	return BuildSecret{}, ErrNotFound
}
