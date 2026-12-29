package config

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/nsgo-dev/nsgo-labic/internal/stripe"
)

// Builds configures NSGo Cloud builds. They are off by default.
type Builds struct {
	Enabled bool
	// SecretsKey encrypts signing secrets. It is separate from SecretKey, so
	// rotating or leaking one does not affect the other.
	SecretsKey []byte
	// OldSecretsKeys can still open secrets until they are rotated.
	OldSecretsKeys [][]byte
	// ArtifactDir holds packages, or only uploads in progress when S3 is set.
	ArtifactDir string
	S3          BuildsS3
	// RunnerURL is the control plane address that runners use.
	RunnerURL string
	// Site shows the product pages: SitePreview, SitePublic or empty for none.
	Site string
	// CommitStatus shows results on GitHub commits.
	CommitStatus bool
	// FreeAccountDays is how old a GitHub account must be for free builds.
	FreeAccountDays int
	// MaxRunners caps machines across all accounts, which caps spending.
	MaxRunners    int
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
	Zone            string
	MachineType     string
	Image           string
	Network         string
	Subnet          string
}

const (
	// SitePreview says on every page that nothing is on sale.
	SitePreview = "preview"
	SitePublic  = "public"
)

func loadBuilds(getenv func(string) string, cfg Config) (Builds, error) {
	b := Builds{
		Enabled:     getenv("LABIC_BUILDS_ENABLED") == "true" || getenv("LABIC_BUILDS_ENABLED") == "1",
		SecretsKey:  []byte(getenv("LABIC_BUILD_SECRETS_KEY")),
		ArtifactDir: strings.TrimSpace(getenv("LABIC_BUILD_ARTIFACT_DIR")),
		S3: BuildsS3{
			BucketURL: getenv("LABIC_BUILD_S3_BUCKET_URL"),
			Region:    getenv("LABIC_BUILD_S3_REGION"),
			KeyID:     getenv("LABIC_BUILD_S3_ACCESS_KEY_ID"),
			SecretKey: getenv("LABIC_BUILD_S3_SECRET_ACCESS_KEY"),
		},
		RunnerURL:       strings.TrimRight(getenv("LABIC_BUILD_RUNNER_URL"), "/"),
		Site:            getenv("LABIC_BUILD_SITE"),
		CommitStatus:    getenv("LABIC_BUILD_COMMIT_STATUS") == "true" || getenv("LABIC_BUILD_COMMIT_STATUS") == "1",
		MaxRunners:      10,
		FreeAccountDays: 30,
		Launcher:        getenv("LABIC_BUILD_LAUNCHER"),
		DockerImage:     getenv("LABIC_BUILD_DOCKER_IMAGE"),
		DockerNetwork:   getenv("LABIC_BUILD_DOCKER_NETWORK"),
		GCP: BuildsGCP{
			CredentialsFile: getenv("LABIC_BUILD_GCP_CREDENTIALS_FILE"),
			Project:         getenv("LABIC_BUILD_GCP_PROJECT"),
			Zone:            getenv("LABIC_BUILD_GCP_ZONE"),
			MachineType:     getenv("LABIC_BUILD_GCP_MACHINE_TYPE"),
			Image:           getenv("LABIC_BUILD_GCP_IMAGE"),
			Network:         getenv("LABIC_BUILD_GCP_NETWORK"),
			Subnet:          getenv("LABIC_BUILD_GCP_SUBNET"),
		},
	}
	if !b.Enabled {
		return Builds{}, nil
	}
	if len(b.SecretsKey) < 32 {
		return Builds{}, fmt.Errorf("LABIC_BUILD_SECRETS_KEY must be at least 32 characters")
	}
	if string(b.SecretsKey) == string(cfg.SecretKey) {
		return Builds{}, fmt.Errorf("LABIC_BUILD_SECRETS_KEY must differ from LABIC_SECRET_KEY")
	}
	for _, key := range strings.Fields(getenv("LABIC_BUILD_SECRETS_OLD_KEYS")) {
		b.OldSecretsKeys = append(b.OldSecretsKeys, []byte(key))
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
	if b.Site != "" && b.Site != SitePreview && b.Site != SitePublic {
		return Builds{}, fmt.Errorf("LABIC_BUILD_SITE must be preview or public")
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
	if value := getenv("LABIC_BUILD_FREE_ACCOUNT_DAYS"); value != "" {
		days, err := strconv.Atoi(value)
		if err != nil || days < 0 {
			return Builds{}, fmt.Errorf("LABIC_BUILD_FREE_ACCOUNT_DAYS must be zero or a positive integer")
		}
		b.FreeAccountDays = days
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
		if b.GCP.CredentialsFile == "" || b.GCP.Project == "" || b.GCP.Zone == "" || b.GCP.Image == "" {
			return Builds{}, fmt.Errorf("LABIC_BUILD_GCP_CREDENTIALS_FILE, _PROJECT, _ZONE and _IMAGE are required for the gcp launcher")
		}
		// Launch tokens and signing secrets cross the network here.
		if !strings.HasPrefix(b.RunnerURL, "https://") {
			return Builds{}, fmt.Errorf("the gcp launcher needs an https runner URL")
		}
	case "hosts":
		// Build hosts ask for work themselves.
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
	}
	return b, nil
}
