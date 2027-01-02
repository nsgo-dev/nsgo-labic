package config

import (
	"fmt"
	"net"
	"net/mail"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/stripe"
)

// Builds configures NSGo Cloud builds. They are off by default.
type Builds struct {
	Enabled    bool
	Publishing bool
	Publishers []Publisher
	// SecretsKey encrypts signing secrets unless KMSKey is set. It is separate
	// from SecretKey, so rotating or leaking one does not affect the other.
	SecretsKey []byte
	// OldSecretsKeys can still open secrets until they are rotated.
	OldSecretsKeys [][]byte
	// KMSKey is the Google Cloud KMS key that wraps a data key for each signing
	// secret. SecretsKey then only opens what it sealed before, and may be empty.
	KMSKey string
	// OldKMSKeys can still open secrets until they are rotated.
	OldKMSKeys []string
	// ArtifactDir holds packages when S3 is not set.
	ArtifactDir string
	S3          BuildsS3
	// RunnerURL is the control plane address that runners use.
	RunnerURL string
	// Site shows the product pages: SitePreview, SitePublic or empty for none.
	Site string
	// Apple is AppleOff, AppleWaitlist or AppleOn: whether the platform builds for Apple systems. A customer's own Macs do so in any case.
	Apple string
	// AppleOnLinux holds the IDs of the workspaces whose macOS, iOS and tvOS targets the platform builds on its Linux machines, with every value of Apple.
	AppleOnLinux []int64
	// TermsVersion names the current terms and privacy policy. People accept it when they sign in and when they buy something, and again when it changes. Empty asks for nothing.
	TermsVersion string
	// CommitStatus shows results on GitHub commits.
	CommitStatus bool
	// Operators are the GitHub ids of the people who may use the operator routes of the API.
	Operators []int64
	// MinimumClients holds the oldest version of a client that the API serves, by platform.
	MinimumClients map[string]string
	// FreeAccountDays is how old a GitHub account must be for free builds.
	FreeAccountDays int
	// DrainTimeout is how long a control plane that stops waits for packages on their way.
	DrainTimeout time.Duration
	// MaxRunners caps machines across all accounts, which caps spending.
	MaxRunners int
	// DailyBudgetUSD and MonthlyBudgetUSD are what the launcher's machines may cost before free builds stop. Zero means no limit.
	DailyBudgetUSD   float64
	MonthlyBudgetUSD float64
	// MachineHourUSD is what a machine of the launcher costs in an hour.
	MachineHourUSD float64
	// Deployment names this control plane on its machines, so two of them in one project can tell their machines apart.
	Deployment    string
	Launcher      string
	DockerImage   string
	DockerNetwork string
	GCP           BuildsGCP
	// Stripe settings are empty when plans are set by an operator only.
	StripeKey           string
	StripeWebhookSecret string
	// StripePrices holds what is for sale: a price id for each plan and for
	// "credits".
	StripePrices map[string]string
	// StripeOldPrices maps earlier price ids to the same names, because
	// subscriptions keep the price they started with.
	StripeOldPrices map[string]string
	// StripeLive allows a live key, which charges real cards.
	StripeLive bool
	// StripeTax lets Stripe Tax calculate tax in Checkout.
	StripeTax bool
	// StripePortal is the configuration of the customer portal, or empty for the account's default.
	StripePortal string
	// Mail is empty when no notifications are sent.
	Mail BuildsMail
	Push BuildsPush
	// Links are the phone apps that open the server's pages.
	Links AppLinks
}

var (
	appleApp    = regexp.MustCompile(`^[A-Z0-9]{10}\.[A-Za-z0-9.-]+$`)
	fingerprint = regexp.MustCompile(`^([0-9A-F]{2}:){31}[0-9A-F]{2}$`)
)

// AppLinks names the apps in the files that iOS and Android read before an app may open pages of the server. Each platform is optional.
type AppLinks struct {
	// AppleApp is the team ID and the bundle ID, such as A1B2C3D4E5.com.example.app.
	AppleApp string
	// AndroidApp is the application ID, and AndroidCertificates are the SHA-256 fingerprints of the certificates that sign it.
	AndroidApp          string
	AndroidCertificates []string
}

// BuildsPush holds the keys for messages to phones. Each platform is optional.
type BuildsPush struct {
	// APNsKey is the text of the .p8 file, and APNsTopic the bundle ID of the app.
	APNsKey    string
	APNsKeyID  string
	APNsTeamID string
	APNsTopic  string
	// WebPushKey belongs to the public key in the Android app.
	WebPushKey string
}

// BuildsMail is the server that sends notifications.
type BuildsMail struct {
	// Address is host:port.
	Address  string
	Username string
	Password string
	From     string
}

// BuildsS3 is the bucket for packages.
type BuildsS3 struct {
	BucketURL string
	Region    string
	KeyID     string
	SecretKey string
}

type BuildsGCP struct {
	CredentialsFile string
	Project         string
	// Zones are tried in this order.
	Zones       []string
	MachineType string
	Image       string
	Network     string
	Subnet      string
	DiskGB      int64
	DiskType    string
}

const (
	// SitePreview says on every page that nothing is on sale.
	SitePreview = "preview"
	SitePublic  = "public"
)

const (
	// AppleOff leaves Apple targets of the platform out of every page.
	AppleOff = "off"
	// AppleWaitlist names them without offering them.
	AppleWaitlist = "waitlist"
	AppleOn       = "on"
)

// clientVersion is a client as cloudapi.ClientHeader names it.
var clientVersion = regexp.MustCompile(`^([a-z]+)/(\d{1,6}(?:\.\d{1,6}){0,2})$`)

// termsVersion is short enough for a page and a log, such as 2027-01-15.
var termsVersion = regexp.MustCompile(`^[A-Za-z0-9._-]{1,40}$`)

var gcpZone = regexp.MustCompile(`^[a-z0-9-]+$`)

// deploymentName is what Compute Engine accepts as the value of a label.
var deploymentName = regexp.MustCompile(`^[a-z0-9_-]{1,63}$`)

// kmsKeyName is a key of Google Cloud KMS without a version.
var kmsKeyName = regexp.MustCompile(`^projects/[^/\s]+/locations/[^/\s]+/keyRings/[^/\s]+/cryptoKeys/[^/\s]+$`)

// MachineHourUSD is what an hour of a build machine costs. The default is an e2-standard-4 with its disk and its share of Cloud NAT, at list prices.
func MachineHourUSD(getenv func(string) string) (float64, error) {
	return dollars(getenv, "LABIC_BUILD_MACHINE_HOUR_USD", 0.15)
}

func dollars(getenv func(string) string, name string, unset float64) (float64, error) {
	value := getenv(name)
	if value == "" {
		return unset, nil
	}
	amount, err := strconv.ParseFloat(value, 64)
	if err != nil || !(amount > 0 && amount <= 1e6) {
		return 0, fmt.Errorf("%s must be a positive number of US dollars, such as 25 or 0.15", name)
	}
	return amount, nil
}

func loadBuilds(getenv func(string) string, cfg Config) (Builds, error) {
	b := Builds{
		Publishing:  getenv("LABIC_STORE_PUBLISHING") == "true",
		Enabled:     getenv("LABIC_BUILDS_ENABLED") == "true" || getenv("LABIC_BUILDS_ENABLED") == "1",
		SecretsKey:  []byte(getenv("LABIC_BUILD_SECRETS_KEY")),
		KMSKey:      strings.TrimSpace(getenv("LABIC_BUILD_KMS_KEY")),
		OldKMSKeys:  strings.Fields(getenv("LABIC_BUILD_KMS_OLD_KEYS")),
		ArtifactDir: strings.TrimSpace(getenv("LABIC_BUILD_ARTIFACT_DIR")),
		S3: BuildsS3{
			BucketURL: getenv("LABIC_BUILD_S3_BUCKET_URL"),
			Region:    getenv("LABIC_BUILD_S3_REGION"),
			KeyID:     getenv("LABIC_BUILD_S3_ACCESS_KEY_ID"),
			SecretKey: getenv("LABIC_BUILD_S3_SECRET_ACCESS_KEY"),
		},
		RunnerURL:       strings.TrimRight(getenv("LABIC_BUILD_RUNNER_URL"), "/"),
		Site:            getenv("LABIC_BUILD_SITE"),
		Apple:           getenv("LABIC_BUILD_APPLE"),
		TermsVersion:    getenv("LABIC_TERMS_VERSION"),
		CommitStatus:    getenv("LABIC_BUILD_COMMIT_STATUS") == "true" || getenv("LABIC_BUILD_COMMIT_STATUS") == "1",
		MaxRunners:      10,
		FreeAccountDays: 30,
		DrainTimeout:    time.Minute,
		Deployment:      getenv("LABIC_BUILD_DEPLOYMENT"),
		Launcher:        getenv("LABIC_BUILD_LAUNCHER"),
		DockerImage:     getenv("LABIC_BUILD_DOCKER_IMAGE"),
		DockerNetwork:   getenv("LABIC_BUILD_DOCKER_NETWORK"),
		GCP: BuildsGCP{
			CredentialsFile: getenv("LABIC_BUILD_GCP_CREDENTIALS_FILE"),
			Project:         getenv("LABIC_BUILD_GCP_PROJECT"),
			Zones:           strings.Fields(getenv("LABIC_BUILD_GCP_ZONE")),
			MachineType:     getenv("LABIC_BUILD_GCP_MACHINE_TYPE"),
			Image:           getenv("LABIC_BUILD_GCP_IMAGE"),
			Network:         getenv("LABIC_BUILD_GCP_NETWORK"),
			Subnet:          getenv("LABIC_BUILD_GCP_SUBNET"),
			DiskGB:          60,
			DiskType:        getenv("LABIC_BUILD_GCP_DISK_TYPE"),
		},
		Mail: BuildsMail{
			Address:  strings.TrimSpace(getenv("LABIC_SMTP_ADDRESS")),
			Username: getenv("LABIC_SMTP_USERNAME"),
			Password: getenv("LABIC_SMTP_PASSWORD"),
			From:     strings.TrimSpace(getenv("LABIC_MAIL_FROM")),
		},
		Push: BuildsPush{
			APNsKey:    strings.TrimSpace(getenv("LABIC_APNS_KEY")),
			APNsKeyID:  strings.TrimSpace(getenv("LABIC_APNS_KEY_ID")),
			APNsTeamID: strings.TrimSpace(getenv("LABIC_APNS_TEAM_ID")),
			APNsTopic:  strings.TrimSpace(getenv("LABIC_APNS_TOPIC")),
			WebPushKey: strings.TrimSpace(getenv("LABIC_WEB_PUSH_KEY")),
		},
		Links: AppLinks{
			AppleApp:            strings.TrimSpace(getenv("LABIC_APPLE_APP")),
			AndroidApp:          strings.TrimSpace(getenv("LABIC_ANDROID_APP")),
			AndroidCertificates: strings.Fields(strings.ToUpper(getenv("LABIC_ANDROID_CERTIFICATES"))),
		},
	}
	if !b.Enabled {
		return Builds{}, nil
	}
	if raw := getenv("LABIC_PUBLISHERS"); raw != "" {
		if b.Publishing {
			return Builds{}, fmt.Errorf("choose either scoped LABIC_PUBLISHERS or unrestricted LABIC_STORE_PUBLISHING")
		}
		scopes, err := parsePublishers(raw)
		if err != nil {
			return Builds{}, err
		}
		b.Publishers = scopes
	}
	if len(b.SecretsKey) < 32 && (b.KMSKey == "" || len(b.SecretsKey) > 0) {
		return Builds{}, fmt.Errorf("LABIC_BUILD_SECRETS_KEY must be at least 32 characters")
	}
	if slices.ContainsFunc(append([][]byte{cfg.SecretKey}, cfg.OldSecretKeys...), func(key []byte) bool { return string(key) == string(b.SecretsKey) }) {
		return Builds{}, fmt.Errorf("LABIC_BUILD_SECRETS_KEY must differ from LABIC_SECRET_KEY")
	}
	for _, key := range strings.Fields(getenv("LABIC_BUILD_SECRETS_OLD_KEYS")) {
		b.OldSecretsKeys = append(b.OldSecretsKeys, []byte(key))
	}
	if len(b.OldSecretsKeys) > 0 && len(b.SecretsKey) == 0 {
		return Builds{}, fmt.Errorf("LABIC_BUILD_SECRETS_OLD_KEYS needs LABIC_BUILD_SECRETS_KEY")
	}
	if len(b.OldKMSKeys) > 0 && b.KMSKey == "" {
		return Builds{}, fmt.Errorf("LABIC_BUILD_KMS_OLD_KEYS needs LABIC_BUILD_KMS_KEY")
	}
	for _, name := range append([]string{b.KMSKey}, b.OldKMSKeys...) {
		if name != "" && !kmsKeyName.MatchString(name) {
			return Builds{}, fmt.Errorf("LABIC_BUILD_KMS_KEY and _OLD_KEYS must be projects/<project>/locations/<location>/keyRings/<ring>/cryptoKeys/<key>, without a version")
		}
	}
	if b.ArtifactDir == "" {
		return Builds{}, fmt.Errorf("LABIC_BUILD_ARTIFACT_DIR is required for builds")
	}
	if b.S3 != (BuildsS3{}) {
		if b.S3.BucketURL == "" || b.S3.Region == "" || b.S3.KeyID == "" || b.S3.SecretKey == "" {
			return Builds{}, fmt.Errorf("LABIC_BUILD_S3_BUCKET_URL, _REGION, _ACCESS_KEY_ID and _SECRET_ACCESS_KEY are required together")
		}
		if !strings.HasPrefix(b.S3.BucketURL, "https://") {
			return Builds{}, fmt.Errorf("LABIC_BUILD_S3_BUCKET_URL must use https")
		}
	}
	if m := b.Mail; m != (BuildsMail{}) {
		if m.Address == "" || m.Username == "" || m.Password == "" || m.From == "" {
			return Builds{}, fmt.Errorf("LABIC_SMTP_ADDRESS, LABIC_SMTP_USERNAME, LABIC_SMTP_PASSWORD and LABIC_MAIL_FROM are required together")
		}
		if host, port, err := net.SplitHostPort(m.Address); err != nil || host == "" || port == "" {
			return Builds{}, fmt.Errorf("LABIC_SMTP_ADDRESS must be host:port, such as smtp.example.com:587")
		}
		if _, err := mail.ParseAddress(m.From); err != nil {
			return Builds{}, fmt.Errorf("LABIC_MAIL_FROM must be an email address, such as NSGo Cloud <cloud@example.com>")
		}
	}
	if p := b.Push; (p.APNsKey == "") != (p.APNsKeyID == "") || (p.APNsKey == "") != (p.APNsTeamID == "") || (p.APNsKey == "") != (p.APNsTopic == "") {
		return Builds{}, fmt.Errorf("LABIC_APNS_KEY, LABIC_APNS_KEY_ID, LABIC_APNS_TEAM_ID and LABIC_APNS_TOPIC are required together")
	}
	if l := b.Links; l.AppleApp != "" && !appleApp.MatchString(l.AppleApp) {
		return Builds{}, fmt.Errorf("LABIC_APPLE_APP must be a team ID and a bundle ID, such as A1B2C3D4E5.com.example.app")
	} else if (l.AndroidApp == "") != (len(l.AndroidCertificates) == 0) {
		return Builds{}, fmt.Errorf("LABIC_ANDROID_APP and LABIC_ANDROID_CERTIFICATES are required together")
	} else if slices.ContainsFunc(l.AndroidCertificates, func(c string) bool { return !fingerprint.MatchString(c) }) {
		return Builds{}, fmt.Errorf("LABIC_ANDROID_CERTIFICATES must be SHA-256 fingerprints such as 14:6D:E9:…, separated by spaces")
	}
	if b.Site != "" && b.Site != SitePreview && b.Site != SitePublic {
		return Builds{}, fmt.Errorf("LABIC_BUILD_SITE must be preview or public")
	}
	switch b.Apple {
	case "":
		b.Apple = AppleWaitlist
	case AppleOff, AppleWaitlist, AppleOn:
	default:
		return Builds{}, fmt.Errorf("LABIC_BUILD_APPLE must be off, waitlist or on, got %q", b.Apple)
	}
	for _, value := range strings.Fields(getenv("LABIC_BUILD_APPLE_ON_LINUX")) {
		id, err := strconv.ParseInt(value, 10, 64)
		if err != nil || id <= 0 {
			return Builds{}, fmt.Errorf("LABIC_BUILD_APPLE_ON_LINUX must be IDs of workspaces, separated by spaces, got %q", value)
		}
		b.AppleOnLinux = append(b.AppleOnLinux, id)
	}
	if b.TermsVersion != "" {
		if !termsVersion.MatchString(b.TermsVersion) {
			return Builds{}, fmt.Errorf("LABIC_TERMS_VERSION must be up to 40 letters, digits, dots, dashes and underscores, such as 2027-01-15")
		}
		if cfg.Support.TermsURL == "" || cfg.Support.PrivacyURL == "" {
			return Builds{}, fmt.Errorf("LABIC_TERMS_VERSION needs LABIC_TERMS_URL and LABIC_PRIVACY_URL")
		}
	}
	// The site and its docs say that a credit is one Linux minute.
	if rate, _ := cfg.RateForOS("linux"); b.Site != "" && rate > 1 {
		return Builds{}, fmt.Errorf("LABIC_CREDITS_PER_MINUTE_LINUX must be 1 with LABIC_BUILD_SITE")
	}
	if b.RunnerURL == "" {
		b.RunnerURL = cfg.BaseURL
	}
	if parsed, err := url.Parse(b.RunnerURL); err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return Builds{}, fmt.Errorf("LABIC_BUILD_RUNNER_URL must be an absolute http or https URL")
	}
	if value := getenv("LABIC_BUILD_MAX_RUNNERS"); value != "" {
		limit, err := strconv.Atoi(value)
		if err != nil || limit <= 0 {
			return Builds{}, fmt.Errorf("LABIC_BUILD_MAX_RUNNERS must be a positive integer")
		}
		b.MaxRunners = limit
	}
	hour, err := MachineHourUSD(getenv)
	if err != nil {
		return Builds{}, err
	}
	b.MachineHourUSD = hour
	for name, into := range map[string]*float64{"LABIC_BUILD_DAILY_BUDGET_USD": &b.DailyBudgetUSD, "LABIC_BUILD_MONTHLY_BUDGET_USD": &b.MonthlyBudgetUSD} {
		if *into, err = dollars(getenv, name, 0); err != nil {
			return Builds{}, err
		}
		if *into > 0 && *into < b.MachineHourUSD {
			return Builds{}, fmt.Errorf("%s must cover an hour of a build machine, or no free build ever starts", name)
		}
	}
	if value := getenv("LABIC_BUILD_FREE_ACCOUNT_DAYS"); value != "" {
		days, err := strconv.Atoi(value)
		if err != nil || days < 0 {
			return Builds{}, fmt.Errorf("LABIC_BUILD_FREE_ACCOUNT_DAYS must be zero or a positive integer")
		}
		b.FreeAccountDays = days
	}
	for _, value := range strings.Fields(getenv("LABIC_OPERATOR_GITHUB_IDS")) {
		id, err := strconv.ParseInt(value, 10, 64)
		if err != nil || id <= 0 {
			return Builds{}, fmt.Errorf("LABIC_OPERATOR_GITHUB_IDS must be GitHub ids with spaces between them, not %q", value)
		}
		b.Operators = append(b.Operators, id)
	}
	for _, value := range strings.Fields(getenv("LABIC_BUILD_MINIMUM_CLIENTS")) {
		client := clientVersion.FindStringSubmatch(value)
		if client == nil {
			return Builds{}, fmt.Errorf("LABIC_BUILD_MINIMUM_CLIENTS must be clients such as ios/1.2.0 with spaces between them, not %q", value)
		}
		if b.MinimumClients == nil {
			b.MinimumClients = map[string]string{}
		}
		b.MinimumClients[client[1]] = client[2]
	}
	if value := getenv("LABIC_BUILD_DRAIN_TIMEOUT"); value != "" {
		timeout, err := time.ParseDuration(value)
		if err != nil || timeout < 0 {
			return Builds{}, fmt.Errorf("LABIC_BUILD_DRAIN_TIMEOUT must be a duration such as 60s, or 0")
		}
		b.DrainTimeout = timeout
	}
	b.StripeKey = getenv("LABIC_STRIPE_KEY")
	if b.StripeKey != "" {
		b.StripeWebhookSecret = getenv("LABIC_STRIPE_WEBHOOK_SECRET")
		b.StripePrices, b.StripeOldPrices = map[string]string{}, map[string]string{}
		for name, variable := range map[string]string{
			"starter": "LABIC_STRIPE_PRICE_STARTER", "team": "LABIC_STRIPE_PRICE_TEAM", "credits": "LABIC_STRIPE_PRICE_CREDITS",
		} {
			for i, price := range strings.Fields(getenv(variable)) {
				if i == 0 {
					b.StripePrices[name] = price
				} else {
					b.StripeOldPrices[price] = name
				}
			}
		}
		b.StripeLive = getenv("LABIC_STRIPE_LIVE") == "true"
		b.StripeTax = getenv("LABIC_STRIPE_TAX") == "true"
		b.StripePortal = getenv("LABIC_STRIPE_PORTAL")
		if b.StripePortal != "" && !strings.HasPrefix(b.StripePortal, "bpc_") {
			return Builds{}, fmt.Errorf("LABIC_STRIPE_PORTAL must be the id of a customer portal configuration (bpc_)")
		}
		if b.StripeLive && !stripe.ValidKey(b.StripeKey, true) {
			return Builds{}, fmt.Errorf("LABIC_STRIPE_LIVE=true needs a restricted live key (rk_live_)")
		}
		if !b.StripeLive && !stripe.ValidKey(b.StripeKey, false) {
			return Builds{}, fmt.Errorf("LABIC_STRIPE_KEY must be a test key unless LABIC_STRIPE_LIVE=true")
		}
		if b.StripeWebhookSecret == "" || b.StripePrices["starter"] == "" || b.StripePrices["team"] == "" || b.StripePrices["credits"] == "" {
			return Builds{}, fmt.Errorf("LABIC_STRIPE_WEBHOOK_SECRET, LABIC_STRIPE_PRICE_STARTER, LABIC_STRIPE_PRICE_TEAM and LABIC_STRIPE_PRICE_CREDITS are required with LABIC_STRIPE_KEY")
		}
	}
	switch b.Launcher {
	case "docker":
		if b.DockerImage == "" {
			return Builds{}, fmt.Errorf("LABIC_BUILD_DOCKER_IMAGE is required for the docker launcher")
		}
	case "gcp":
		if b.GCP.MachineType == "" {
			b.GCP.MachineType = "e2-standard-4"
		}
		if b.GCP.DiskType == "" {
			b.GCP.DiskType = "pd-balanced"
		}
		if value := getenv("LABIC_BUILD_GCP_DISK_GB"); value != "" {
			size, err := strconv.ParseInt(value, 10, 64)
			if err != nil || size < 20 {
				return Builds{}, fmt.Errorf("LABIC_BUILD_GCP_DISK_GB must be 20 or more, the size of the runner image")
			}
			b.GCP.DiskGB = size
		}
		if b.GCP.CredentialsFile == "" || b.GCP.Project == "" || len(b.GCP.Zones) == 0 || b.GCP.Image == "" {
			return Builds{}, fmt.Errorf("LABIC_BUILD_GCP_CREDENTIALS_FILE, _PROJECT, _ZONE and _IMAGE are required for the gcp launcher")
		}
		if !gcpImage.MatchString(b.GCP.Image) {
			return Builds{}, fmt.Errorf("LABIC_BUILD_GCP_IMAGE must be projects/<project>/global/images/<name> or projects/<project>/global/images/family/<family>, not %q", b.GCP.Image)
		}
		for _, zone := range b.GCP.Zones {
			if !gcpZone.MatchString(zone) {
				return Builds{}, fmt.Errorf("LABIC_BUILD_GCP_ZONE must be one zone or several with spaces between them, not %q", zone)
			}
		}
		// On the default network, builds of different customers can reach each other, and the internet can reach them.
		if b.GCP.Network == "" || path.Base(b.GCP.Network) == "default" || b.GCP.Subnet == "" {
			return Builds{}, fmt.Errorf("LABIC_BUILD_GCP_NETWORK and _SUBNET must name the network of deploy/gcp-network.sh, not the default network")
		}
		if !deploymentName.MatchString(b.Deployment) {
			return Builds{}, fmt.Errorf("LABIC_BUILD_DEPLOYMENT is required for the gcp launcher: up to 63 lowercase letters, digits, - and _")
		}
		// Launch tokens and signing secrets cross the network here.
		if !strings.HasPrefix(b.RunnerURL, "https://") {
			return Builds{}, fmt.Errorf("the gcp launcher needs an https runner URL")
		}
		// These builds serve customers, whose certificates a copy of the environment and the database must not open.
		if b.KMSKey == "" && getenv("LABIC_BUILD_ALLOW_LOCAL_KEY") != "true" {
			return Builds{}, fmt.Errorf("the gcp launcher needs LABIC_BUILD_KMS_KEY, or LABIC_BUILD_ALLOW_LOCAL_KEY=true to encrypt signing credentials with LABIC_BUILD_SECRETS_KEY only")
		}
	case "hosts":
		// Build hosts ask for work themselves.
		if b.DailyBudgetUSD > 0 || b.MonthlyBudgetUSD > 0 {
			return Builds{}, fmt.Errorf("LABIC_BUILD_DAILY_BUDGET_USD and _MONTHLY_BUDGET_USD count machines of the gcp and docker launchers, so they have no effect with LABIC_BUILD_LAUNCHER=hosts")
		}
	default:
		return Builds{}, fmt.Errorf("LABIC_BUILD_LAUNCHER must be docker, gcp or hosts")
	}
	// A site invites customers, whose builds must not share a kernel and whose sessions, sources and secrets must not cross a network in the clear.
	demo := getenv("LABIC_BUILD_DEMO") == "true" && b.Site == SitePreview
	if b.Site != "" && !demo {
		if b.Launcher == "docker" {
			return Builds{}, fmt.Errorf("LABIC_BUILD_LAUNCHER=docker does not isolate customers, so LABIC_BUILD_SITE refuses it")
		}
		if !strings.HasPrefix(cfg.BaseURL, "https://") || !strings.HasPrefix(b.RunnerURL, "https://") {
			return Builds{}, fmt.Errorf("LABIC_BASE_URL and LABIC_BUILD_RUNNER_URL must use https with LABIC_BUILD_SITE")
		}
		// Customers must be able to reach the operator and read what applies to them.
		if !cfg.Support.complete() {
			return Builds{}, fmt.Errorf("LABIC_SUPPORT_EMAIL, LABIC_TERMS_URL and LABIC_PRIVACY_URL are required with LABIC_BUILD_SITE")
		}
		if b.TermsVersion == "" {
			return Builds{}, fmt.Errorf("LABIC_TERMS_VERSION is required with LABIC_BUILD_SITE")
		}
	}
	return b, nil
}
