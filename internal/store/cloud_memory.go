package store

import (
	"context"
	"sort"
	"time"
)

func (m *Memory) CreateCloudAccount(_ context.Context, userID int64, name, project, zone, machineType, image, network, subnet string, ciphertext []byte, now time.Time) (CloudAccount, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	account := &CloudAccount{
		ID:              m.id(),
		UserID:          userID,
		Provider:        "gcp",
		Name:            name,
		Project:         project,
		Zone:            zone,
		MachineType:     machineType,
		Image:           image,
		Network:         network,
		Subnet:          subnet,
		CreatedAt:       now,
		LastValidatedAt: &now,
	}
	m.cloudAccounts[account.ID] = account
	m.cloudSecrets[account.ID] = append([]byte(nil), ciphertext...)
	return *account, nil
}

func (m *Memory) UpdateCloudAccount(_ context.Context, userID, id int64, name, project, zone, machineType, image, network, subnet string, ciphertext []byte, now time.Time) (CloudAccount, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	account, ok := m.cloudAccounts[id]
	if !ok || account.UserID != userID || !account.IsOpen() {
		return CloudAccount{}, ErrNotFound
	}
	account.Name = name
	account.Project = project
	account.Zone = zone
	account.MachineType = machineType
	account.Image = image
	account.Network = network
	account.Subnet = subnet
	account.LastValidatedAt = &now
	m.cloudSecrets[id] = append([]byte(nil), ciphertext...)
	return *account, nil
}

func (m *Memory) CloudAccountsByUser(_ context.Context, userID int64) ([]CloudAccount, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []CloudAccount{}
	for _, account := range m.cloudAccounts {
		if account.UserID == userID {
			out = append(out, *account)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	return out, nil
}

func (m *Memory) CloudAccountByID(_ context.Context, userID, id int64) (CloudAccount, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	account, ok := m.cloudAccounts[id]
	if !ok || account.UserID != userID || !account.IsOpen() {
		return CloudAccount{}, ErrNotFound
	}
	return *account, nil
}

func (m *Memory) CloudAccountCredentials(_ context.Context, userID, id int64) (CloudAccount, []byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	account, ok := m.cloudAccounts[id]
	if !ok || account.UserID != userID || !account.IsOpen() {
		return CloudAccount{}, nil, ErrNotFound
	}
	return *account, append([]byte(nil), m.cloudSecrets[id]...), nil
}

func (m *Memory) RevokeCloudAccount(_ context.Context, userID, id int64, now time.Time) (CloudAccount, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	account, ok := m.cloudAccounts[id]
	if !ok || account.UserID != userID || !account.IsOpen() {
		return CloudAccount{}, ErrNotFound
	}
	account.RevokedAt = &now
	delete(m.cloudSecrets, id)
	return *account, nil
}
