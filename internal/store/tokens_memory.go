package store

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"time"
)

// memoryTokens keeps the sign-ins of apps and tools, by the hash of their token or code.
type memoryTokens struct {
	tokens  map[string]APIToken
	codes   map[string]APICode
	devices []APIDevice
}

func (m *Memory) SaveAPICode(_ context.Context, codeHash string, code APICode, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.userLivesLocked(code.UserID) {
		return ErrNotFound
	}
	maps.DeleteFunc(m.apiTokens.codes, func(_ string, old APICode) bool {
		return !old.ExpiresAt.After(now) || code.Kind == CodePairing && old.Kind == CodePairing && old.UserID == code.UserID
	})
	if m.apiTokens.codes == nil {
		m.apiTokens.codes = map[string]APICode{}
	}
	m.apiTokens.codes[codeHash] = code
	return nil
}

func (m *Memory) TakeAPICode(_ context.Context, codeHash, kind string, now time.Time) (APICode, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	code, ok := m.apiTokens.codes[codeHash]
	if !ok || code.Kind != kind || !code.ExpiresAt.After(now) {
		return APICode{}, ErrNotFound
	}
	delete(m.apiTokens.codes, codeHash)
	return code, nil
}

func (m *Memory) CreateAPIToken(_ context.Context, tokenHash string, token APIToken) (APIToken, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.userLivesLocked(token.UserID) {
		return APIToken{}, ErrNotFound
	}
	if m.apiTokens.tokens == nil {
		m.apiTokens.tokens = map[string]APIToken{}
	}
	token.ID = m.id()
	m.apiTokens.tokens[tokenHash] = token
	m.dropAPITokensLocked(func(t APIToken) bool { return !t.ExpiresAt.After(token.CreatedAt) })
	mine := m.apiTokensLocked(token.UserID, token.CreatedAt)
	slices.SortStableFunc(mine, func(a, b APIToken) int { return b.LastUsedAt.Compare(a.LastUsedAt) })
	for _, old := range mine[min(MaxAPITokens, len(mine)):] {
		m.dropAPITokensLocked(func(t APIToken) bool { return t.ID == old.ID })
	}
	return token, nil
}

// dropAPITokensLocked ends sign-ins together with their devices.
func (m *Memory) dropAPITokensLocked(ended func(APIToken) bool) {
	maps.DeleteFunc(m.apiTokens.tokens, func(_ string, t APIToken) bool {
		if !ended(t) {
			return false
		}
		m.apiTokens.devices = slices.DeleteFunc(m.apiTokens.devices, func(d APIDevice) bool { return d.TokenID == t.ID })
		m.dropDeviceMessagesLocked()
		return true
	})
}

func (m *Memory) apiTokensLocked(userID int64, now time.Time) []APIToken {
	out := []APIToken{}
	for _, t := range m.apiTokens.tokens {
		if t.UserID == userID && t.ExpiresAt.After(now) {
			out = append(out, t)
		}
	}
	slices.SortFunc(out, func(a, b APIToken) int { return cmp.Compare(b.ID, a.ID) })
	return out
}

func (m *Memory) APITokenByHash(_ context.Context, tokenHash string, now time.Time) (APIToken, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	token, ok := m.apiTokens.tokens[tokenHash]
	if !ok || !token.ExpiresAt.After(now) {
		return APIToken{}, ErrNotFound
	}
	return token, nil
}

func (m *Memory) UseAPIToken(_ context.Context, id int64, now, expiresAt time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for hash, t := range m.apiTokens.tokens {
		if t.ID != id {
			continue
		}
		if now.After(t.LastUsedAt) {
			t.LastUsedAt = now
		}
		if expiresAt.After(t.ExpiresAt) {
			t.ExpiresAt = expiresAt
		}
		m.apiTokens.tokens[hash] = t
	}
	return nil
}

func (m *Memory) APITokensByUser(_ context.Context, userID int64, now time.Time) ([]APIToken, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.apiTokensLocked(userID, now), nil
}

func (m *Memory) DeleteAPIToken(_ context.Context, userID, id int64) (APIToken, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, t := range m.apiTokens.tokens {
		if t.ID == id && t.UserID == userID {
			m.dropAPITokensLocked(func(other APIToken) bool { return other.ID == id })
			return t, nil
		}
	}
	return APIToken{}, ErrNotFound
}

func (m *Memory) SaveAPIDevice(_ context.Context, device APIDevice) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if before := m.deviceLocked(device.UserID, device.ID); before != nil && !slices.ContainsFunc(device.Events, func(event string) bool { return !slices.Contains(before.Events, event) }) {
		device.RegisteredAt = before.RegisteredAt
	}
	m.apiTokens.devices = append(slices.DeleteFunc(m.apiTokens.devices, func(d APIDevice) bool {
		return d.TokenID == device.TokenID || d.Platform == device.Platform && d.PushToken == device.PushToken || d.UserID == device.UserID && d.ID == device.ID
	}), device)
	m.dropDeviceMessagesLocked()
	return nil
}

func (m *Memory) APIDevicesByUser(_ context.Context, userID int64) ([]APIDevice, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []APIDevice{}
	for _, d := range m.apiTokens.devices {
		if d.UserID == userID {
			out = append(out, d)
		}
	}
	slices.SortFunc(out, func(a, b APIDevice) int { return cmp.Compare(a.ID, b.ID) })
	return out, nil
}

func (m *Memory) DeleteAPIDevice(_ context.Context, userID int64, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	before := len(m.apiTokens.devices)
	m.apiTokens.devices = slices.DeleteFunc(m.apiTokens.devices, func(d APIDevice) bool { return d.UserID == userID && d.ID == id })
	if len(m.apiTokens.devices) == before {
		return ErrNotFound
	}
	m.dropDeviceMessagesLocked()
	return nil
}
