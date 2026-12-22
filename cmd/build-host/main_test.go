package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestNewHost(t *testing.T) {
	dir := t.TempDir()
	token, empty := filepath.Join(dir, "token"), filepath.Join(dir, "empty")
	for path, body := range map[string]string{token: "secret\n", empty: "\n"} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name, url, token string
		slots            int
		driver, image    string
		ok               bool
	}{
		{"tart", "https://cloud.test", token, 2, "tart", "image", true},
		{"docker", "https://cloud.test", token, 8, "docker", "image", true},
		{"local process", "http://127.0.0.1:8080", token, 1, "process", "", true},
		{"plain http", "http://cloud.test", token, 1, "tart", "image", false},
		{"no address", "", token, 1, "tart", "image", false},
		{"no token", "https://cloud.test", "", 1, "tart", "image", false},
		{"empty token", "https://cloud.test", empty, 1, "tart", "image", false},
		{"three Mac machines", "https://cloud.test", token, 3, "tart", "image", false},
		{"no slots", "https://cloud.test", token, 0, "tart", "image", false},
		{"no image", "https://cloud.test", token, 1, "docker", "", false},
		{"unknown driver", "https://cloud.test", token, 1, "vm", "image", false},
	} {
		host, err := newHost(tc.url, tc.token, tc.slots, tc.driver, tc.image, nil, "labic-build-runner")
		if (err == nil) != tc.ok {
			t.Errorf("%s: %v", tc.name, err)
		}
		if err == nil && host.Token != "secret" {
			t.Errorf("%s: token = %q", tc.name, host.Token)
		}
	}
}
