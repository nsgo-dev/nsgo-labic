package store

import (
	"context"
	"slices"
	"time"
)

func (m *Memory) HoldAPIRequest(_ context.Context, r APIRequest) (APIRequest, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	at := slices.IndexFunc(m.apiRequests, func(held APIRequest) bool { return held.UserID == r.UserID && held.Key == r.Key })
	if at >= 0 && !m.apiRequests[at].free(r.CreatedAt) {
		return m.apiRequests[at], false, nil
	}
	if at >= 0 {
		m.apiRequests = slices.Delete(m.apiRequests, at, at+1)
	}
	r.ID = m.id()
	m.apiRequests = append(m.apiRequests, r)
	return r, true, nil
}

func (m *Memory) ReleaseAPIRequest(_ context.Context, id int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.apiRequests = slices.DeleteFunc(m.apiRequests, func(r APIRequest) bool { return r.ID == id && r.BuildID == 0 })
	return nil
}

func (m *Memory) PruneAPIRequests(_ context.Context, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.apiRequests = slices.DeleteFunc(m.apiRequests, func(r APIRequest) bool { return !r.CreatedAt.After(now.Add(-APIRequestTTL)) })
	return nil
}

// apiRequestLocked returns the running request that a build ends, or nil for a build without one.
func (m *Memory) apiRequestLocked(id int64) (*APIRequest, error) {
	if id == 0 {
		return nil, nil
	}
	at := slices.IndexFunc(m.apiRequests, func(r APIRequest) bool { return r.ID == id && r.BuildID == 0 })
	if at < 0 {
		return nil, ErrConflict
	}
	return &m.apiRequests[at], nil
}
