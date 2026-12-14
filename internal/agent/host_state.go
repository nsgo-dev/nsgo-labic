package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

const hostStateFile = "agent.json"

// HostState is the durable identity of one enrolled host.
type HostState struct {
	AgentID    int64  `json:"agent_id"`
	AgentToken string `json:"agent_token"`
	Name       string `json:"name"`
}

func hostStatePath(dir string) string {
	return filepath.Join(dir, hostStateFile)
}

// LoadHostState reads the state file. The file must stay private because it
// holds the long-lived agent token.
func LoadHostState(dir string) (HostState, error) {
	path := hostStatePath(dir)
	info, err := os.Stat(path)
	if err != nil {
		return HostState{}, err
	}
	if info.Mode().Perm()&0o077 != 0 {
		if err := os.Chmod(path, 0o600); err != nil {
			return HostState{}, fmt.Errorf("state file permissions: %w", err)
		}
	}
	body, err := os.ReadFile(path)
	if err != nil {
		return HostState{}, err
	}
	var state HostState
	if err := json.Unmarshal(body, &state); err != nil {
		return HostState{}, fmt.Errorf("parse agent state: %w", err)
	}
	if state.AgentID <= 0 || state.AgentToken == "" {
		return HostState{}, errors.New("agent state is incomplete")
	}
	return state, nil
}

// SaveHostState writes the state file with owner-only permissions.
func SaveHostState(dir string, state HostState) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return err
	}
	body, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	path := hostStatePath(dir)
	if err := os.WriteFile(path, body, 0o600); err != nil {
		return err
	}
	return os.Chmod(path, 0o600)
}
