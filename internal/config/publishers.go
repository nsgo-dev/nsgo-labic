package config

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"strings"
)

// Publisher binds a dedicated worker to one release connection. Only a digest belongs in server configuration.
type Publisher struct {
	Workspace  int64  `json:"workspace"`
	Repository int64  `json:"repository"`
	Directory  string `json:"directory"`
	Target     string `json:"target"`
	App        string `json:"app"`
	Digest     string `json:"sha256"`
}

func parsePublishers(raw string) ([]Publisher, error) {
	invalid := errors.New("LABIC_PUBLISHERS requires distinct token digests and explicit project scopes")
	var scopes []Publisher
	if json.Unmarshal([]byte(raw), &scopes) != nil || len(scopes) == 0 {
		return nil, invalid
	}
	seen := map[string]bool{}
	for _, p := range scopes {
		key, err := hex.DecodeString(p.Digest)
		if err != nil || len(key) != sha256.Size || seen[string(key)] || p.Workspace <= 0 || p.Repository <= 0 || p.App == "" || !fs.ValidPath(p.Directory) || strings.ContainsAny(p.Directory, "*?[\\") || p.Target != "ios" && p.Target != "android_arm64" {
			return nil, invalid
		}
		seen[string(key)] = true
	}
	return scopes, nil
}

func (b Builds) PublisherFor(header string) (Publisher, bool) {
	token, ok := strings.CutPrefix(header, "Bearer ")
	if ok && len(token) >= 32 {
		sum := sha256.Sum256([]byte(token))
		for _, p := range b.Publishers {
			key, _ := hex.DecodeString(p.Digest)
			if subtle.ConstantTimeCompare(key, sum[:]) == 1 {
				return p, true
			}
		}
	}
	return Publisher{}, false
}

func (b Builds) PublishesIn(workspace int64) bool {
	for _, p := range b.Publishers {
		if p.Workspace == workspace {
			return true
		}
	}
	return b.Publishing
}

func (b Builds) Publishes(workspace, repo int64, dir, target, app string) bool {
	for _, p := range b.Publishers {
		if p.Workspace == workspace && p.Repository == repo && p.Directory == dir && p.Target == target && p.App == app {
			return true
		}
	}
	return b.Publishing
}
