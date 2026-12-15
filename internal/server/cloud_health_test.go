package server

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

func connectGCPWithNetwork(t *testing.T, h *harness, network, subnet string) int64 {
	t.Helper()
	form := url.Values{
		"csrf":         {h.cookie(t, csrfCookie)},
		"name":         {"gcp-builder"},
		"project":      {"demo-project"},
		"zone":         {"us-central1-a"},
		"machine_type": {"e2-standard-4"},
		"image":        {"projects/demo-project/global/images/labic-runner"},
		"network":      {network},
		"subnet":       {subnet},
		"credentials":  {`{"type":"service_account","client_email":"labic@demo.iam.gserviceaccount.com","private_key":"-----BEGIN PRIVATE KEY-----\nMIIB\n-----END PRIVATE KEY-----\n"}`},
	}
	resp, _ := h.postFormBody(t, "/cloud/gcp", form)
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("connect gcp = %d", resp.StatusCode)
	}
	accounts, err := h.store.CloudAccountsByUser(context.Background(), 1)
	if err != nil || len(accounts) == 0 {
		t.Fatalf("accounts = %v err = %v", accounts, err)
	}
	return accounts[0].ID
}

func TestCloudHostCustomNetworkAndEnrollmentHealth(t *testing.T) {
	h := gcpHarness(t)
	ctx := context.Background()
	accountID := connectGCPWithNetwork(t, h, "projects/demo-project/global/networks/custom", "default")
	if resp := h.provisionCloudHost(t, accountID, "labic-linux-x64", 1); resp.StatusCode != http.StatusFound {
		t.Fatalf("provision = %d", resp.StatusCode)
	}
	spec := h.gcp.created[0]
	if spec.Network != "projects/demo-project/global/networks/custom" || spec.Subnet != "default" {
		t.Fatalf("spec network = %q subnet = %q", spec.Network, spec.Subnet)
	}
	// The default fake instance status is RUNNING and the agent never enrolled.
	marked, err := h.app.CheckCloudHosts(ctx, time.Now().Add(11*time.Minute))
	if err != nil || marked != 1 {
		t.Fatalf("marked = %d err = %v", marked, err)
	}
	agents, _ := h.store.AgentsByUser(ctx, 1)
	if len(agents) != 1 || !strings.Contains(agents[0].ProvisionError, "has not enrolled") {
		t.Fatalf("agent provision error = %+v", agents)
	}
	events, _ := h.store.AuditByUser(ctx, 1, 20)
	found := false
	for _, event := range events {
		if event.Action == "cloud_host_unhealthy" {
			found = true
		}
	}
	if !found {
		t.Fatal("cloud_host_unhealthy audit is missing")
	}
	_, body := h.get(t, "/dashboard")
	if !strings.Contains(body, "has not enrolled") || !strings.Contains(body, "docs/gcp.md") {
		t.Fatal("dashboard does not show the health error and troubleshooting link")
	}
	// The marked host is not checked again until it enrolls.
	if marked, _ := h.app.CheckCloudHosts(ctx, time.Now().Add(12*time.Minute)); marked != 0 {
		t.Fatalf("marked again = %d", marked)
	}
	// Enrollment clears the provisioning error.
	agentID := h.enrollCloudHost(t, 0, []string{"labic-linux-x64"}, 1)
	record, err := h.store.AgentRecord(ctx, agentID)
	if err != nil || record.ProvisionError != "" {
		t.Fatalf("after enroll = %+v err = %v", record, err)
	}
}

func TestCloudHostHealthReportsStoppedInstance(t *testing.T) {
	h := gcpHarness(t)
	accountID := h.connectGCP(t)
	if resp := h.provisionCloudHost(t, accountID, "labic-linux-x64", 1); resp.StatusCode != http.StatusFound {
		t.Fatalf("provision = %d", resp.StatusCode)
	}
	h.gcp.instanceStatus = "TERMINATED"
	if marked, err := h.app.CheckCloudHosts(context.Background(), time.Now().Add(11*time.Minute)); err != nil || marked != 1 {
		t.Fatalf("marked = %d err = %v", marked, err)
	}
	agents, _ := h.store.AgentsByUser(context.Background(), 1)
	if len(agents) != 1 || !strings.Contains(agents[0].ProvisionError, "instance is terminated") {
		t.Fatalf("provision error = %+v", agents)
	}
}

func TestCloudAccountRejectsBadNetwork(t *testing.T) {
	h := gcpHarness(t)
	form := url.Values{
		"csrf":        {h.cookie(t, csrfCookie)},
		"name":        {"gcp-builder"},
		"project":     {"demo-project"},
		"zone":        {"us-central1-a"},
		"network":     {"bad network name"},
		"image":       {"projects/demo/global/images/runner"},
		"credentials": {`{"type":"service_account"}`},
	}
	resp, _ := h.postFormBody(t, "/cloud/gcp", form)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad network = %d", resp.StatusCode)
	}
}
