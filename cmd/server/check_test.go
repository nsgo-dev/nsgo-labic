package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nsgo-dev/nsgo-labic/internal/blob"
	"github.com/nsgo-dev/nsgo-labic/internal/blob/blobtest"
	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/gcp"
	"github.com/nsgo-dev/nsgo-labic/internal/githubclient"
	"github.com/nsgo-dev/nsgo-labic/internal/stripe"
)

const cloudURL = "https://cloud.example.com"

func expect(t *testing.T, r *report, out *strings.Builder, failed int, lines ...string) {
	t.Helper()
	if r.failed != failed || strings.Count(out.String(), "FAIL ") != failed {
		t.Errorf("%d checks failed, want %d", r.failed, failed)
	}
	for _, line := range lines {
		if !strings.Contains(out.String(), line+"\n") {
			t.Errorf("no line %q", line)
		}
	}
	if t.Failed() {
		t.Log(out.String())
	}
}

func TestCheckNamesOldKeys(t *testing.T) {
	out := &strings.Builder{}
	r := &report{out: out}
	checkOldKeys(r, config.Config{})
	if out.Len() != 0 {
		t.Fatalf("without old keys:\n%s", out)
	}
	checkOldKeys(r, config.Config{OldSecretKeys: [][]byte{[]byte("old-session-key")}, GitHub: config.GitHub{OldWebhookSecrets: []string{"old-webhook-secret"}}})
	for _, want := range []string{"warn  session key: LABIC_SECRET_OLD_KEYS", "warn  GitHub webhook: LABIC_GITHUB_WEBHOOK_OLD_SECRETS"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	if r.failed != 0 || strings.Contains(out.String(), "old-session-key") || strings.Contains(out.String(), "old-webhook-secret") {
		t.Fatalf("%d failures:\n%s", r.failed, out)
	}
}

func TestCheckNamesWhatTheAppMisses(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	app, hook := "", ""
	mux := http.NewServeMux()
	mux.HandleFunc("GET /app", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, app) })
	mux.HandleFunc("GET /app/hook/config", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, hook) })
	gh := httptest.NewServer(mux)
	defer gh.Close()
	client := githubclient.New(1, "Iv1.app", "secret", "nsgo-cloud", gh.URL, gh.URL, key, nil)
	cfg := config.Config{BaseURL: cloudURL}
	cfg.GitHub = config.GitHub{AppSlug: "nsgo-cloud", ClientID: "Iv1.app", WebhookSecret: "webhook-secret-value"}
	cfg.Builds = config.Builds{Enabled: true, CommitStatus: true}

	check := func() (*report, *strings.Builder) {
		out := &strings.Builder{}
		r := &report{out: out}
		checkApp(context.Background(), r, cfg, client)
		return r, out
	}
	app = `{"slug":"nsgo-cloud","client_id":"Iv1.app","permissions":{"metadata":"read","contents":"write","statuses":"write"},"events":["push","repository"]}`
	hook = `{"url":"` + cloudURL + `/api/v1/github/webhook","insecure_ssl":"0"}`
	r, out := check()
	expect(t, r, out, 0, "ok    GitHub App: has the permissions it needs", "ok    GitHub webhook: sends the events it needs")

	app = `{"slug":"other","client_id":"Iv1.other","permissions":{"metadata":"read","statuses":"read"},"events":["workflow_job","repository"]}`
	hook = `{"url":"https://old.example.com/hook","insecure_ssl":1}`
	r, out = check()
	expect(t, r, out, 7,
		"FAIL  GitHub App: missing permission contents: read",
		"FAIL  GitHub App: missing permission statuses: write",
		"FAIL  GitHub App: LABIC_GITHUB_APP_SLUG is not the App of the private key",
		"FAIL  GitHub App: LABIC_GITHUB_CLIENT_ID is not the App of the private key",
		"FAIL  GitHub webhook: missing event push",
		"FAIL  GitHub webhook: the App sends events to another address than "+cloudURL+"/api/v1/github/webhook",
		"FAIL  GitHub webhook: SSL verification is off")

	// Without builds the App serves runners.
	cfg.Builds = config.Builds{}
	r, out = check()
	if text := out.String(); !strings.Contains(text, "missing permission administration: write") || strings.Contains(text, "missing event") {
		t.Fatalf("runner checks:\n%s", text)
	}
	// With both, the App needs what each of them needs.
	cfg.Builds = config.Builds{Enabled: true}
	cfg.Runners = config.Runners{Classes: []config.RunnerClass{{Label: "labic-linux"}}}
	app = `{"slug":"nsgo-cloud","client_id":"Iv1.app","permissions":{"metadata":"read"},"events":["repository"]}`
	r, out = check()
	for _, want := range []string{"permission administration: write", "permission actions: read", "permission contents: read", "event workflow_job", "event push"} {
		if !strings.Contains(out.String(), "missing "+want) {
			t.Errorf("no line about %s:\n%s", want, out)
		}
	}
	cfg.GitHub.WebhookSecret = ""
	r, out = check()
	if !strings.Contains(out.String(), "warn  GitHub webhook") {
		t.Fatalf("without a webhook secret:\n%s", out)
	}
}

// machineTypes is a Google Cloud that has only some machine types.
type machineTypes struct {
	gcp.Client
	have string
}

func (m machineTypes) Validate(_ context.Context, _ []byte, _, zone, machineType, _ string) error {
	if !strings.Contains(m.have, zone+"/"+machineType) {
		return errors.New("404 Not Found")
	}
	return nil
}

func TestCheckRunners(t *testing.T) {
	cfg := config.Runners{Accounts: []string{"acme"}, Classes: []config.RunnerClass{
		{Label: "labic-linux", Zones: []string{"a", "b"}, MachineTypes: []string{"c3d", "n2"}},
		{Label: "labic-windows", Zones: []string{"a"}, MachineTypes: []string{"n2"}},
	}}
	out := &strings.Builder{}
	r := &report{out: out}
	checkRunners(context.Background(), r, cfg, machineTypes{have: "a/c3d a/n2 b/n2"})
	expect(t, r, out, 1, "FAIL  runners labic-linux: c3d in b: 404 Not Found", "ok    runners labic-windows: the machine types and the image exist")
	out.Reset()
	cfg.Accounts = nil
	checkRunners(context.Background(), r, cfg, machineTypes{have: "a/c3d a/n2 b/n2 b/c3d"})
	if !strings.Contains(out.String(), "warn  on-demand runners: accounts is empty") {
		t.Fatal(out)
	}
}

func TestCheckMachinesInEveryZone(t *testing.T) {
	credentials := filepath.Join(t.TempDir(), "key.json")
	if err := os.WriteFile(credentials, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := config.Builds{Launcher: "gcp", GCP: config.BuildsGCP{CredentialsFile: credentials, Zones: []string{"a", "b"}, MachineType: "e2"}}
	out := &strings.Builder{}
	r := &report{out: out}
	checkMachines(context.Background(), r, cfg, machineTypes{have: "a/e2"})
	expect(t, r, out, 1, "FAIL  build machines: b: 404 Not Found")
	out.Reset()
	checkMachines(context.Background(), r, cfg, machineTypes{have: "a/e2 b/e2"})
	if !strings.Contains(out.String(), "ok    build machines: the machine type and the image exist") {
		t.Fatal(out)
	}
}

func TestCheckStripe(t *testing.T) {
	events := `"*"`
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/prices/{id}", func(w http.ResponseWriter, r *http.Request) {
		switch r.PathValue("id") {
		case "price_starter":
			io.WriteString(w, `{"active":true,"type":"recurring","unit_amount":1900,"currency":"usd","recurring":{"interval":"month","interval_count":1}}`)
		case "price_team":
			io.WriteString(w, `{"active":true,"type":"recurring","unit_amount":14900,"currency":"usd","recurring":{"interval":"month","interval_count":1}}`)
		case "price_credits":
			io.WriteString(w, `{"active":true,"type":"one_time","unit_amount":1500,"currency":"usd","recurring":null}`)
		case "price_changed":
			io.WriteString(w, `{"active":true,"type":"recurring","unit_amount":2050,"currency":"usd","recurring":{"interval":"month","interval_count":1}}`)
		case "price_yearly":
			io.WriteString(w, `{"active":true,"type":"recurring","unit_amount":14900,"currency":"usd","recurring":{"interval":"year","interval_count":1}}`)
		case "price_euro":
			io.WriteString(w, `{"active":true,"type":"one_time","unit_amount":1500,"currency":"eur"}`)
		case "price_tiers":
			io.WriteString(w, `{"active":true,"type":"one_time","unit_amount":null,"currency":"usd"}`)
		case "price_archived":
			io.WriteString(w, `{"active":false,"type":"recurring"}`)
		default:
			w.WriteHeader(http.StatusForbidden)
		}
	})
	mux.HandleFunc("GET /v1/billing_portal/configurations/{id}", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"active":%t}`, r.PathValue("id") == "bpc_own")
	})
	mux.HandleFunc("GET /v1/webhook_endpoints", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"data":[{"url":"`+cloudURL+`/api/v1/stripe/webhook","status":"disabled","enabled_events":["*"]},
			{"url":"`+cloudURL+`/api/v1/stripe/webhook","status":"enabled","enabled_events":[`+events+`]}]}`)
	})
	api := httptest.NewServer(mux)
	defer api.Close()
	client, err := stripe.New(stripe.Options{Key: "rk_test_hidden", Base: api.URL}, api.Client())
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{BaseURL: cloudURL}
	cfg.Builds.StripePrices = map[string]string{"starter": "price_starter", "team": "price_team", "credits": "price_credits"}
	out := &strings.Builder{}
	r := &report{out: out}
	checkStripe(context.Background(), r, cfg, client)
	expect(t, r, out, 0, "ok    Stripe prices: on sale, for what the pages say", "ok    Stripe webhook: sends the events it needs", "warn  Stripe portal: uses the account's default, so set LABIC_STRIPE_PORTAL if the account has other products")
	for id, want := range map[string]string{"bpc_own": "ok    Stripe portal: has its own configuration", "bpc_old": "FAIL  Stripe portal: the configuration is not active"} {
		own, err := stripe.New(stripe.Options{Key: "rk_test_hidden", Portal: id, Base: api.URL}, api.Client())
		if err != nil {
			t.Fatal(err)
		}
		cfg.Builds.StripePortal = id
		out.Reset()
		checkStripe(context.Background(), &report{out: out}, cfg, own)
		if !strings.Contains(out.String(), want) {
			t.Fatalf("%s:\n%s", id, out)
		}
	}
	cfg.Builds.StripePortal = ""
	out.Reset()

	// The pages would show another price than Stripe charges.
	cfg.Builds.StripePrices = map[string]string{"starter": "price_changed", "team": "price_yearly", "credits": "price_euro"}
	out.Reset()
	checkStripe(context.Background(), r, cfg, client)
	expect(t, r, out, 3,
		"FAIL  Stripe prices: LABIC_STRIPE_PRICE_STARTER charges $20.50 for a month of Starter, but the pages show $19",
		"FAIL  Stripe prices: LABIC_STRIPE_PRICE_TEAM must be paid every month",
		`FAIL  Stripe prices: LABIC_STRIPE_PRICE_CREDITS is in "eur", but the pages show US dollars`)
	cfg.Builds.StripePrices = map[string]string{"starter": "price_starter", "team": "price_team", "credits": "price_tiers"}
	out.Reset()
	r = &report{out: out}
	checkStripe(context.Background(), r, cfg, client)
	expect(t, r, out, 1, "FAIL  Stripe prices: LABIC_STRIPE_PRICE_CREDITS has no fixed amount")

	cfg.Builds.StripePrices = map[string]string{"starter": "price_archived", "team": "price_credits", "credits": "price_unknown"}
	events = `"invoice.paid"`
	out.Reset()
	r = &report{out: out}
	checkStripe(context.Background(), r, cfg, client)
	expect(t, r, out, 3+len(stripe.WebhookEvents)-1,
		"FAIL  Stripe prices: LABIC_STRIPE_PRICE_STARTER is archived",
		"FAIL  Stripe prices: LABIC_STRIPE_PRICE_TEAM must be a recurring price",
		"FAIL  Stripe webhook: missing event charge.refunded")
	if !strings.Contains(out.String(), "LABIC_STRIPE_PRICE_CREDITS: stripe") || strings.Contains(out.String(), "hidden") {
		t.Fatalf("output:\n%s", out)
	}
}

func TestCheckMail(t *testing.T) {
	check := func(cfg config.BuildsMail) (*report, *strings.Builder) {
		out := &strings.Builder{}
		r := &report{out: out}
		checkMail(t.Context(), r, cfg)
		return r, out
	}
	r, out := check(config.BuildsMail{})
	expect(t, r, out, 0, "warn  mail: LABIC_SMTP_ADDRESS is not set, so nobody gets notifications")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	listener.Close() // Nothing answers there now.
	r, out = check(config.BuildsMail{Address: listener.Addr().String(), Username: "user", Password: "mail-password", From: "cloud@example.com"})
	if text := out.String(); r.failed != 1 || !strings.Contains(text, "FAIL  mail: connect to the mail server") || strings.Contains(text, "mail-password") {
		t.Fatalf("mail check:\n%s", text)
	}
}

func TestCheckPush(t *testing.T) {
	check := func(keys config.BuildsPush) (*report, *strings.Builder) {
		out := &strings.Builder{}
		r := &report{out: out}
		checkPush(r, config.Config{BaseURL: "https://cloud.test", Builds: config.Builds{Push: keys}})
		return r, out
	}
	r, out := check(config.BuildsPush{})
	expect(t, r, out, 0, "warn  push: LABIC_APNS_KEY and LABIC_WEB_PUSH_KEY are not set, so phones get no messages")
	r, out = check(config.BuildsPush{WebPushKey: base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32))})
	expect(t, r, out, 0, "ok    push: the keys for android can be read")
	r, out = check(config.BuildsPush{APNsKey: "secret-text", APNsKeyID: "K1", APNsTeamID: "T1", APNsTopic: "com.example.app"})
	if text := out.String(); r.failed != 1 || !strings.Contains(text, "FAIL  push: ") || strings.Contains(text, "secret-text") {
		t.Fatalf("push check:\n%s", text)
	}
}

func TestCheckBucket(t *testing.T) {
	remote := blobtest.New(t.TempDir())
	readable := true
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !readable && r.Method == http.MethodGet {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		remote.ServeHTTP(w, r)
	}))
	defer server.Close()
	try := func() (bool, error) {
		packages, err := blob.NewS3(server.URL, blobtest.Region, blobtest.KeyID, blobtest.SecretKey, server.Client())
		if err != nil {
			t.Fatal(err)
		}
		return tryBucket(context.Background(), packages)
	}
	if checks, err := try(); err != nil || !checks {
		t.Fatalf("a good bucket = %v, %v", checks, err)
	}
	remote.IgnoreDigests()
	if checks, err := try(); err != nil || checks {
		t.Fatalf("a bucket that ignores digests = %v, %v", checks, err)
	}
	readable = false
	if _, err := try(); err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("a bucket that cannot be read = %v", err)
	}
	remote.Fill()
	if _, err := try(); err == nil || !strings.Contains(err.Error(), "takes no files") {
		t.Fatalf("a bucket that takes no files = %v", err)
	}
	if files := remote.Paths(); len(files) != 0 {
		t.Fatalf("files remain: %v", files)
	}
}

func TestPackageDirectoryMustBeWritable(t *testing.T) {
	dir := t.TempDir()
	if err := preparePackages(config.Builds{ArtifactDir: filepath.Join(dir, "new", "packages")}); err != nil {
		t.Fatal(err)
	}
	r := &report{out: &strings.Builder{}}
	// A path below a file cannot be made, for the root user either.
	checkPackages(context.Background(), r, config.Builds{ArtifactDir: "/dev/null/packages"})
	if r.failed != 1 {
		t.Fatalf("an unusable directory gave %d failures", r.failed)
	}
}
