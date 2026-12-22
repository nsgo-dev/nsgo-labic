package store

import (
	"context"
	"sort"
	"time"
)

type buildRow struct {
	Build
	launchHash  string
	sessionHash string
}

type memoryBuilds struct {
	plans     map[int64]string
	builds    []*buildRow
	logs      map[int64][]BuildLogLine
	artifacts []BuildArtifact
	secrets   []BuildSecret
	customers map[int64]string
}

func (m *Memory) AccountPlan(_ context.Context, userID int64) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.builds.plans[userID], nil
}

func (m *Memory) SetAccountPlan(_ context.Context, userID int64, plan string, _ time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.builds.plans == nil {
		m.builds.plans = map[int64]string{}
	}
	m.builds.plans[userID] = plan
	return nil
}

func (m *Memory) buildUsageLocked(userID int64, periodStart time.Time) BuildUsage {
	var u BuildUsage
	for _, b := range m.builds.builds {
		if b.UserID != userID {
			continue
		}
		if !b.CreatedAt.Before(periodStart) {
			if b.Status != BuildError || b.ClaimedAt != nil {
				u.Builds++
			}
			u.Credits += b.BilledCredits
		}
		if !b.Status.Terminal() {
			u.Reserved += b.MaxMinutes * b.CreditsPerMinute
		}
	}
	return u
}

func (m *Memory) BuildUsage(_ context.Context, userID int64, periodStart time.Time) (BuildUsage, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.buildUsageLocked(userID, periodStart), nil
}

func (m *Memory) CreateBuild(_ context.Context, b Build, limits BuildLimits, periodStart, now time.Time) (Build, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.users[b.UserID]; !ok {
		return Build{}, ErrNotFound
	}
	minutes, err := admitBuild(limits, m.buildUsageLocked(b.UserID, periodStart), b.CreditsPerMinute)
	if err != nil {
		return Build{}, err
	}
	b.ID, b.Status, b.MaxMinutes, b.CreatedAt = m.id(), BuildQueued, minutes, now
	m.builds.builds = append(m.builds.builds, &buildRow{Build: b})
	return b, nil
}

func (m *Memory) LaunchNextBuild(_ context.Context, userID int64, userMax, platformMax int, launchTokenHash, runnerSuffix string, now time.Time) (Build, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var next *buildRow
	user, platform := 0, 0
	for _, b := range m.builds.builds {
		if b.Status == BuildLaunching || b.Status == BuildRunning {
			platform++
			if b.UserID == userID {
				user++
			}
		}
		if next == nil && b.UserID == userID && b.Status == BuildQueued {
			next = b
		}
	}
	if next == nil || user >= userMax || platform >= platformMax {
		return Build{}, ErrNotFound
	}
	next.Status, next.launchHash, next.LaunchedAt = BuildLaunching, launchTokenHash, &now
	next.RunnerID = buildRunnerID(next.ID, runnerSuffix)
	return next.Build, nil
}

func (m *Memory) ClaimBuild(_ context.Context, launchTokenHash, sessionTokenHash string, now time.Time) (Build, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, b := range m.builds.builds {
		if b.Status == BuildLaunching && b.launchHash == launchTokenHash {
			b.Status, b.launchHash, b.sessionHash = BuildRunning, "", sessionTokenHash
			b.ClaimedAt, b.LastSeenAt = &now, &now
			return b.Build, nil
		}
	}
	return Build{}, ErrNotFound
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
		b.BilledMinutes = buildCharge(b.Build, status, now)
		b.BilledCredits = b.BilledMinutes * b.CreditsPerMinute
		b.Status, b.Reason, b.FinishedAt = status, reason, &now
		b.launchHash, b.sessionHash = "", ""
		return b.Build, true, nil
	}
	return Build{}, false, ErrNotFound
}

func (m *Memory) BuildByID(_ context.Context, userID, id int64) (Build, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, b := range m.builds.builds {
		if b.ID == id && b.UserID == userID {
			return b.Build, nil
		}
	}
	return Build{}, ErrNotFound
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

func (m *Memory) BuildsByUser(_ context.Context, userID int64, limit int) ([]Build, error) {
	out := m.selectBuilds(func(b Build) bool { return b.UserID == userID })
	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	return out[:min(len(out), limit)], nil
}

func (m *Memory) OpenBuilds(context.Context) ([]Build, error) {
	return m.selectBuilds(func(b Build) bool { return !b.Status.Terminal() }), nil
}

func (m *Memory) UnreleasedBuilds(context.Context) ([]Build, error) {
	return m.selectBuilds(func(b Build) bool {
		return b.Status.Terminal() && b.RunnerID != "" && !b.RunnerReleased
	}), nil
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

func (m *Memory) AddBuildArtifact(_ context.Context, a BuildArtifact) (BuildArtifact, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, other := range m.builds.artifacts {
		if other.BuildID == a.BuildID && other.Name == a.Name {
			return BuildArtifact{}, ErrConflict
		}
	}
	a.ID = m.id()
	m.builds.artifacts = append(m.builds.artifacts, a)
	return a, nil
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
	return m.selectArtifacts(func(a BuildArtifact) bool { return a.BuildID == buildID }), nil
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
	for i, other := range m.builds.secrets {
		if other.UserID == s.UserID && other.RepositoryGitHubID == s.RepositoryGitHubID && other.Kind == s.Kind && other.Name == s.Name {
			s.ID = other.ID
			m.builds.secrets[i] = s
			return nil
		}
	}
	s.ID = m.id()
	m.builds.secrets = append(m.builds.secrets, s)
	return nil
}

func (m *Memory) BuildSecrets(_ context.Context, userID, repositoryGitHubID int64) ([]BuildSecret, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []BuildSecret{}
	for _, s := range m.builds.secrets {
		if s.UserID == userID && s.RepositoryGitHubID == repositoryGitHubID {
			out = append(out, s)
		}
	}
	return out, nil
}

func (m *Memory) DeleteBuildSecret(_ context.Context, userID, id int64) (BuildSecret, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, s := range m.builds.secrets {
		if s.ID == id && s.UserID == userID {
			m.builds.secrets = append(m.builds.secrets[:i], m.builds.secrets[i+1:]...)
			return s, nil
		}
	}
	return BuildSecret{}, ErrNotFound
}

func (m *Memory) StripeCustomer(_ context.Context, userID int64) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if customer, ok := m.builds.customers[userID]; ok {
		return customer, nil
	}
	return "", ErrNotFound
}

func (m *Memory) SetStripeCustomer(_ context.Context, userID int64, customerID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.builds.customers == nil {
		m.builds.customers = map[int64]string{}
	}
	m.builds.customers[userID] = customerID
	return nil
}

func (m *Memory) UserByStripeCustomer(_ context.Context, customerID string) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for userID, customer := range m.builds.customers {
		if customer == customerID {
			return userID, nil
		}
	}
	return 0, ErrNotFound
}
