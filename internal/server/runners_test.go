package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/githubclient"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

var tokenPattern = regexp.MustCompile(`id="runner-token">([^<]+)<`)

func (h *harness) postFormBody(t *testing.T, path string, form url.Values) (*http.Response, string) {
	t.Helper()
	resp, err := h.client.PostForm(h.server.URL+path, form)
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp, string(body)
}

func (h *harness) createRunner(t *testing.T, repoID int64, label string) (string, int, string) {
	t.Helper()
	form := url.Values{
		"csrf":          {h.cookie(t, csrfCookie)},
		"repository_id": {strconv.FormatInt(repoID, 10)},
		"label":         {label},
	}
	resp, body := h.postFormBody(t, "/runners", form)
	match := tokenPattern.FindStringSubmatch(body)
	if resp.StatusCode != http.StatusOK || match == nil {
		t.Fatalf("create runner = %d, token found = %v", resp.StatusCode, match != nil)
	}
	return match[1], resp.StatusCode, body
}

func enrollRunner(t *testing.T, baseURL, token string) (int, enrollResponse) {
	t.Helper()
	payload, _ := json.Marshal(map[string]string{"token": token})
	resp, err := http.Post(baseURL+"/api/v1/enroll", "application/json", bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("enroll: %v", err)
	}
	defer resp.Body.Close()
	var out enrollResponse
	json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func heartbeat(t *testing.T, baseURL string, runnerID int64, agentToken, state string) int {
	t.Helper()
	payload, _ := json.Marshal(map[string]string{"state": state})
	req, err := http.NewRequest(http.MethodPost,
		baseURL+"/api/v1/runners/"+strconv.FormatInt(runnerID, 10)+"/heartbeat", bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+agentToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("heartbeat: %v", err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func prepareRunner(t *testing.T) (*harness, string, int64) {
	t.Helper()
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) {
		singleUser(t, gh)
	})
	h.login(t, "alice-code")
	h.connect(t, "10")
	token, _, _ := h.createRunner(t, 101, "labic-linux-x64")
	return h, token, 101
}

func TestCreateRunnerShowsTokenOnceAndStoresHash(t *testing.T) {
	h, token, _ := prepareRunner(t)

	if _, err := h.store.RunnerByTokenHash(context.Background(), hashToken(token)); err != nil {
		t.Fatalf("runner is not stored by hash: %v", err)
	}
	if _, err := h.store.RunnerByTokenHash(context.Background(), token); err == nil {
		t.Fatal("plaintext token is stored")
	}

	resp, body := h.get(t, "/dashboard")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("dashboard = %d", resp.StatusCode)
	}
	if bytes.Contains([]byte(body), []byte(token)) {
		t.Fatal("dashboard exposes the token again")
	}
}

func TestEnrollAndReuse(t *testing.T) {
	h, token, _ := prepareRunner(t)

	status, enrollment := enrollRunner(t, h.server.URL, token)
	if status != http.StatusOK {
		t.Fatalf("enroll = %d", status)
	}
	if enrollment.RunnerID == 0 || enrollment.AgentToken == "" || enrollment.RegistrationToken != "reg-acme/one" {
		t.Fatalf("enrollment = %+v", enrollment)
	}
	if enrollment.RepositoryURL != "https://github.com/acme/one" {
		t.Fatalf("repository url = %q", enrollment.RepositoryURL)
	}

	if status, _ := enrollRunner(t, h.server.URL, token); status != http.StatusUnauthorized {
		t.Fatalf("reused token = %d", status)
	}
	if status, _ := enrollRunner(t, h.server.URL, "not-a-token"); status != http.StatusUnauthorized {
		t.Fatalf("unknown token = %d", status)
	}
}

func TestEnrollExpiredToken(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) {
		cfg.RunnerTokenTTL = -time.Minute
		singleUser(t, gh)
	})
	h.login(t, "alice-code")
	h.connect(t, "10")
	token, _, _ := h.createRunner(t, 101, "labic-linux-x64")

	if status, _ := enrollRunner(t, h.server.URL, token); status != http.StatusGone {
		t.Fatalf("expired token = %d", status)
	}
}

func TestConcurrentEnrollOnlyOneWins(t *testing.T) {
	h, token, _ := prepareRunner(t)

	statuses := make([]int, 8)
	var wg sync.WaitGroup
	for i := range statuses {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			statuses[i], _ = enrollRunner(t, h.server.URL, token)
		}(i)
	}
	wg.Wait()

	ok := 0
	for _, status := range statuses {
		if status == http.StatusOK {
			ok++
		}
	}
	if ok != 1 {
		t.Fatalf("successful enrollments = %d, want 1 (%v)", ok, statuses)
	}
}

func TestHeartbeatLifecycle(t *testing.T) {
	h, token, _ := prepareRunner(t)
	_, enrollment := enrollRunner(t, h.server.URL, token)

	if code := heartbeat(t, h.server.URL, enrollment.RunnerID, enrollment.AgentToken, "running"); code != http.StatusNoContent {
		t.Fatalf("running heartbeat = %d", code)
	}
	if code := heartbeat(t, h.server.URL, enrollment.RunnerID, enrollment.AgentToken, "running"); code != http.StatusNoContent {
		t.Fatalf("keepalive = %d", code)
	}
	if code := heartbeat(t, h.server.URL, enrollment.RunnerID, enrollment.AgentToken, "completed"); code != http.StatusNoContent {
		t.Fatalf("completed heartbeat = %d", code)
	}
	if code := heartbeat(t, h.server.URL, enrollment.RunnerID, enrollment.AgentToken, "running"); code != http.StatusUnauthorized {
		t.Fatalf("completed runner accepted a heartbeat = %d", code)
	}
	if code := heartbeat(t, h.server.URL, enrollment.RunnerID, "wrong-token", "running"); code != http.StatusUnauthorized {
		t.Fatalf("wrong agent token = %d", code)
	}

	runner, err := h.store.RunnerByID(context.Background(), 1, enrollment.RunnerID)
	if err != nil || runner.State != store.RunnerCompleted {
		t.Fatalf("runner = %+v %v", runner, err)
	}
}

func TestRevokeRunner(t *testing.T) {
	h, token, _ := prepareRunner(t)
	_, enrollment := enrollRunner(t, h.server.URL, token)

	form := url.Values{"csrf": {h.cookie(t, csrfCookie)}}
	resp, _ := h.postFormBody(t, "/runners/"+strconv.FormatInt(enrollment.RunnerID, 10)+"/revoke", form)
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("revoke = %d", resp.StatusCode)
	}
	if code := heartbeat(t, h.server.URL, enrollment.RunnerID, enrollment.AgentToken, "running"); code != http.StatusUnauthorized {
		t.Fatalf("revoked runner heartbeat = %d", code)
	}
}

func TestRunnerQuota(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) {
		cfg.RunnerMaxActive = 1
		singleUser(t, gh)
	})
	h.login(t, "alice-code")
	h.connect(t, "10")
	h.createRunner(t, 101, "labic-linux-x64")

	form := url.Values{
		"csrf":          {h.cookie(t, csrfCookie)},
		"repository_id": {"101"},
		"label":         {"labic-linux-x64"},
	}
	resp, _ := h.postFormBody(t, "/runners", form)
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("quota = %d", resp.StatusCode)
	}
}

func TestRunnerCrossTenant(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) {
		singleUser(t, gh)
		gh.codes["bob-code"] = "bob-token"
		gh.users["bob-token"] = githubclient.User{ID: 2, Login: "bob", Name: "Bob"}
		gh.insts["bob-token"] = []githubclient.Installation{{ID: 20, AccountLogin: "bob"}}
		gh.repos["bob-token"] = map[int64][]githubclient.Repo{20: {{ID: 201, FullName: "bob/one"}}}
	})
	h.login(t, "alice-code")
	h.connect(t, "10")
	_, _, _ = h.createRunner(t, 101, "labic-linux-x64")

	h.logout(t)
	h.login(t, "bob-code")
	h.connect(t, "20")

	form := url.Values{"csrf": {h.cookie(t, csrfCookie)}}
	resp, _ := h.postFormBody(t, "/runners/1/revoke", form)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("cross-tenant revoke = %d", resp.StatusCode)
	}

	resp, body := h.get(t, "/dashboard")
	if resp.StatusCode != http.StatusOK || bytes.Contains([]byte(body), []byte("acme/one")) {
		t.Fatal("dashboard leaked another tenant's runner")
	}
}

func TestRunnerAuditTrail(t *testing.T) {
	h, token, _ := prepareRunner(t)
	_, enrollment := enrollRunner(t, h.server.URL, token)
	heartbeat(t, h.server.URL, enrollment.RunnerID, enrollment.AgentToken, "running")
	heartbeat(t, h.server.URL, enrollment.RunnerID, enrollment.AgentToken, "completed")

	resp, body := h.get(t, "/dashboard")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("dashboard = %d", resp.StatusCode)
	}
	for _, action := range []string{"runner_created", "runner_enrolled", "runner_started", "runner_completed"} {
		if !bytes.Contains([]byte(body), []byte(action)) {
			t.Fatalf("audit is missing %q", action)
		}
	}
}

func (h *harness) logout(t *testing.T) {
	t.Helper()
	form := url.Values{"csrf": {h.cookie(t, csrfCookie)}}
	if resp, _ := h.postFormBody(t, "/logout", form); resp.StatusCode != http.StatusFound {
		t.Fatalf("logout = %d", resp.StatusCode)
	}
}
