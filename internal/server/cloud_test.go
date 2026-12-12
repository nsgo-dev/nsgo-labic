package server

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"testing"

	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/githubclient"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

func (h *harness) connectGCP(t *testing.T) int64 {
	t.Helper()
	form := url.Values{
		"csrf":         {h.cookie(t, csrfCookie)},
		"name":         {"gcp-builder"},
		"project":      {"demo-project"},
		"zone":         {"us-central1-a"},
		"machine_type": {"e2-standard-4"},
		"image":        {"projects/demo-project/global/images/labic-runner"},
		"credentials":  {`{"type":"service_account","client_email":"labic@demo.iam.gserviceaccount.com","private_key":"-----BEGIN PRIVATE KEY-----\nMIIB\n-----END PRIVATE KEY-----\n"}`},
	}
	resp, _ := h.postFormBody(t, "/cloud/gcp", form)
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("connect gcp = %d", resp.StatusCode)
	}
	accounts, err := h.store.CloudAccountsByUser(context.Background(), 1)
	if err != nil || len(accounts) != 1 {
		t.Fatalf("accounts = %v %v", accounts, err)
	}
	return accounts[0].ID
}

func gcpHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	h.login(t, "alice-code")
	h.connect(t, "10")
	return h
}

func (h *harness) createCloudRunner(t *testing.T, accountID int64) *http.Response {
	t.Helper()
	form := url.Values{
		"csrf":          {h.cookie(t, csrfCookie)},
		"repository_id": {"101"},
		"label":         {"labic-linux-x64"},
		"machine_id":    {"gcp:" + strconv.FormatInt(accountID, 10)},
	}
	resp, _ := h.postFormBody(t, "/runners", form)
	return resp
}

func TestGCPValidationFailureSavesNothing(t *testing.T) {
	h := gcpHarness(t)
	h.gcp.validateErr = errors.New("bad credentials")

	resp, _ := h.postFormBody(t, "/cloud/gcp", url.Values{
		"csrf":         {h.cookie(t, csrfCookie)},
		"name":         {"broken"},
		"project":      {"demo"},
		"zone":         {"us-central1-a"},
		"machine_type": {"e2-standard-4"},
		"image":        {"projects/demo/global/images/runner"},
		"credentials":  {`{"client_email":"a@b"}`},
	})
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("validation failure = %d", resp.StatusCode)
	}
	if accounts, _ := h.store.CloudAccountsByUser(context.Background(), 1); len(accounts) != 0 {
		t.Fatalf("invalid account was saved: %v", accounts)
	}
}

func TestGCPCredentialsAreEncrypted(t *testing.T) {
	h := gcpHarness(t)
	accountID := h.connectGCP(t)

	account, ciphertext, err := h.store.CloudAccountCredentials(context.Background(), 1, accountID)
	if err != nil {
		t.Fatal(err)
	}
	if account.Project != "demo-project" || account.Zone != "us-central1-a" {
		t.Fatalf("account = %+v", account)
	}
	if bytes.Contains(ciphertext, []byte("private_key")) || bytes.Contains(ciphertext, []byte("BEGIN")) {
		t.Fatal("credentials are stored in plaintext")
	}
	if h.gcp.validated != 1 {
		t.Fatalf("validations = %d", h.gcp.validated)
	}
}

func TestProvisionCloudMachine(t *testing.T) {
	h := gcpHarness(t)
	accountID := h.connectGCP(t)

	resp := h.createCloudRunner(t, accountID)
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("provision = %d", resp.StatusCode)
	}
	if len(h.gcp.created) != 1 {
		t.Fatalf("instances = %d", len(h.gcp.created))
	}
	spec := h.gcp.created[0]
	if spec.Project != "demo-project" || spec.Zone != "us-central1-a" || spec.MachineType != "e2-standard-4" {
		t.Fatalf("spec = %+v", spec)
	}
	if spec.Metadata["labic-machine-token"] == "" || spec.Metadata["labic-url"] == "" {
		t.Fatal("instance metadata is missing the machine token or the URL")
	}

	machines, err := h.store.MachinesByUser(context.Background(), 1)
	if err != nil || len(machines) != 1 {
		t.Fatalf("machines = %v %v", machines, err)
	}
	if machines[0].InstanceName == "" || machines[0].CloudAccountName != "gcp-builder" {
		t.Fatalf("machine = %+v", machines[0])
	}

	resp, body := h.get(t, "/dashboard")
	if resp.StatusCode != http.StatusOK || !bytes.Contains([]byte(body), []byte("cloud_machine_created")) {
		t.Fatal("audit is missing cloud_machine_created")
	}
}

func TestProvisionFailureRevokesMachine(t *testing.T) {
	h := gcpHarness(t)
	accountID := h.connectGCP(t)
	h.gcp.createErr = errors.New("quota exceeded")

	if resp := h.createCloudRunner(t, accountID); resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("failed provision = %d", resp.StatusCode)
	}
	machines, _ := h.store.MachinesByUser(context.Background(), 1)
	if len(machines) != 1 || machines[0].State != store.MachineRevoked {
		t.Fatalf("machines = %+v", machines)
	}
}

func TestRevokeCloudMachineDeletesInstance(t *testing.T) {
	h := gcpHarness(t)
	accountID := h.connectGCP(t)
	h.createCloudRunner(t, accountID)
	machines, _ := h.store.MachinesByUser(context.Background(), 1)
	instance := machines[0].InstanceName

	form := url.Values{"csrf": {h.cookie(t, csrfCookie)}}
	resp, _ := h.postFormBody(t, "/machines/"+strconv.FormatInt(machines[0].ID, 10)+"/revoke", form)
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("revoke = %d", resp.StatusCode)
	}
	if len(h.gcp.deleted) != 1 || h.gcp.deleted[0] != instance {
		t.Fatalf("deleted = %v", h.gcp.deleted)
	}
}

func TestCleanupRetryAfterDeleteFailure(t *testing.T) {
	h := gcpHarness(t)
	accountID := h.connectGCP(t)
	h.createCloudRunner(t, accountID)
	machines, _ := h.store.MachinesByUser(context.Background(), 1)
	h.gcp.deleteErr = errors.New("permission denied")

	form := url.Values{"csrf": {h.cookie(t, csrfCookie)}}
	h.postFormBody(t, "/machines/"+strconv.FormatInt(machines[0].ID, 10)+"/revoke", form)
	machines, _ = h.store.MachinesByUser(context.Background(), 1)
	if !machines[0].CleanupFailed {
		t.Fatal("cleanup failure is not recorded")
	}

	h.gcp.deleteErr = nil
	resp, _ := h.postFormBody(t, "/machines/"+strconv.FormatInt(machines[0].ID, 10)+"/cleanup", form)
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("cleanup = %d", resp.StatusCode)
	}
	machines, _ = h.store.MachinesByUser(context.Background(), 1)
	if machines[0].CleanupFailed || len(h.gcp.deleted) != 1 {
		t.Fatalf("cleanup did not succeed: %+v %v", machines[0], h.gcp.deleted)
	}
}

func TestCloudAccountCrossTenant(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) {
		singleUser(t, gh)
		gh.codes["bob-code"] = "bob-token"
		gh.users["bob-token"] = githubclient.User{ID: 2, Login: "bob", Name: "Bob"}
		gh.insts["bob-token"] = []githubclient.Installation{{ID: 20, AccountLogin: "bob"}}
		gh.repos["bob-token"] = map[int64][]githubclient.Repo{20: {{ID: 201, FullName: "bob/one"}}}
	})
	h.login(t, "alice-code")
	h.connect(t, "10")
	accountID := h.connectGCP(t)

	h.logout(t)
	h.login(t, "bob-code")
	h.connect(t, "20")

	form := url.Values{"csrf": {h.cookie(t, csrfCookie)}}
	resp, _ := h.postFormBody(t, "/cloud/gcp/"+strconv.FormatInt(accountID, 10)+"/revoke", form)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("cross-tenant cloud revoke = %d", resp.StatusCode)
	}

	resp, _ = h.postFormBody(t, "/runners", url.Values{
		"csrf":          {h.cookie(t, csrfCookie)},
		"repository_id": {"201"},
		"label":         {"labic-linux-x64"},
		"machine_id":    {"gcp:" + strconv.FormatInt(accountID, 10)},
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-tenant provision = %d", resp.StatusCode)
	}
}

func TestCloudHiddenWhenDisabled(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) {
		cfg.CloudEnabled = false
		singleUser(t, gh)
	})
	h.login(t, "alice-code")
	h.connect(t, "10")

	resp, body := h.get(t, "/dashboard")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("dashboard = %d", resp.StatusCode)
	}
	for _, hidden := range []string{"Cloud accounts", "Connect GCP", "platform:gcp"} {
		if bytes.Contains([]byte(body), []byte(hidden)) {
			t.Fatalf("dashboard still shows %q", hidden)
		}
	}

	form := url.Values{"csrf": {h.cookie(t, csrfCookie)}}
	if resp, _ := h.postFormBody(t, "/cloud/gcp", form); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("cloud route is available while disabled: %d", resp.StatusCode)
	}

	h.seedCredits(t, 10)
	h.addSystemMachine(t, "platform-linux", "linux")
	if resp := h.createPlatformRunner(t, "linux", "labic-linux-x64"); resp.StatusCode != http.StatusFound {
		t.Fatalf("platform runner while cloud is disabled = %d", resp.StatusCode)
	}
}
