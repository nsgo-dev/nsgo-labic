package plans

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

func TestPrice(t *testing.T) {
	got := []string{None.Price()}
	for _, plan := range All {
		got = append(got, plan.Price())
	}
	if want := []string{"-", "$0", "$19/month", "$149/month", "Contract"}; !slices.Equal(got, want) {
		t.Fatalf("prices = %q, want %q", got, want)
	}
	if Dollars(PackCents) != "$15" || Dollars(1905) != "$19.05" {
		t.Fatalf("dollars = %q, %q", Dollars(PackCents), Dollars(1905))
	}
}

// A plan whose limits are lower than those of a smaller one would refuse packages after an upgrade.
func TestLargerPlansStoreMore(t *testing.T) {
	for i, plan := range All {
		if plan.PackageBytes > plan.StorageBytes || plan.PackageBytes > plan.SendBytes {
			t.Errorf("%s cannot store the largest packages of one build", plan.ID)
		}
		if i > 0 && (plan.StorageBytes < All[i-1].StorageBytes || plan.DownloadBytes < All[i-1].DownloadBytes || plan.SendBytes < All[i-1].SendBytes) {
			t.Errorf("%s has less than %s", plan.ID, All[i-1].ID)
		}
	}
	free := All[0]
	if None.Packages() != free.Packages() || None.SendBytes != free.SendBytes {
		t.Error("a workspace without a plan does not have the limits of the free one")
	}
}

// The design document explains the plans with the numbers of this package.
func TestDocumentShowsThePlans(t *testing.T) {
	data, err := os.ReadFile("../../docs/nsgo-cloud.md")
	if err != nil {
		t.Fatal(err)
	}
	document := string(data)
	gib := func(bytes int64) string { return thousands(bytes>>30) + " GiB" }
	choose := func(yes bool, a, b string) string {
		if yes {
			return a
		}
		return b
	}
	for name, cell := range map[string]func(Plan) string{
		"Price": func(p Plan) string {
			// The contract has a lowest price, which only the document names.
			return choose(p.Cents == Contract, "from $12,000/year", p.Price())
		},
		"Repositories":                        func(p Plan) string { return choose(p.Private, "public and private", "public") },
		"Included credits per month":          func(p Plan) string { return choose(p.Credits < 0, "by contract", thousands(p.Credits)) },
		"Builds per month":                    func(p Plan) string { return choose(p.Builds < 0, "no fixed limit", thousands(p.Builds)) },
		"Longest build":                       func(p Plan) string { return fmt.Sprintf("%d min", p.MaxMinutes) },
		"Signing secrets":                     func(p Plan) string { return choose(p.Signing, "yes", "no") },
		"Packages per build":                  func(p Plan) string { return gib(p.PackageBytes) },
		"Packages stored at one time":         func(p Plan) string { return gib(p.StorageBytes) },
		"Package downloads per month":         func(p Plan) string { return gib(p.DownloadBytes) },
		"Full-speed egress per build machine": func(p Plan) string { return gib(p.SendBytes) },
		"Package and log retention":           func(p Plan) string { return fmt.Sprintf("%d days", p.RetentionDays) },
		"Concurrent builds":                   func(p Plan) string { return fmt.Sprint(p.Concurrency) + choose(p.SelfHosted, ", adjustable", "") },
		"Members of a team workspace": func(p Plan) string {
			return choose(p.Members < 0, "no fixed limit", choose(p.Members == 1, "personal only", fmt.Sprint(p.Members)))
		},
		"Runners": func(p Plan) string { return choose(p.SelfHosted, "self-hosted option", "shared pool") },
	} {
		row := "| " + name + " |"
		for _, plan := range All {
			row += " " + cell(plan) + " |"
		}
		if !strings.Contains(document, "\n"+row+"\n") {
			t.Errorf("docs/nsgo-cloud.md has no row\n%s", row)
		}
	}
	if pack := fmt.Sprintf("**%s for %s**", Dollars(PackCents), thousands(PackCredits)); !strings.Contains(document, pack) {
		t.Errorf("docs/nsgo-cloud.md does not say %s", pack)
	}
}

// The script creates the prices that "labic-server check" compares with this package.
func TestSandboxPrices(t *testing.T) {
	data, err := os.ReadFile("../../scripts/stripe-sandbox.sh")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, match := range regexp.MustCompile(`price \$\w+ (\d+) nsgo_cloud_(\w+)`).FindAllStringSubmatch(string(data), -1) {
		got[match[2]] = match[1]
	}
	want := map[string]int64{"credits": PackCents}
	for _, plan := range All {
		if plan.Cents > 0 {
			want[plan.ID] = plan.Cents
		}
	}
	for name, cents := range want {
		if got[name] != fmt.Sprint(cents) {
			t.Errorf("the price of %s is %q cents in the script, want %d", name, got[name], cents)
		}
	}
	if len(got) != len(want) {
		t.Errorf("the script sells %v", got)
	}
}

func thousands(n int64) string {
	if n < 1000 {
		return fmt.Sprint(n)
	}
	return fmt.Sprintf("%d,%03d", n/1000, n%1000)
}

func TestForWorkspaceStorage(t *testing.T) {
	team := ForWorkspace(store.Workspace{Plan: "team"})
	if got := team.Packages(); got != (store.PackageLimits{Stored: 250 << 30, Downloaded: 400 << 30}) {
		t.Fatalf("limits = %+v", got)
	}
}
