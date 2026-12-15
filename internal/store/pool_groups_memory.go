package store

import (
	"context"
	"sort"
	"time"
)

func (m *Memory) SetPoolGroup(_ context.Context, userID int64, repository, labels string, groupID int64) (PoolGroup, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	group, ok := m.agentGroups[groupID]
	if !ok || group.UserID != userID {
		return PoolGroup{}, ErrNotFound
	}
	for _, existing := range m.poolGroups {
		if existing.UserID == userID && existing.Repository == repository && existing.Labels == labels {
			existing.GroupID = groupID
			existing.GroupName = group.Name
			return *existing, nil
		}
	}
	created := &PoolGroup{
		ID: m.id(), UserID: userID, Repository: repository, Labels: labels,
		GroupID: groupID, GroupName: group.Name, CreatedAt: time.Now(),
	}
	m.poolGroups[created.ID] = created
	return *created, nil
}

func (m *Memory) DeletePoolGroup(_ context.Context, userID, id int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	group, ok := m.poolGroups[id]
	if !ok || group.UserID != userID {
		return ErrNotFound
	}
	delete(m.poolGroups, id)
	return nil
}

func (m *Memory) PoolGroupsByUser(_ context.Context, userID int64) ([]PoolGroup, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []PoolGroup{}
	for _, group := range m.poolGroups {
		if group.UserID != userID {
			continue
		}
		copied := *group
		if g, ok := m.agentGroups[group.GroupID]; ok {
			copied.GroupName = g.Name
		}
		out = append(out, copied)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	return out, nil
}

func (m *Memory) PoolGroupFor(_ context.Context, userID int64, repository, labels string) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, group := range m.poolGroups {
		if group.UserID == userID && group.Repository == repository && group.Labels == labels {
			return group.GroupID, nil
		}
	}
	return 0, ErrNotFound
}
