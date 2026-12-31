package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/githubclient"
)

func (h *harness) provisionCloudHost(t *testing.T, accountID int64, labels string, maxJobs int) *http.Response {
	t.Helper()
	form := url.Values{
		"csrf":     {h.cookie(t, csrfCookie)},
		"labels":   {labels},
		"max_jobs": {strconv.Itoa(maxJobs)},
	}
	resp, _ := h.postFormBody(t, "/cloud/gcp/"+strconv.FormatInt(accountID, 10)+"/hosts", form)
	return resp
}

func (h *harness) enrollCloudHost(t *testing.T, specIndex int, labels []string, maxJobs int) int64 {
	t.Helper()
	token := h.gcp.created[specIndex].Metadata["labic-enroll-token"]
	if token == "" {
		t.Fatal("instance metadata has no enrollment token")
	}
	payload := testAgentProfile()
	payload.Token = token
	payload.Labels = labels
	payload.MaxJobs = maxJobs
	resp, body := h.postAgentJSON(t, "/api/v1/agent-enroll", "", payload)
	if resp.StatusCode != 200 {
		t.Fatalf("cloud enroll = %d: %s", resp.StatusCode, body)
	}
	var out agentEnrollResponse
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatal(err)
	}
	return out.AgentID
}

func TestCloudHostProvisionEnrollAndRevoke(t *testing.T) {
	h := gcpHarness(t)
	ctx := context.Background()
	accountID := h.connectGCP(t)

	resp := h.provisionCloudHost(t, accountID, "labic-linux-x64", 2)
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("provision host = %d", resp.StatusCode)
	}
	if len(h.gcp.created) != 1 {
		t.Fatalf("instances = %d", len(h.gcp.created))
	}
	spec := h.gcp.created[0]
	if spec.Project != "demo-project" || spec.Metadata["labic-url"] == "" ||
		spec.Metadata["labic-enroll-token"] == "" || spec.Metadata["labic-labels"] != "labic-linux-x64" ||
		spec.Metadata["labic-max-jobs"] != "2" {
		t.Fatalf("spec metadata = %+v", spec.Metadata)
	}
	if !spec.PublicAddress {
		t.Fatal("a host on the user's own network lost its public address")
	}
	script := spec.Metadata["startup-script"]
	if !strings.Contains(script, "/install.sh") || !strings.Contains(script, "--token") ||
		!strings.Contains(script, "--runner-dir /opt/actions-runner") || !strings.Contains(script, "--max-jobs 2") {
		t.Fatalf("startup script = %q", script)
	}

	agents, err := h.store.AgentsByUser(ctx, 1)
	if err != nil || len(agents) != 1 {
		t.Fatalf("agents = %+v err = %v", agents, err)
	}
	placeholder := agents[0]
	if placeholder.Source != "cloud" || placeholder.CloudAccountID == nil || *placeholder.CloudAccountID != accountID ||
		placeholder.InstanceName != spec.Name || placeholder.MaxJobs != 2 || placeholder.Labels != "labic-linux-x64" {
		t.Fatalf("placeholder = %+v", placeholder)
	}

	agentID := h.enrollCloudHost(t, 0, []string{"labic-linux-x64"}, 2)
	if agentID != placeholder.ID {
		t.Fatalf("enrolled agent id = %d, want placeholder %d", agentID, placeholder.ID)
	}
	enrolled, err := h.store.AgentRecord(ctx, agentID)
	if err != nil {
		t.Fatal(err)
	}
	if enrolled.Source != "cloud" || enrolled.Name != "alice-box" || enrolled.CloudAccountID == nil ||
		*enrolled.CloudAccountID != accountID || enrolled.InstanceName != spec.Name || enrolled.OS != "linux" {
		t.Fatalf("enrolled = %+v", enrolled)
	}

	// Revoking the cloud account while the host is open is refused.
	form := url.Values{"csrf": {h.cookie(t, csrfCookie)}}
	resp, _ = h.postFormBody(t, "/cloud/gcp/"+strconv.FormatInt(accountID, 10)+"/revoke", form)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("revoke cloud account with open host = %d", resp.StatusCode)
	}

	// Revoking the agent deletes the instance and then the account can go.
	resp, _ = h.postFormBody(t, "/agents/"+strconv.FormatInt(agentID, 10)+"/revoke", form)
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("revoke agent = %d", resp.StatusCode)
	}
	if len(h.gcp.deleted) != 1 || h.gcp.deleted[0] != spec.Name {
		t.Fatalf("deleted instances = %+v", h.gcp.deleted)
	}
	revoked, err := h.store.AgentRecord(ctx, agentID)
	if err != nil || revoked.RevokedAt == nil || revoked.CleanupFailed {
		t.Fatalf("revoked agent = %+v err = %v", revoked, err)
	}
	resp, _ = h.postFormBody(t, "/cloud/gcp/"+strconv.FormatInt(accountID, 10)+"/revoke", form)
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("revoke cloud account = %d", resp.StatusCode)
	}
}

func TestCloudAgentCleanupFailureAndRetry(t *testing.T) {
	h := gcpHarness(t)
	ctx := context.Background()
	accountID := h.connectGCP(t)
	if resp := h.provisionCloudHost(t, accountID, "labic-linux-x64", 1); resp.StatusCode != http.StatusFound {
		t.Fatalf("provision = %d", resp.StatusCode)
	}
	agentID := h.enrollCloudHost(t, 0, []string{"labic-linux-x64"}, 1)
	h.gcp.deleteErr = errors.New("permission denied")

	form := url.Values{"csrf": {h.cookie(t, csrfCookie)}}
	resp, _ := h.postFormBody(t, "/agents/"+strconv.FormatInt(agentID, 10)+"/revoke", form)
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("revoke agent = %d", resp.StatusCode)
	}
	agent, err := h.store.AgentRecord(ctx, agentID)
	if err != nil || !agent.CleanupFailed {
		t.Fatalf("cleanup_failed = %+v err = %v", agent, err)
	}
	if _, body := h.get(t, "/dashboard"); !strings.Contains(body, "Retry cleanup") {
		t.Fatal("dashboard has no retry cleanup action")
	}

	h.gcp.deleteErr = nil
	resp, _ = h.postFormBody(t, "/agents/"+strconv.FormatInt(agentID, 10)+"/cleanup", form)
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("retry cleanup = %d", resp.StatusCode)
	}
	agent, err = h.store.AgentRecord(ctx, agentID)
	if err != nil || agent.CleanupFailed {
		t.Fatalf("cleanup flag after retry = %+v err = %v", agent, err)
	}
	if len(h.gcp.deleted) != 1 {
		t.Fatalf("deleted = %+v", h.gcp.deleted)
	}
}

func TestCloudProvisionFailureRevokesPlaceholder(t *testing.T) {
	h := gcpHarness(t)
	accountID := h.connectGCP(t)
	h.gcp.createErr = errors.New("quota exceeded")

	resp := h.provisionCloudHost(t, accountID, "labic-linux-x64", 1)
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("provision failure = %d", resp.StatusCode)
	}
	if agents, _ := h.store.AgentsByUser(context.Background(), 1); len(agents) != 0 {
		t.Fatalf("failed provision left an open agent: %+v", agents)
	}
}

func (h *harness) enrollCloudHostReturningToken(t *testing.T, specIndex int) agentEnrollResponse {
	t.Helper()
	token := h.gcp.created[specIndex].Metadata["labic-enroll-token"]
	if token == "" {
		t.Fatal("instance metadata has no enrollment token")
	}
	payload := testAgentProfile()
	payload.Token = token
	payload.Labels = []string{"labic-linux-x64"}
	payload.MaxJobs = 1
	resp, body := h.postAgentJSON(t, "/api/v1/agent-enroll", "", payload)
	if resp.StatusCode != 200 {
		t.Fatalf("cloud enroll = %d: %s", resp.StatusCode, body)
	}
	var out agentEnrollResponse
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestCloudHostStopAndStart(t *testing.T) {
	h := gcpHarness(t)
	ctx := context.Background()
	accountID := h.connectGCP(t)
	if resp := h.provisionCloudHost(t, accountID, "labic-linux-x64", 1); resp.StatusCode != http.StatusFound {
		t.Fatalf("provision = %d", resp.StatusCode)
	}
	enrollment := h.enrollCloudHostReturningToken(t, 0)
	agentID := enrollment.AgentID
	instanceName := h.gcp.created[0].Name
	agentPath := "/agents/" + strconv.FormatInt(agentID, 10) + "/cloud/"

	_, dashboard := h.get(t, "/agents")
	for _, action := range []string{agentPath + "stop", agentPath + "start"} {
		if !strings.Contains(dashboard, `action="`+action+`"`) {
			t.Fatalf("dashboard is missing %s form", action)
		}
	}
	if !strings.Contains(dashboard, `name="csrf"`) {
		t.Fatal("dashboard cloud host forms have no CSRF input")
	}

	conn, _, err := h.dialAgent(t, enrollment.AgentToken)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.CloseNow()
	go func() {
		for {
			if _, _, err := conn.Read(context.Background()); err != nil {
				return
			}
		}
	}()
	deadline := time.Now().Add(2 * time.Second)
	for {
		agents, _ := h.agentsAPI(t)
		if len(agents) == 1 && agents[0].Online {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("cloud agent never became online")
		}
		time.Sleep(10 * time.Millisecond)
	}

	form := url.Values{"csrf": {h.cookie(t, csrfCookie)}}
	resp, _ := h.postFormBody(t, agentPath+"stop", form)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/agents" {
		t.Fatalf("stop = %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if len(h.gcp.stopped) != 1 || h.gcp.stopped[0] != instanceName {
		t.Fatalf("stopped = %+v", h.gcp.stopped)
	}
	agents, _ := h.agentsAPI(t)
	if len(agents) != 1 || agents[0].Online {
		t.Fatalf("stopped agent still online: %+v", agents)
	}
	_, dashboard = h.get(t, "/agents")
	_, history := h.get(t, "/events")
	if !strings.Contains(dashboard, `<span class="word">Offline</span>`) || !strings.Contains(history, "Cloud host stopped") {
		t.Fatal("the pages do not show the stopped agent offline with an event")
	}

	resp, _ = h.postFormBody(t, agentPath+"start", form)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/agents" {
		t.Fatalf("start = %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if len(h.gcp.started) != 1 || h.gcp.started[0] != instanceName {
		t.Fatalf("started = %+v", h.gcp.started)
	}
	_, history = h.get(t, "/events")
	if !strings.Contains(history, "Cloud host started") {
		t.Fatal("the events do not say that the host was started")
	}
	events, err := h.store.AuditByUser(ctx, 1, 20)
	if err != nil {
		t.Fatal(err)
	}
	subject := "agent:" + strconv.FormatInt(agentID, 10)
	foundStopped, foundStarted := false, false
	for _, event := range events {
		if event.Action == "cloud_host_stopped" && event.Subject == subject {
			foundStopped = true
		}
		if event.Action == "cloud_host_started" && event.Subject == subject {
			foundStarted = true
		}
	}
	if !foundStopped || !foundStarted {
		t.Fatalf("audit events missing: %+v", events)
	}
}

func TestCloudHostStopStartFailuresAndValidation(t *testing.T) {
	h := gcpHarness(t)
	accountID := h.connectGCP(t)
	if resp := h.provisionCloudHost(t, accountID, "labic-linux-x64", 1); resp.StatusCode != http.StatusFound {
		t.Fatalf("provision = %d", resp.StatusCode)
	}
	agentID := h.enrollCloudHost(t, 0, []string{"labic-linux-x64"}, 1)
	path := "/agents/" + strconv.FormatInt(agentID, 10) + "/cloud/"
	form := url.Values{"csrf": {h.cookie(t, csrfCookie)}}

	// Missing CSRF is rejected.
	resp, _ := h.postFormBody(t, path+"stop", url.Values{"csrf": {"wrong"}})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("bad csrf stop = %d", resp.StatusCode)
	}

	// GCP errors return 502, show a page error, and never leak credentials.
	h.gcp.stopErr = errors.New("permission denied for secret-credential-token")
	resp, body := h.postFormBody(t, path+"stop", form)
	if resp.StatusCode != http.StatusBadGateway || !strings.Contains(body, "GCP did not stop the instance") {
		t.Fatalf("stop failure = %d: %s", resp.StatusCode, body)
	}
	if strings.Contains(body, "secret-credential-token") || strings.Contains(body, "private_key") {
		t.Fatal("error page leaked credential details")
	}
	h.gcp.stopErr = nil
	h.gcp.startErr = errors.New("permission denied for secret-credential-token")
	resp, body = h.postFormBody(t, path+"start", form)
	if resp.StatusCode != http.StatusBadGateway || !strings.Contains(body, "GCP did not start the instance") {
		t.Fatalf("start failure = %d: %s", resp.StatusCode, body)
	}
	if strings.Contains(body, "secret-credential-token") || strings.Contains(body, "private_key") {
		t.Fatal("error page leaked credential details")
	}
	h.gcp.startErr = nil

	// A non-cloud agent is rejected with 400.
	token := h.createAgentToken(t)
	nonCloud := h.enrollAgent(t, token)
	resp, _ = h.postFormBody(t, "/agents/"+strconv.FormatInt(nonCloud.AgentID, 10)+"/cloud/stop", form)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("non-cloud stop = %d", resp.StatusCode)
	}
	_, dashboard := h.get(t, "/dashboard")
	if strings.Contains(dashboard, "/agents/"+strconv.FormatInt(nonCloud.AgentID, 10)+"/cloud/stop") {
		t.Fatal("non-cloud agent shows a cloud stop action")
	}

	// Unknown agents return 404.
	resp, _ = h.postFormBody(t, "/agents/99999/cloud/start", form)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown agent start = %d", resp.StatusCode)
	}

	// Another user cannot stop this cloud host.
	h.github.codes["bob-code"] = "bob-token"
	h.github.users["bob-token"] = githubclient.User{ID: 2, Login: "bob", Name: "Bob"}
	h.github.insts["bob-token"] = []githubclient.Installation{{ID: 20, AccountLogin: "bob"}}
	h.github.repos["bob-token"] = map[int64][]githubclient.Repo{
		20: {{ID: 201, FullName: "bob/one"}},
	}
	h.logout(t)
	h.login(t, "bob-code")
	h.connect(t, "20")
	resp, _ = h.postFormBody(t, path+"stop", form)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("cross-tenant stop = %d", resp.StatusCode)
	}
	if len(h.gcp.stopped) != 0 || len(h.gcp.started) != 0 {
		t.Fatalf("rejected actions reached GCP: stopped=%+v started=%+v", h.gcp.stopped, h.gcp.started)
	}
}

func TestCloudHostProvisioningStaysHiddenWhenDisabled(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) {
		singleUser(t, gh)
		cfg.CloudEnabled = false
		cfg.GCP.AgentBootstrapURL = ""
	})
	h.login(t, "alice-code")
	h.connect(t, "10")
	resp, _ := h.postFormBody(t, "/cloud/gcp/1/hosts", url.Values{"csrf": {h.cookie(t, csrfCookie)}})
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("disabled provision route = %d", resp.StatusCode)
	}
	_, body := h.get(t, "/dashboard")
	if strings.Contains(body, "Provision host") {
		t.Fatal("dashboard shows provisioning while the cloud toggle is off")
	}
}
