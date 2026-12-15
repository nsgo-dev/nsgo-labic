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

	"github.com/nsgo-dev/nsgo-labic/internal/config"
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
