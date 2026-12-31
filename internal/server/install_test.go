package server

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nsgo-dev/nsgo-labic/internal/config"
)

func TestInstallScriptsAndAgentArtifacts(t *testing.T) {
	dist := t.TempDir()
	payload := []byte("fake-agent-binary")
	if err := os.MkdirAll(filepath.Join(dist, "darwin-arm64"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dist, "darwin-arm64", "labic-agent"), payload, 0o755); err != nil {
		t.Fatal(err)
	}
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) {
		singleUser(t, gh)
		cfg.AgentDistDir = dist
	})

	resp, sh := h.get(t, "/install.sh")
	if resp.StatusCode != 200 || !strings.Contains(resp.Header.Get("Content-Type"), "shellscript") {
		t.Fatalf("install.sh = %d %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	for _, want := range []string{"--token", "Enrollment token:", "--runner-dir", "--monitor-only", "sha256", "config.sh"} {
		if !strings.Contains(sh, want) {
			t.Fatalf("install.sh is missing %q", want)
		}
	}

	resp, ps1 := h.get(t, "/install.ps1")
	if resp.StatusCode != 200 || !strings.Contains(resp.Header.Get("Content-Type"), "text/plain") {
		t.Fatalf("install.ps1 = %d %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	for _, want := range []string{"param(", "Read-Host", "-RunnerDir", "-MonitorOnly", "Get-FileHash"} {
		if !strings.Contains(ps1, want) {
			t.Fatalf("install.ps1 is missing %q", want)
		}
	}

	resp, binary := h.get(t, "/labic-agent/darwin-arm64/labic-agent")
	if resp.StatusCode != 200 || binary != string(payload) {
		t.Fatalf("agent binary = %d len %d", resp.StatusCode, len(binary))
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/octet-stream" {
		t.Fatalf("agent content type = %q", ct)
	}

	sum := sha256.Sum256(payload)
	resp, digest := h.get(t, "/labic-agent/darwin-arm64/sha256")
	if resp.StatusCode != 200 || !strings.HasPrefix(digest, hex.EncodeToString(sum[:])) {
		t.Fatalf("sha256 = %d %q", resp.StatusCode, digest)
	}

	for _, path := range []string{
		"/labic-agent/linux-amd64/labic-agent",
		"/labic-agent/not-a-target/labic-agent",
		"/labic-agent/..%2F..%2Fetc/labic-agent",
	} {
		if resp, _ := h.get(t, path); resp.StatusCode != http.StatusNotFound {
			t.Fatalf("%s = %d", path, resp.StatusCode)
		}
	}
}

func TestAgentArtifactsNeedDistDir(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	resp, body := h.get(t, "/labic-agent/darwin-arm64/labic-agent")
	if resp.StatusCode != http.StatusNotFound || !strings.Contains(body, "not published") {
		t.Fatalf("unconfigured dist = %d %q", resp.StatusCode, body)
	}
}

func TestAgentPageShowsInstallerCommands(t *testing.T) {
	h := repoHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	resp, body := h.postFormBody(t, "/agent-tokens", url.Values{"csrf": {h.cookie(t, csrfCookie)}})
	if resp.StatusCode != 200 {
		t.Fatalf("agent token page = %d", resp.StatusCode)
	}
	match := layoutAgentTokenPattern.FindStringSubmatch(body)
	if match == nil {
		t.Fatal("agent token page has no token")
	}
	token := match[1]
	for _, want := range []string{
		`id="agent-command"`,
		`id="agent-command-windows"`,
		"/install.sh | sh -s -- --url",
		"/install.ps1",
		"--labels labic-linux-x64 --max-jobs 1",
		"-Labels labic-linux-x64 -MaxJobs 1",
		"Asked for when left out",
		token,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("agent page is missing %q", want)
		}
	}
	if strings.Contains(body, "--register-token") {
		t.Fatal("agent page still shows the manual register-token command")
	}
}
