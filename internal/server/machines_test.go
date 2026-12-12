package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"sync"
	"testing"

	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/githubclient"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

var (
	machineTokenPattern = regexp.MustCompile(`id="machine-token">([^<]+)<`)
	machineIDPattern    = regexp.MustCompile(`machine #(\d+)`)
)

func (h *harness) createMachine(t *testing.T, name, labels string) (string, int64) {
	t.Helper()
	form := url.Values{
		"csrf":   {h.cookie(t, csrfCookie)},
		"name":   {name},
		"labels": {labels},
	}
	resp, body := h.postFormBody(t, "/machines", form)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create machine = %d", resp.StatusCode)
	}
	token := machineTokenPattern.FindStringSubmatch(body)
	id := machineIDPattern.FindStringSubmatch(body)
	if token == nil || id == nil {
		t.Fatalf("machine page is missing the token or the id")
	}
	machineID, err := strconv.ParseInt(id[1], 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return token[1], machineID
}

func (h *harness) createMachineRunner(t *testing.T, repoID, machineID int64) {
	t.Helper()
	form := url.Values{
		"csrf":          {h.cookie(t, csrfCookie)},
		"repository_id": {strconv.FormatInt(repoID, 10)},
		"label":         {"labic-linux-x64"},
		"machine_id":    {strconv.FormatInt(machineID, 10)},
	}
	resp, _ := h.postFormBody(t, "/runners", form)
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/dashboard" {
		t.Fatalf("machine runner = %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
}

func claimJob(t *testing.T, baseURL, token string) (int, enrollResponse) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, baseURL+"/api/v1/machines/jobs", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	defer resp.Body.Close()
	var out enrollResponse
	if resp.StatusCode == http.StatusOK {
		json.NewDecoder(resp.Body).Decode(&out)
	}
	return resp.StatusCode, out
}

func machineHarness(t *testing.T, edit func(*config.Config, *fakeGitHub)) (*harness, string, int64) {
	t.Helper()
	h := newHarness(t, edit)
	h.login(t, "alice-code")
	h.connect(t, "10")
	token, id := h.createMachine(t, "build-box-1", "linux,x64")
	return h, token, id
}

func TestMachineTokenAndRevoke(t *testing.T) {
	h, token, machineID := machineHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })

	if _, err := h.store.MachineByTokenHash(context.Background(), hashToken(token)); err != nil {
		t.Fatalf("machine is not stored by hash: %v", err)
	}
	if _, err := h.store.MachineByTokenHash(context.Background(), token); err == nil {
		t.Fatal("plaintext machine token is stored")
	}
	resp, body := h.get(t, "/dashboard")
	if resp.StatusCode != http.StatusOK || bytes.Contains([]byte(body), []byte(token)) {
		t.Fatal("dashboard exposes the machine token")
	}

	form := url.Values{"csrf": {h.cookie(t, csrfCookie)}}
	resp, _ = h.postFormBody(t, "/machines/"+strconv.FormatInt(machineID, 10)+"/revoke", form)
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("revoke machine = %d", resp.StatusCode)
	}
	if code, _ := claimJob(t, h.server.URL, token); code != http.StatusUnauthorized {
		t.Fatalf("revoked machine claimed a job: %d", code)
	}
}

func TestMachineRunnerLifecycle(t *testing.T) {
	h, token, machineID := machineHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	h.createMachineRunner(t, 101, machineID)

	code, job := claimJob(t, h.server.URL, token)
	if code != http.StatusOK || job.RunnerID == 0 || job.RegistrationToken != "reg-acme/one" {
		t.Fatalf("claim = %d %+v", code, job)
	}
	if job.RepositoryURL != "https://github.com/acme/one" {
		t.Fatalf("repository url = %q", job.RepositoryURL)
	}
	if code, _ := claimJob(t, h.server.URL, token); code != http.StatusNoContent {
		t.Fatalf("second claim = %d", code)
	}

	if code := heartbeat(t, h.server.URL, job.RunnerID, job.AgentToken, "running"); code != http.StatusNoContent {
		t.Fatalf("running = %d", code)
	}
	if code := heartbeat(t, h.server.URL, job.RunnerID, job.AgentToken, "completed"); code != http.StatusNoContent {
		t.Fatalf("completed = %d", code)
	}

	runner, err := h.store.RunnerByID(context.Background(), 1, job.RunnerID)
	if err != nil || runner.State != store.RunnerCompleted || runner.MachineName != "build-box-1" {
		t.Fatalf("runner = %+v %v", runner, err)
	}
}

func TestMachineClaimIsSingleWriter(t *testing.T) {
	h, token, machineID := machineHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	h.createMachineRunner(t, 101, machineID)
	h.createMachineRunner(t, 101, machineID)

	type result struct {
		code int
		id   int64
	}
	results := make([]result, 4)
	var wg sync.WaitGroup
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			code, job := claimJob(t, h.server.URL, token)
			results[i] = result{code: code, id: job.RunnerID}
		}(i)
	}
	wg.Wait()

	claimed := map[int64]bool{}
	for _, r := range results {
		if r.code == http.StatusOK {
			if claimed[r.id] {
				t.Fatalf("runner %d claimed twice", r.id)
			}
			claimed[r.id] = true
		}
	}
	if len(claimed) != 2 {
		t.Fatalf("claimed = %v (%+v)", claimed, results)
	}
}

func TestRevokeMachineRevokesRunners(t *testing.T) {
	h, token, machineID := machineHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	h.createMachineRunner(t, 101, machineID)
	_, job := claimJob(t, h.server.URL, token)

	form := url.Values{"csrf": {h.cookie(t, csrfCookie)}}
	resp, _ := h.postFormBody(t, "/machines/"+strconv.FormatInt(machineID, 10)+"/revoke", form)
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("revoke = %d", resp.StatusCode)
	}
	if code := heartbeat(t, h.server.URL, job.RunnerID, job.AgentToken, "running"); code != http.StatusUnauthorized {
		t.Fatalf("runner survived machine revocation: %d", code)
	}
}

func TestMachineCrossTenant(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) {
		singleUser(t, gh)
		gh.codes["bob-code"] = "bob-token"
		gh.users["bob-token"] = githubclient.User{ID: 2, Login: "bob", Name: "Bob"}
		gh.insts["bob-token"] = []githubclient.Installation{{ID: 20, AccountLogin: "bob"}}
		gh.repos["bob-token"] = map[int64][]githubclient.Repo{20: {{ID: 201, FullName: "bob/one"}}}
	})
	h.login(t, "alice-code")
	h.connect(t, "10")
	_, machineID := h.createMachine(t, "alice-box", "linux")

	h.logout(t)
	h.login(t, "bob-code")
	h.connect(t, "20")

	form := url.Values{"csrf": {h.cookie(t, csrfCookie)}}
	resp, _ := h.postFormBody(t, "/machines/"+strconv.FormatInt(machineID, 10)+"/revoke", form)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("cross-tenant machine revoke = %d", resp.StatusCode)
	}
	resp, body := h.get(t, "/dashboard")
	if resp.StatusCode != http.StatusOK || bytes.Contains([]byte(body), []byte("alice-box")) {
		t.Fatal("dashboard leaked another tenant's machine")
	}
}

func TestMachineAudit(t *testing.T) {
	h, token, machineID := machineHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	h.createMachineRunner(t, 101, machineID)
	claimJob(t, h.server.URL, token)

	resp, body := h.get(t, "/dashboard")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("dashboard = %d", resp.StatusCode)
	}
	for _, action := range []string{"machine_created", "runner_created", "runner_enrolled"} {
		if !bytes.Contains([]byte(body), []byte(action)) {
			t.Fatalf("audit is missing %q", action)
		}
	}

	form := url.Values{"csrf": {h.cookie(t, csrfCookie)}}
	h.postFormBody(t, "/machines/"+strconv.FormatInt(machineID, 10)+"/revoke", form)
	_, body = h.get(t, "/dashboard")
	if !bytes.Contains([]byte(body), []byte("machine_revoked")) {
		t.Fatal("audit is missing machine_revoked")
	}
}

func TestMachineValidation(t *testing.T) {
	h, _, _ := machineHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	form := url.Values{
		"csrf":   {h.cookie(t, csrfCookie)},
		"name":   {"bad/name"},
		"labels": {"linux"},
	}
	resp, _ := h.postFormBody(t, "/machines", form)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad name = %d", resp.StatusCode)
	}
	form.Set("name", "good-box")
	form.Set("labels", "bad_label")
	resp, _ = h.postFormBody(t, "/machines", form)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad labels = %d", resp.StatusCode)
	}
}
