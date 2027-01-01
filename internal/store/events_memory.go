package store

import (
	"context"
	"slices"
	"time"
)

type memoryPush struct {
	PushEvent
	next time.Time
}

type memoryRun struct {
	RefusedPush
	deliveryID  string
	triggerID   int64
	workspaceID int64
	buildID     int64
}

type memoryStatus struct {
	CommitStatus
	workspaceID int64
	next        *time.Time
	claimed     *time.Time
}

type memoryEvents struct {
	pushes   []*memoryPush
	runs     []*memoryRun
	statuses []*memoryStatus
}

func (e *memoryEvents) ran(deliveryID string, triggerID int64) bool {
	return slices.ContainsFunc(e.runs, func(r *memoryRun) bool { return r.deliveryID == deliveryID && r.triggerID == triggerID })
}

func (e *memoryEvents) status(repositoryID int64, commit, context string) *memoryStatus {
	for _, s := range e.statuses {
		if s.RepositoryGitHubID == repositoryID && s.CommitSHA == commit && s.Context == context {
			return s
		}
	}
	return nil
}

func (m *Memory) InsertPush(_ context.Context, push PushEvent) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.webhookDeliveries[push.DeliveryID]; ok {
		return false, nil
	}
	m.webhookDeliveries[push.DeliveryID] = push.ReceivedAt
	push.Attempts = 0
	m.events.pushes = append(m.events.pushes, &memoryPush{PushEvent: push, next: push.ReceivedAt})
	return true, nil
}

func (m *Memory) ClaimPush(_ context.Context, now, until time.Time) (PushEvent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, p := range m.events.pushes {
		if !p.next.After(now) {
			p.next = until
			p.Attempts++
			return p.PushEvent, nil
		}
	}
	return PushEvent{}, ErrNotFound
}

func (m *Memory) RetryPush(_ context.Context, deliveryID string, at time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, p := range m.events.pushes {
		if p.DeliveryID == deliveryID {
			p.next = at
		}
	}
	return nil
}

func (m *Memory) FinishPush(_ context.Context, deliveryID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.events.pushes = slices.DeleteFunc(m.events.pushes, func(p *memoryPush) bool { return p.DeliveryID == deliveryID })
	return nil
}

func (m *Memory) TriggersRun(_ context.Context, deliveryID string) ([]int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []int64{}
	for _, r := range m.events.runs {
		if r.deliveryID == deliveryID {
			out = append(out, r.triggerID)
		}
	}
	return out, nil
}

func (m *Memory) RefusePush(_ context.Context, push PushEvent, t BuildTrigger, refusal Refusal, now time.Time) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.events.ran(push.DeliveryID, t.ID) || m.liveWorkspaceLocked(t.WorkspaceID) == nil {
		return false, nil
	}
	m.events.runs = append(m.events.runs, &memoryRun{
		deliveryID: push.DeliveryID, triggerID: t.ID, workspaceID: t.WorkspaceID,
		RefusedPush: RefusedPush{
			TriggerID:  t.ID,
			Repository: push.Repository, RefKind: push.RefKind, Ref: push.Ref, CommitSHA: push.CommitSHA,
			AppDir: t.AppDir, Target: t.Target, Channel: t.Channel, Code: refusal.Code, Reason: refusal.Reason, CreatedAt: now,
		},
	})
	if refusal.CommitStatus != "" && m.events.status(push.RepositoryGitHubID, push.CommitSHA, refusal.CommitStatus) == nil {
		m.events.statuses = append(m.events.statuses, &memoryStatus{workspaceID: t.WorkspaceID, next: &now, CommitStatus: CommitStatus{
			ID: m.id(), RepositoryGitHubID: push.RepositoryGitHubID, InstallationGitHubID: push.InstallationGitHubID,
			Repository: push.Repository, CommitSHA: push.CommitSHA, Context: refusal.CommitStatus, Since: now,
		}})
	}
	return true, nil
}

func (m *Memory) linkBuildLocked(id int64, b Build, now time.Time) {
	if b.DeliveryID != "" {
		m.events.runs = append(m.events.runs, &memoryRun{deliveryID: b.DeliveryID, triggerID: b.TriggerID, workspaceID: b.WorkspaceID, buildID: id, RefusedPush: RefusedPush{CreatedAt: now}})
	}
	if b.CommitStatus == "" {
		return
	}
	s := m.events.status(b.RepositoryGitHubID, b.CommitSHA, b.CommitStatus)
	if s == nil {
		s = &memoryStatus{CommitStatus: CommitStatus{ID: m.id()}}
		m.events.statuses = append(m.events.statuses, s)
	}
	if s.BuildID < id {
		s.workspaceID, s.next = b.WorkspaceID, &now
		s.CommitStatus = CommitStatus{
			ID: s.ID, BuildID: id, RepositoryGitHubID: b.RepositoryGitHubID, InstallationGitHubID: b.InstallationGitHubID,
			Repository: b.Repository, CommitSHA: b.CommitSHA, Context: b.CommitStatus, State: BuildQueued, Since: now,
		}
	}
}

func (m *Memory) endStatusLocked(id int64, status BuildStatus, now time.Time) {
	for _, s := range m.events.statuses {
		if s.BuildID == id {
			s.State, s.Since, s.Attempts, s.next = status, now, 0, &now
		}
	}
}

func (m *Memory) RefusedPushes(_ context.Context, workspaceID int64, limit int) ([]RefusedPush, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []RefusedPush{}
	for i := len(m.events.runs) - 1; i >= 0 && len(out) < limit; i-- {
		if r := m.events.runs[i]; r.workspaceID == workspaceID && r.buildID == 0 {
			out = append(out, r.RefusedPush)
		}
	}
	return out, nil
}

func (m *Memory) ClaimCommitStatus(_ context.Context, now, until time.Time) (CommitStatus, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.events.statuses {
		if s.next != nil && !s.next.After(now) && (s.claimed == nil || !s.claimed.After(now)) {
			s.claimed = &until
			s.Attempts++
			for _, b := range m.builds.builds {
				if b.ID == s.BuildID {
					s.Signing = b.Signing
				}
			}
			return s.CommitStatus, nil
		}
	}
	return CommitStatus{}, ErrNotFound
}

func (m *Memory) ReleaseCommitStatus(_ context.Context, status CommitStatus, next *time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.events.statuses {
		if s.ID != status.ID {
			continue
		}
		s.claimed = nil
		if s.BuildID == status.BuildID && s.State == status.State {
			s.next = next
		}
	}
	return nil
}

func (m *Memory) SetCommitStatuses(_ context.Context, workspaceID, repositoryGitHubID int64, allowed bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, repo := range m.workspaces.repos {
		if repo.WorkspaceID == workspaceID && repo.GitHubID == repositoryGitHubID {
			m.workspaces.repos[i].CommitStatuses = allowed
			return nil
		}
	}
	return ErrNotFound
}

func (m *Memory) PruneEvents(_ context.Context, unsent, done time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, n := range m.mail.notifications {
		if n.next != nil && n.CreatedAt.Before(unsent) {
			n.next, n.Body = nil, ""
		}
	}
	m.mail.notifications = slices.DeleteFunc(m.mail.notifications, func(n *memoryNotification) bool { return n.CreatedAt.Before(done) })
	for _, x := range m.deviceMessages {
		if x.createdAt.Before(unsent) {
			x.next = nil
		}
	}
	m.deviceMessages = slices.DeleteFunc(m.deviceMessages, func(x *memoryDeviceMessage) bool { return x.createdAt.Before(done) })
	m.events.statuses = slices.DeleteFunc(m.events.statuses, func(s *memoryStatus) bool { return s.Since.Before(done) })
	m.events.runs = slices.DeleteFunc(m.events.runs, func(r *memoryRun) bool { return r.CreatedAt.Before(done) })
	return nil
}
