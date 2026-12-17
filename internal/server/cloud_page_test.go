package server

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

func cloudFormValues(t *testing.T, h *harness) url.Values {
	t.Helper()
	return url.Values{
		"csrf":         {h.cookie(t, csrfCookie)},
		"name":         {"gcp-builder"},
		"project":      {"demo-project"},
		"zone":         {"us-central1-a"},
		"machine_type": {"e2-standard-4"},
		"image":        {"projects/demo-project/global/images/labic-runner"},
		"credentials":  {`{"type":"service_account","client_email":"labic@demo.iam.gserviceaccount.com","private_key":"-----BEGIN PRIVATE KEY-----\nMIIB\n-----END PRIVATE KEY-----\n"}`},
	}
}

func TestCloudPageRequiresLogin(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	resp, _ := h.get(t, "/cloud")
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/login" {
		t.Fatalf("/cloud = %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
}

func TestCloudPageHiddenWhenDisabled(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) {
		singleUser(t, gh)
		cfg.CloudEnabled = false
	})
	h.login(t, "alice-code")
	h.connect(t, "10")
	if resp, _ := h.get(t, "/cloud"); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("disabled /cloud = %d", resp.StatusCode)
	}
	_, dashboard := h.get(t, "/dashboard")
	if strings.Contains(dashboard, `href="/cloud"`) {
		t.Fatal("dashboard shows the Cloud link while the cloud toggle is off")
	}
}

func TestCloudPageProvidersAndEmptyState(t *testing.T) {
	h := gcpHarness(t)
	resp, body := h.get(t, "/cloud")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/cloud = %d", resp.StatusCode)
	}
	for _, want := range []string{
		"<h1>Cloud credentials</h1>",
		"Google Cloud", "AWS", "Azure", "Oracle Cloud", "OpenStack", "Vast.ai",
		"Not connected", `href="/cloud#gcp-connect"`,
		`action="/cloud/gcp"`, `name="name"`, `name="project"`, `name="zone"`,
		`name="machine_type"`, `name="image"`, `name="network"`, `name="subnet"`, `name="credentials"`,
		"No on-prem runners connected in the last hour.",
		`aria-current="page"`, `href="/cloud"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("cloud page is missing %q", want)
		}
	}
	if got := strings.Count(body, "Not available yet"); got != 5 {
		t.Fatalf("unavailable provider cards = %d, want 5", got)
	}
	cardPattern := regexp.MustCompile(`(?s)<section class="card provider-card" id="provider-(aws|azure|oracle|openstack|vast)">.*?</section>`)
	cards := cardPattern.FindAllString(body, -1)
	if len(cards) != 5 {
		t.Fatalf("unavailable provider cards found = %d", len(cards))
	}
	for _, card := range cards {
		if strings.Contains(card, "<form") || strings.Contains(card, ">Connect<") {
			t.Fatalf("unavailable provider card has an action: %s", card)
		}
	}
}

func TestCloudPageConnectedAccount(t *testing.T) {
	h := gcpHarness(t)
	accountID := h.connectGCP(t)
	id := strconv.FormatInt(accountID, 10)
	resp, body := h.get(t, "/cloud")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/cloud = %d", resp.StatusCode)
	}
	for _, want := range []string{
		"Connected", "gcp-builder", "demo-project / us-central1-a",
		`href="/cloud?edit=` + id + `#gcp-connect"`,
		`action="/cloud/gcp/` + id + `/revoke"`,
		`action="/cloud/gcp/` + id + `/hosts"`,
		`href="/cloud?new=1#gcp-connect"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("connected cloud page is missing %q", want)
		}
	}
	if strings.Contains(body, `id="gcp-connect"`) {
		t.Fatal("connected cloud page renders the connect form by default")
	}
	_, body = h.get(t, "/cloud?new=1")
	if !strings.Contains(body, `id="gcp-connect"`) || !strings.Contains(body, `action="/cloud/gcp"`) {
		t.Fatal("new=1 does not render the connect form")
	}
}

func TestCloudPageEditAndUpdateCredentials(t *testing.T) {
	h := gcpHarness(t)
	ctx := context.Background()
	accountID := h.connectGCP(t)
	id := strconv.FormatInt(accountID, 10)
	_, originalCipher, err := h.store.CloudAccountCredentials(ctx, 1, accountID)
	if err != nil {
		t.Fatal(err)
	}
	if h.gcp.validated != 1 {
		t.Fatalf("validations after connect = %d", h.gcp.validated)
	}
	resp, body := h.get(t, "/cloud?edit="+id)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("edit page = %d", resp.StatusCode)
	}
	for _, want := range []string{
		"Update Google Cloud credentials", `action="/cloud/gcp/` + id + `/update"`,
		`value="gcp-builder"`, `value="demo-project"`, `value="us-central1-a"`,
		`value="e2-standard-4"`, `value="projects/demo-project/global/images/labic-runner"`,
		"Leave the credentials field empty to keep the saved key.",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("edit form is missing %q", want)
		}
	}
	if strings.Contains(body, "BEGIN PRIVATE KEY") || strings.Contains(body, "labic@demo.iam.gserviceaccount.com") {
		t.Fatal("edit form rendered stored credentials")
	}

	// Empty credentials keep the saved key and validate with it.
	keep := url.Values{
		"csrf": {h.cookie(t, csrfCookie)}, "name": {"gcp-renamed"}, "project": {"demo-two"},
		"zone": {"us-central1-b"}, "machine_type": {"e2-small"},
		"image":   {"projects/demo-two/global/images/runner-two"},
		"network": {"global/networks/default"}, "subnet": {"default"},
	}
	resp, _ = h.postFormBody(t, "/cloud/gcp/"+id+"/update", keep)
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/cloud" {
		t.Fatalf("update without credentials = %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	updated, cipher, err := h.store.CloudAccountCredentials(ctx, 1, accountID)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Name != "gcp-renamed" || updated.Project != "demo-two" || updated.Zone != "us-central1-b" ||
		updated.MachineType != "e2-small" || updated.Image != "projects/demo-two/global/images/runner-two" ||
		updated.Network != "global/networks/default" || updated.Subnet != "default" {
		t.Fatalf("updated account = %+v", updated)
	}
	if string(cipher) != string(originalCipher) {
		t.Fatal("empty credentials replaced the saved key")
	}
	if h.gcp.validated != 2 {
		t.Fatalf("validations after field update = %d", h.gcp.validated)
	}

	// New credentials replace the stored key.
	newCreds := `{"type":"service_account","client_email":"new@demo.iam.gserviceaccount.com","private_key":"-----BEGIN PRIVATE KEY-----\nNEW\n-----END PRIVATE KEY-----\n"}`
	replace := cloudFormValues(t, h)
	replace.Set("name", "gcp-rotated")
	replace.Set("credentials", newCreds)
	resp, _ = h.postFormBody(t, "/cloud/gcp/"+id+"/update", replace)
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/cloud" {
		t.Fatalf("update with credentials = %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	_, cipher, err = h.store.CloudAccountCredentials(ctx, 1, accountID)
	if err != nil {
		t.Fatal(err)
	}
	if string(cipher) == string(originalCipher) || strings.Contains(string(cipher), "PRIVATE KEY") {
		t.Fatal("new credentials were not encrypted and replaced")
	}
	plain, err := h.app.box.Open(cipher)
	if err != nil || string(plain) != newCreds {
		t.Fatalf("decrypted credentials mismatch: %q %v", plain, err)
	}
	if h.gcp.validated != 3 {
		t.Fatalf("validations after credential update = %d", h.gcp.validated)
	}
	events, _ := h.store.AuditByUser(ctx, 1, 20)
	found := false
	for _, event := range events {
		if event.Action == "cloud_account_updated" && event.Subject == "gcp:"+id {
			found = true
		}
	}
	if !found {
		t.Fatal("account update was not audited")
	}
}

func TestUpdateCloudAccountErrors(t *testing.T) {
	h := gcpHarness(t)
	ctx := context.Background()
	accountID := h.connectGCP(t)
	id := strconv.FormatInt(accountID, 10)
	before, beforeCipher, err := h.store.CloudAccountCredentials(ctx, 1, accountID)
	if err != nil {
		t.Fatal(err)
	}

	signedOut := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	form := url.Values{"name": {"x"}, "project": {"x"}, "zone": {"x"}, "machine_type": {"x"}, "image": {"projects/x/global/images/y"}}
	if resp := signedOut.postForm(t, "/cloud/gcp/1/update", form); resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/login" {
		t.Fatalf("unauth update = %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}

	noCSRF := cloudFormValues(t, h)
	noCSRF.Del("csrf")
	if resp, _ := h.postFormBody(t, "/cloud/gcp/"+id+"/update", noCSRF); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("missing csrf = %d", resp.StatusCode)
	}
	for _, field := range []string{"name", "project", "zone", "machine_type", "image"} {
		bad := cloudFormValues(t, h)
		bad.Set(field, "")
		if resp, _ := h.postFormBody(t, "/cloud/gcp/"+id+"/update", bad); resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("empty %s = %d", field, resp.StatusCode)
		}
	}
	badImage := cloudFormValues(t, h)
	badImage.Set("image", "ubuntu-2404")
	if resp, _ := h.postFormBody(t, "/cloud/gcp/"+id+"/update", badImage); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad image = %d", resp.StatusCode)
	}
	badNetwork := cloudFormValues(t, h)
	badNetwork.Set("network", "bad network")
	if resp, _ := h.postFormBody(t, "/cloud/gcp/"+id+"/update", badNetwork); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad network = %d", resp.StatusCode)
	}
	if h.gcp.validated != 1 {
		t.Fatalf("invalid fields reached validation: %d", h.gcp.validated)
	}

	h.gcp.validateErr = errors.New("denied")
	failed := cloudFormValues(t, h)
	failed.Set("project", "changed-project")
	if resp, _ := h.postFormBody(t, "/cloud/gcp/"+id+"/update", failed); resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("validation failure = %d", resp.StatusCode)
	}
	h.gcp.validateErr = nil
	after, afterCipher, err := h.store.CloudAccountCredentials(ctx, 1, accountID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Project != before.Project || string(afterCipher) != string(beforeCipher) {
		t.Fatalf("failed validation changed the account: %+v", after)
	}

	valid := cloudFormValues(t, h)
	for _, path := range []string{"/cloud/gcp/9999/update", "/cloud/gcp/abc/update"} {
		if resp, _ := h.postFormBody(t, path, valid); resp.StatusCode != http.StatusNotFound {
			t.Fatalf("%s = %d", path, resp.StatusCode)
		}
	}
	if resp, _ := h.get(t, "/cloud?edit=9999"); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("edit unknown = %d", resp.StatusCode)
	}

	bob, err := h.store.UpsertUser(ctx, 2, "bob", "Bob", "")
	if err != nil {
		t.Fatal(err)
	}
	bobAccount, err := h.store.CreateCloudAccount(ctx, bob.ID, "bob-gcp", "bob-project", "us-east1-a",
		"e2-small", "projects/bob/global/images/runner", "", "", []byte("bob-secret"), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	bobID := strconv.FormatInt(bobAccount.ID, 10)
	if resp, _ := h.get(t, "/cloud?edit="+bobID); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("edit foreign = %d", resp.StatusCode)
	}
	foreign := cloudFormValues(t, h)
	foreign.Set("project", "alice-was-here")
	if resp, _ := h.postFormBody(t, "/cloud/gcp/"+bobID+"/update", foreign); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("update foreign = %d", resp.StatusCode)
	}
	if got, _ := h.store.CloudAccountByID(ctx, bob.ID, bobAccount.ID); got.Project != "bob-project" {
		t.Fatalf("foreign account changed: %+v", got)
	}
}

func TestDisconnectOwnershipAndCloudRedirects(t *testing.T) {
	h := gcpHarness(t)
	ctx := context.Background()
	accountID := h.connectGCP(t)
	id := strconv.FormatInt(accountID, 10)
	form := url.Values{"csrf": {h.cookie(t, csrfCookie)}}

	// A second alice account with an open host must refuse disconnect.
	created := cloudFormValues(t, h)
	created.Set("name", "gcp-second")
	resp, _ := h.postFormBody(t, "/cloud/gcp", created)
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/cloud" {
		t.Fatalf("create redirect = %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	accounts, err := h.store.CloudAccountsByUser(ctx, 1)
	if err != nil || len(accounts) != 2 {
		t.Fatalf("accounts = %+v err = %v", accounts, err)
	}
	secondID := strconv.FormatInt(accounts[0].ID, 10)
	resp = h.provisionCloudHost(t, accounts[0].ID, "labic-linux-x64", 1)
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/cloud" {
		t.Fatalf("provision redirect = %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if resp, _ := h.postFormBody(t, "/cloud/gcp/"+secondID+"/revoke", form); resp.StatusCode != http.StatusConflict {
		t.Fatalf("disconnect with open host = %d", resp.StatusCode)
	}

	// A foreign account returns 404 even when it has an open host.
	bob, err := h.store.UpsertUser(ctx, 2, "bob", "Bob", "")
	if err != nil {
		t.Fatal(err)
	}
	bobAccount, err := h.store.CreateCloudAccount(ctx, bob.ID, "bob-gcp", "bob-project", "us-east1-a",
		"e2-small", "projects/bob/global/images/runner", "", "", []byte("bob-secret"), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.CreateCloudAgentPlaceholder(ctx, bob.ID, bobAccount.ID, "labic-bob", "labic-linux-x64", 1); err != nil {
		t.Fatal(err)
	}
	bobID := strconv.FormatInt(bobAccount.ID, 10)
	if resp, _ := h.postFormBody(t, "/cloud/gcp/"+bobID+"/revoke", form); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("foreign disconnect = %d", resp.StatusCode)
	}
	if got, err := h.store.CloudAccountByID(ctx, bob.ID, bobAccount.ID); err != nil || !got.IsOpen() {
		t.Fatalf("foreign account was revoked: %+v %v", got, err)
	}

	resp, _ = h.postFormBody(t, "/cloud/gcp/"+id+"/revoke", form)
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/cloud" {
		t.Fatalf("disconnect redirect = %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if _, err := h.store.CloudAccountByID(ctx, 1, accountID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("account still open after disconnect: %v", err)
	}
	events, _ := h.store.AuditByUser(ctx, 1, 20)
	found := false
	for _, event := range events {
		if event.Action == "cloud_account_revoked" && event.Subject == "gcp:"+id {
			found = true
		}
	}
	if !found {
		t.Fatal("disconnect was not audited")
	}
}

func TestOnPremRunnersCard(t *testing.T) {
	h := gcpHarness(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	h.app.now = func() time.Time { return now }
	makeAgent := func(name, source string) store.Agent {
		t.Helper()
		agent, err := h.store.CreateAgent(ctx, store.Agent{
			UserID: 1, Name: name, Source: source, Labels: "labic-linux-x64", OS: "linux", Arch: "amd64", MaxJobs: 1,
		}, hashToken(name+"-token"))
		if err != nil {
			t.Fatal(err)
		}
		return agent
	}
	recent := makeAgent("onprem-recent", "user")
	if err := h.store.RecordAgentMetrics(ctx, recent.ID, store.AgentMetrics{}, now.Add(-30*time.Minute)); err != nil {
		t.Fatal(err)
	}
	edge := makeAgent("onprem-edge", "user")
	if err := h.store.RecordAgentMetrics(ctx, edge.ID, store.AgentMetrics{}, now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	old := makeAgent("onprem-old", "user")
	if err := h.store.RecordAgentMetrics(ctx, old.ID, store.AgentMetrics{}, now.Add(-time.Hour-time.Second)); err != nil {
		t.Fatal(err)
	}
	cloud := makeAgent("cloud-box", "cloud")
	if err := h.store.RecordAgentMetrics(ctx, cloud.ID, store.AgentMetrics{}, now.Add(-5*time.Minute)); err != nil {
		t.Fatal(err)
	}
	revoked := makeAgent("onprem-revoked", "user")
	if err := h.store.RecordAgentMetrics(ctx, revoked.ID, store.AgentMetrics{}, now.Add(-5*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.RevokeAgent(ctx, 1, revoked.ID, now); err != nil {
		t.Fatal(err)
	}

	_, body := h.get(t, "/cloud")
	if !strings.Contains(body, "onprem-recent") || !strings.Contains(body, "onprem-edge") {
		t.Fatal("on-prem card is missing recent hosts")
	}
	if !strings.Contains(body, "seen 2026-12-17 11:30 UTC") {
		t.Fatal("on-prem card does not show the last seen time")
	}
	for _, hidden := range []string{"onprem-old", "cloud-box", "onprem-revoked"} {
		if strings.Contains(body, hidden) {
			t.Fatalf("on-prem card shows %s", hidden)
		}
	}
	if strings.Contains(body, "No on-prem runners connected in the last hour.") {
		t.Fatal("on-prem card shows the empty state with hosts present")
	}
}
