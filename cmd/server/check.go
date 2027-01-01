package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/blob"
	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/gcp"
	"github.com/nsgo-dev/nsgo-labic/internal/githubclient"
	"github.com/nsgo-dev/nsgo-labic/internal/plans"
	"github.com/nsgo-dev/nsgo-labic/internal/secretbox"
	"github.com/nsgo-dev/nsgo-labic/internal/server"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
	"github.com/nsgo-dev/nsgo-labic/internal/stripe"
)

// report collects the results of the check command. It never holds a secret.
type report struct {
	out    io.Writer
	failed int
}

func (r *report) ok(subject, text string)   { fmt.Fprintf(r.out, "ok    %s: %s\n", subject, text) }
func (r *report) warn(subject, text string) { fmt.Fprintf(r.out, "warn  %s: %s\n", subject, text) }
func (r *report) fail(subject, text string) {
	r.failed++
	fmt.Fprintf(r.out, "FAIL  %s: %s\n", subject, text)
}

// result reports problems one by one, or success when there are none.
func (r *report) result(subject, success string, problems []string) {
	for _, problem := range problems {
		r.fail(subject, problem)
	}
	if len(problems) == 0 {
		r.ok(subject, success)
	}
}

// runCheck tries every service that the settings name. It changes nothing except for a small file that it stores with the packages and deletes again.
func runCheck() error {
	cfg, key, err := loadSettings()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	r := &report{out: os.Stdout}
	r.ok("settings", "complete")
	checkAddress(ctx, r, cfg)
	checkOldKeys(r, cfg)
	var vault *secretbox.Vault
	if cfg.Builds.Enabled {
		vault = checkSigningKey(ctx, r, cfg.Builds)
	}
	checkDatabase(ctx, r, cfg, vault)
	checkApp(ctx, r, cfg, newGitHub(cfg.GitHub, key))
	cloud := gcp.New(cfg.GCP.ComputeBaseURL, cfg.GCP.TokenBaseURL, &http.Client{Timeout: 30 * time.Second})
	if cfg.Runners.Enabled() {
		checkRunners(ctx, r, cfg.Runners, cloud)
	}
	if cfg.Builds.Enabled {
		checkPackages(ctx, r, cfg.Builds)
		checkMachines(ctx, r, cfg.Builds, cloud)
		if cfg.Builds.StripeKey == "" {
			r.warn("Stripe", "not configured, so only an operator sets plans")
		} else if client, err := newStripe(cfg.Builds); err != nil {
			r.fail("Stripe", err.Error())
		} else {
			checkStripe(ctx, r, cfg, client)
		}
		checkMail(ctx, r, cfg.Builds.Mail)
		checkPush(r, cfg)
	}
	if r.failed > 0 {
		return fmt.Errorf("%d checks failed", r.failed)
	}
	return nil
}

// checkAddress only warns, because the check also runs before the first start.
func checkAddress(ctx context.Context, r *report, cfg config.Config) {
	const subject = "public address"
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cfg.BaseURL+"/healthz", nil)
	if err != nil {
		r.fail(subject, err.Error())
		return
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		r.warn(subject, err.Error())
		return
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		r.warn(subject, "/healthz answers "+resp.Status)
		return
	}
	r.ok(subject, "answers")
}

// checkOldKeys reminds of a key change that nobody finished.
func checkOldKeys(r *report, cfg config.Config) {
	if len(cfg.OldSecretKeys) > 0 {
		r.warn("session key", "LABIC_SECRET_OLD_KEYS is set: run labic-server rotate-secrets, then remove it")
	}
	if len(cfg.GitHub.OldWebhookSecrets) > 0 {
		r.warn("GitHub webhook", "LABIC_GITHUB_WEBHOOK_OLD_SECRETS is set: remove it when GitHub uses the new secret")
	}
}

// checkSigningKey returns nil when the key does not work.
func checkSigningKey(ctx context.Context, r *report, cfg config.Builds) *secretbox.Vault {
	const subject = "signing key"
	vault, err := newBuildVault(ctx, cfg)
	if err != nil {
		r.fail(subject, err.Error())
		return nil
	}
	if cfg.KMSKey == "" {
		r.warn(subject, "LABIC_BUILD_KMS_KEY is not set, so the settings and a copy of the database open every signing credential")
		return vault
	}
	// Sealing also opens the value again.
	if _, err := vault.Seal(ctx, "check", []byte("check")); err != nil {
		r.fail(subject, err.Error())
		return nil
	}
	r.ok(subject, "encrypts and decrypts")
	return vault
}

// checkDatabase leaves the signing credentials out without a vault.
func checkDatabase(ctx context.Context, r *report, cfg config.Config, vault *secretbox.Vault) {
	const subject = "database"
	db, err := store.OpenPostgres(ctx, cfg.DatabaseURL)
	if err != nil {
		r.fail(subject, err.Error())
		return
	}
	defer db.Close()
	if encrypted, err := db.Encrypted(ctx); err != nil {
		r.fail(subject, err.Error())
		return
	} else if !encrypted {
		r.warn(subject, "the connection does not use TLS")
	}
	schema, err := db.Schema(ctx)
	if err != nil {
		r.fail(subject, err.Error())
		return
	}
	if len(schema.Pending) > 0 && len(schema.Unknown) == 0 {
		r.warn(subject, fmt.Sprintf("%d migrations pending; the control plane applies them when it starts", len(schema.Pending)))
		return
	}
	if err := schema.Current(); err != nil {
		r.fail(subject, err.Error())
		return
	}
	r.ok(subject, "the schema is current")
	if vault == nil {
		return
	}
	const secrets = "signing credentials"
	count, local, err := server.CheckBuildSecrets(ctx, db, vault)
	switch {
	case err != nil:
		r.fail(secrets, "the keys do not open "+err.Error())
	case local > 0 && cfg.Builds.KMSKey != "":
		r.warn(secrets, fmt.Sprintf("the keys open all %d, but LABIC_BUILD_SECRETS_KEY still protects %d: run labic-server rotate-secrets", count, local))
	default:
		r.ok(secrets, fmt.Sprintf("the keys open all %d", count))
	}
}

// appNeeds returns the permissions and events that the settings need.
func appNeeds(cfg config.Config) (permissions [][2]string, events []string) {
	permissions, events = [][2]string{{"metadata", "read"}}, []string{"repository"}
	if !cfg.Builds.Enabled || cfg.Runners.Enabled() {
		permissions, events = append(permissions, [2]string{"administration", "write"}, [2]string{"actions", "read"}), append(events, "workflow_job")
	}
	if cfg.Builds.Enabled {
		permissions, events = append(permissions, [2]string{"contents", "read"}), append(events, "push")
		if cfg.Builds.CommitStatus {
			permissions = append(permissions, [2]string{"statuses", "write"})
		}
	}
	return permissions, events
}

func checkApp(ctx context.Context, r *report, cfg config.Config, client *githubclient.HTTPClient) {
	const subject, webhook = "GitHub App", "GitHub webhook"
	app, err := client.App(ctx)
	if err != nil {
		r.fail(subject, err.Error())
		return
	}
	levels := []string{"", "read", "write", "admin"}
	permissions, events := appNeeds(cfg)
	problems := []string{}
	for _, need := range permissions {
		if slices.Index(levels, app.Permissions[need[0]]) < slices.Index(levels, need[1]) {
			problems = append(problems, "missing permission "+need[0]+": "+need[1])
		}
	}
	if app.Slug != cfg.GitHub.AppSlug {
		problems = append(problems, "LABIC_GITHUB_APP_SLUG is not the App of the private key")
	}
	if app.ClientID != cfg.GitHub.ClientID {
		problems = append(problems, "LABIC_GITHUB_CLIENT_ID is not the App of the private key")
	}
	r.result(subject, "has the permissions it needs", problems)

	if cfg.GitHub.WebhookSecret == "" {
		r.warn(webhook, "LABIC_GITHUB_WEBHOOK_SECRET is not set, so GitHub events start nothing")
		return
	}
	hook, err := client.AppWebhook(ctx)
	if err != nil {
		r.fail(webhook, err.Error())
		return
	}
	problems = nil
	for _, event := range events {
		if !slices.Contains(app.Events, event) {
			problems = append(problems, "missing event "+event)
		}
	}
	if want := cfg.BaseURL + "/api/v1/github/webhook"; hook.URL != want {
		problems = append(problems, "the App sends events to another address than "+want)
	}
	if hook.InsecureSSL == "1" {
		problems = append(problems, "SSL verification is off")
	}
	r.result(webhook, "sends the events it needs", problems)
}

func checkPackages(ctx context.Context, r *report, cfg config.Builds) {
	const directory, subject = "package directory", "package store"
	if err := preparePackages(cfg); err != nil {
		r.fail(directory, err.Error())
		return
	}
	r.ok(directory, "writable")
	if cfg.S3.BucketURL == "" {
		r.warn(subject, "LABIC_BUILD_S3_BUCKET_URL is not set, so packages are kept on this computer only")
		return
	}
	packages, err := newBucket(cfg.S3)
	if err != nil {
		r.fail(subject, err.Error())
		return
	}
	checksDigests, err := tryBucket(ctx, packages)
	switch {
	case err != nil:
		r.fail(subject, err.Error())
	case !checksDigests:
		r.warn(subject, "stores, links and deletes files, but takes files that do not have their signed SHA-256, so the control plane reads every package after its upload")
	default:
		r.ok(subject, "stores, links and deletes files, and refuses files that do not have their signed SHA-256")
	}
}

// tryBucket stores a file the way build machines do, downloads it the way customers do and deletes it. It reports whether the bucket refuses files that do not have their signed SHA-256.
func tryBucket(ctx context.Context, packages *blob.S3) (checksDigests bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	content := rand.Text()
	sum := sha256.Sum256([]byte(content))
	key, size, digest := "check/"+content, int64(len(content)), hex.EncodeToString(sum[:])
	send := func(method, address string, header map[string]string, body io.Reader) (string, error) {
		req, err := http.NewRequestWithContext(ctx, method, address, body)
		if err != nil {
			return "", err
		}
		for name, value := range header {
			req.Header.Set(name, value)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			// The error of the client quotes the signed address.
			return "", errors.New("the bucket did not answer")
		}
		defer resp.Body.Close()
		answer, err := io.ReadAll(io.LimitReader(resp.Body, 1<<10))
		if resp.StatusCode != http.StatusOK {
			return "", errors.New(resp.Status)
		}
		return string(answer), err
	}
	if err := packages.Verify(ctx, key, size, digest); !errors.Is(err, blob.ErrMissing) {
		return false, fmt.Errorf("look for a missing file: %w: the key needs to write, read, delete and list", err)
	}
	defer func() {
		if deleteErr := packages.Delete(ctx, key); deleteErr != nil && err == nil {
			err = fmt.Errorf("delete: %w", deleteErr)
		}
	}()
	address, header := packages.Grant(key, size, digest, time.Now())
	if _, err := send(http.MethodPut, address, header, strings.NewReader(content)); err != nil {
		return false, fmt.Errorf("write: %w", err)
	}
	if err := packages.Verify(ctx, key, size, digest); err != nil {
		return false, fmt.Errorf("look at the file: %w", err)
	}
	if checksDigests, err = packages.ChecksDigests(ctx); err != nil {
		return false, err
	}
	body, err := send(http.MethodGet, packages.Link(key, "check.txt", time.Now()), nil, nil)
	if err != nil {
		return false, fmt.Errorf("read: %w", err)
	}
	if body != content {
		return false, errors.New("read: the bucket did not return the stored file")
	}
	return checksDigests, nil
}

func checkMachines(ctx context.Context, r *report, cfg config.Builds, client gcp.Client) {
	const subject = "build machines"
	switch cfg.Launcher {
	case "docker":
		r.warn(subject, "the docker launcher is for demonstrations only")
		return
	case "hosts":
		r.ok(subject, "build hosts ask for work")
		return
	}
	if err := checkImageProtocol(cfg.GCP.Image); err != nil {
		r.fail(subject, err.Error())
		return
	}
	credentials, err := os.ReadFile(cfg.GCP.CredentialsFile)
	if err != nil {
		r.fail(subject, err.Error())
		return
	}
	problems := []string{}
	for _, zone := range cfg.GCP.Zones {
		if err := client.Validate(ctx, credentials, cfg.GCP.Project, zone, cfg.GCP.MachineType, cfg.GCP.Image); err != nil {
			problems = append(problems, zone+": "+err.Error())
		}
	}
	r.result(subject, "the machine type and the image exist", problems)
}

// checkRunners looks for every machine type and image of the classes. Whether the account may create machines shows only when it does.
func checkRunners(ctx context.Context, r *report, cfg config.Runners, client gcp.Client) {
	if len(cfg.Accounts) == 0 {
		r.warn("on-demand runners", "accounts is empty, so no repository may use the machines")
	}
	for _, class := range cfg.Classes {
		problems := []string{}
		for _, zone := range class.Zones {
			for _, machineType := range class.MachineTypes {
				if err := client.Validate(ctx, class.Credentials, class.Project, zone, machineType, class.Image); err != nil {
					problems = append(problems, machineType+" in "+zone+": "+err.Error())
				}
			}
		}
		r.result("runners "+class.Label, "the machine types and the image exist", problems)
	}
}

// checkPush looks at the keys for messages to phones. Whether a push service accepts them shows only with a message.
func checkPush(r *report, cfg config.Config) {
	const subject = "push"
	sender, err := newPush(cfg)
	switch {
	case err != nil:
		r.fail(subject, err.Error())
	case len(sender.Platforms()) == 0:
		r.warn(subject, "LABIC_APNS_KEY and LABIC_WEB_PUSH_KEY are not set, so phones get no messages")
	default:
		r.ok(subject, "the keys for "+strings.Join(sender.Platforms(), " and ")+" can be read")
	}
}

// checkMail signs in to the mail server and sends nothing.
func checkMail(ctx context.Context, r *report, cfg config.BuildsMail) {
	const subject = "mail"
	if cfg == (config.BuildsMail{}) {
		r.warn(subject, "LABIC_SMTP_ADDRESS is not set, so nobody gets notifications")
		return
	}
	client, err := newMail(cfg)
	if err == nil {
		err = client.Check(ctx)
	}
	if err != nil {
		r.fail(subject, err.Error())
		return
	}
	r.ok(subject, "the mail server accepts the sign-in")
}

// differentPrice says how a price of Stripe differs from the one that the pages show for a plan or for "credits".
func differentPrice(name string, price stripe.Price) string {
	cents, period := int64(plans.PackCents), "one pack of credits"
	if plan, ok := plans.Lookup(name); ok {
		cents, period = plan.Cents, "a month of "+plan.Name
		if r := price.Recurring; r == nil || r.Interval != "month" || r.IntervalCount != 1 {
			return "must be paid every month"
		}
	}
	switch {
	case price.Currency != "usd":
		return fmt.Sprintf("is in %q, but the pages show US dollars", price.Currency)
	case price.UnitAmount == nil:
		return "has no fixed amount"
	case *price.UnitAmount != cents:
		return fmt.Sprintf("charges %s for %s, but the pages show %s", plans.Dollars(*price.UnitAmount), period, plans.Dollars(cents))
	}
	return ""
}

func checkStripe(ctx context.Context, r *report, cfg config.Config, client *stripe.Client) {
	const prices, webhook = "Stripe prices", "Stripe webhook"
	problems := []string{}
	for _, want := range [][2]string{{"starter", "recurring"}, {"team", "recurring"}, {"credits", "one_time"}} {
		name := "LABIC_STRIPE_PRICE_" + strings.ToUpper(want[0])
		price, err := client.Price(ctx, cfg.Builds.StripePrices[want[0]])
		switch {
		case err != nil:
			problems = append(problems, name+": "+err.Error())
		case !price.Active:
			problems = append(problems, name+" is archived")
		case price.Type != want[1]:
			problems = append(problems, name+" must be a "+want[1]+" price")
		default:
			if problem := differentPrice(want[0], price); problem != "" {
				problems = append(problems, name+" "+problem)
			}
		}
	}
	r.result(prices, "on sale, for what the pages say", problems)

	if cfg.Builds.StripePortal == "" {
		r.warn("Stripe portal", "uses the account's default, so set LABIC_STRIPE_PORTAL if the account has other products")
	} else if active, err := client.PortalActive(ctx); err != nil {
		r.fail("Stripe portal", err.Error())
	} else if !active {
		r.fail("Stripe portal", "the configuration is not active")
	} else {
		r.ok("Stripe portal", "has its own configuration")
	}

	endpoints, err := client.WebhookEndpoints(ctx)
	if err != nil {
		r.fail(webhook, err.Error())
		return
	}
	want := cfg.BaseURL + "/api/v1/stripe/webhook"
	index := slices.IndexFunc(endpoints, func(e stripe.WebhookEndpoint) bool { return e.URL == want && e.Status == "enabled" })
	if index < 0 {
		r.fail(webhook, "no enabled endpoint sends events to "+want)
		return
	}
	problems = nil
	enabled := endpoints[index].EnabledEvents
	for _, event := range stripe.WebhookEvents {
		if !slices.Contains(enabled, "*") && !slices.Contains(enabled, event) {
			problems = append(problems, "missing event "+event)
		}
	}
	r.result(webhook, "sends the events it needs", problems)
}
