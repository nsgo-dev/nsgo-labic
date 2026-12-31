package server

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/buildrunner"
	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

var packageLinks = regexp.MustCompile(`/builds/\d+/packages/\d+`)

// claim starts the newest build as its runner. sendPackage uses the session "session".
func (b *buildHarness) claim(t *testing.T, session string) {
	t.Helper()
	if _, err := b.store.ClaimBuild(context.Background(), hashToken(b.machines.last(t).LaunchToken), hashToken(session), b.app.now()); err != nil {
		t.Fatal(err)
	}
}

func (b *buildHarness) packageUsage(t *testing.T) store.PackageUsage {
	t.Helper()
	usage, err := b.store.PackageUsage(context.Background(), b.workspaceID, buildPeriodStart(b.app.now()))
	if err != nil {
		t.Fatal(err)
	}
	return usage
}

func (b *buildHarness) setPlan(t *testing.T, plan string) {
	t.Helper()
	if err := b.store.SetWorkspacePlan(context.Background(), b.workspaceID, plan); err != nil {
		t.Fatal(err)
	}
}

func TestFullWorkspaceKeepsItsPackages(t *testing.T) {
	h := newBuildHarness(t, "", "team")
	ctx := context.Background()
	// An earlier build took all of the Starter plan's 25 GiB but eight bytes.
	earlier := h.start(t)
	h.claim(t, "earlier")
	big, err := h.store.ReserveBuildArtifact(ctx, store.BuildArtifact{BuildID: earlier.ID, Name: "big", Size: 25<<30 - 8, SHA256: "a", StorageKey: "k", ExpiresAt: h.app.now().Add(time.Hour)}, store.ArtifactLimits{Bytes: 1 << 50, Files: 5})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.CommitBuildArtifact(ctx, big.ID, h.app.now().AddDate(0, 0, 7)); err != nil {
		t.Fatal(err)
	}
	build := h.start(t)
	h.claim(t, "session")
	if got := h.sendPackage(t, "app.deb", "package"); got != http.StatusNoContent {
		t.Fatalf("upload = %d", got)
	}
	announce := func(name, content string) (int, *cloudapi.Error) {
		t.Helper()
		status, body := h.runnerSend(t, http.MethodPost, buildrunner.UploadPath, "session", announcement(name, content))
		var answer cloudapi.ErrorBody
		if status != http.StatusOK {
			if err := json.Unmarshal([]byte(body), &answer); err != nil {
				t.Fatalf("%d %s: %v", status, body, err)
			}
		}
		return status, answer.Error
	}
	// The workspace moves to the plan that has one byte left.
	h.setPlan(t, "starter")
	status, refused := announce("two.deb", "xx")
	if status != http.StatusPaymentRequired || refused.Code != cloudapi.CodePackagesExhausted || !strings.Contains(refused.Message, "two.deb") || !strings.Contains(refused.Message, "25 GiB") {
		t.Fatalf("a package over the limit = %d %+v", status, refused)
	}
	if status, refused := announce("one.deb", "x"); status != http.StatusOK {
		t.Fatalf("a package that fits = %d %+v", status, refused)
	}

	// Now it is far over its limit. It can neither add a package nor start a build that would end without one.
	h.setPlan(t, "")
	if status, refused := announce("three.deb", "x"); status != http.StatusPaymentRequired || !strings.Contains(refused.Message, "2 GiB") {
		t.Fatalf("a package of a full workspace = %d %+v", status, refused)
	}
	h.github.repos["alice-token"][10][0].Private = false
	if resp := h.postForm(t, "/builds", h.form(t, nil)); resp.StatusCode != http.StatusPaymentRequired {
		t.Fatalf("start = %d", resp.StatusCode)
	}
	_, page := h.get(t, "/builds/"+apiID(build.ID))
	if resp, body := h.get(t, packageLinks.FindString(page)); resp.StatusCode != http.StatusOK || body != "package" {
		t.Fatalf("download = %d %q", resp.StatusCode, body)
	}
	if _, page := h.get(t, "/billing"); !strings.Contains(page, "25 GiB <small>of 2 GiB</small>") || !strings.Contains(page, "New packages are refused until older ones expire") {
		t.Fatal("billing does not show that the storage is full")
	}
}

func TestDownloadsAreCounted(t *testing.T) {
	h := newBuildHarness(t, "", "starter")
	build := h.start(t)
	h.claim(t, "session")
	if got := h.sendPackage(t, "app.deb", "package"); got != http.StatusNoContent {
		t.Fatalf("upload = %d", got)
	}
	_, page := h.get(t, "/builds/"+apiID(build.ID))
	link := packageLinks.FindString(page)
	h.get(t, link)
	h.get(t, link)
	if usage := h.packageUsage(t); usage != (store.PackageUsage{Stored: 7, Served: 14}) {
		t.Fatalf("usage = %+v", usage)
	}
	req, _ := http.NewRequest(http.MethodHead, h.server.URL+link, nil)
	resp, err := h.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if usage := h.packageUsage(t); resp.StatusCode != http.StatusOK || usage.Served != 14 {
		t.Fatalf("a request without a body counted: %d %+v", resp.StatusCode, usage)
	}

	// A bucket sends the package itself, so each link counts as one download.
	h.app.UsePackageStore(&linkStore{files: map[string]string{}})
	if resp, _ := h.get(t, link); resp.StatusCode != http.StatusFound {
		t.Fatalf("download = %d", resp.StatusCode)
	}
	if usage := h.packageUsage(t); usage != (store.PackageUsage{Stored: 7, Served: 14, Linked: 7}) {
		t.Fatalf("usage = %+v", usage)
	}
	// Used up downloads refuse new packages and no download.
	if err := h.store.AddPackageDownload(context.Background(), h.workspaceID, buildPeriodStart(h.app.now()), 0, 50<<30); err != nil {
		t.Fatal(err)
	}
	if status, body := h.runnerSend(t, http.MethodPost, buildrunner.UploadPath, "session", announcement("new.deb", "x")); status != http.StatusPaymentRequired || !strings.Contains(body, "next month") {
		t.Fatalf("a new package = %d %s", status, body)
	}
	if resp, _ := h.get(t, link); resp.StatusCode != http.StatusFound {
		t.Fatalf("download = %d", resp.StatusCode)
	}
	if _, page := h.get(t, "/billing"); !strings.Contains(page, "New packages are refused until next month") {
		t.Fatal("billing does not show that the downloads are used up")
	}
}

func TestMachineReportsWhatItSent(t *testing.T) {
	for body, want := range map[string]int64{
		`{"succeeded":true,"reason":"","sent_bytes":1234}`:              1234,
		`{"succeeded":true,"reason":""}`:                                0,
		`{"succeeded":true,"reason":"","sent_bytes":-5}`:                0,
		`{"succeeded":true,"reason":"","sent_bytes":99999999999999999}`: 0,
	} {
		h := newBuildHarness(t, "", "starter")
		h.start(t)
		if got := h.machines.last(t).SendBytes; got != 10<<30 {
			t.Fatalf("the machine may send %d bytes", got)
		}
		h.claim(t, "session")
		if got := h.runnerPost(t, buildrunner.FinishPath, "session", body); got != http.StatusNoContent {
			t.Fatalf("finish = %d", got)
		}
		if build := h.latest(t); build.Status != store.BuildSucceeded || build.SentBytes != want {
			t.Fatalf("%s: build = %+v", body, build)
		}
	}
}

// budgetHarness has a budget for two hours of machine time in a day and sixty in a month.
func budgetHarness(t *testing.T) (*buildHarness, *bytes.Buffer) {
	t.Helper()
	h := buildHarnessWith(t, "", "", func(b *config.Builds) { b.MachineHourUSD, b.DailyBudgetUSD, b.MonthlyBudgetUSD = 0.5, 1, 30 })
	h.github.repos["alice-token"][10][0].Private = false
	h.app.now, h.app.started = func() time.Time { return h.clock }, h.clock
	// Credits must not be what stops a build here.
	if _, err := h.store.SetBuildCredits(context.Background(), store.CreditEntry{WorkspaceID: h.workspaceID, Key: "test", Credits: 100_000, CreatedAt: h.clock}); err != nil {
		t.Fatal(err)
	}
	logs, before := &bytes.Buffer{}, slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(logs, nil)))
	t.Cleanup(func() { slog.SetDefault(before) })
	return h, logs
}

func (b *buildHarness) maintainAt(t *testing.T, at time.Time) {
	t.Helper()
	b.clock = at
	if err := b.app.MaintainBuilds(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// runFor lets a machine of the plan build for the time.
func (b *buildHarness) runFor(t *testing.T, plan string, length time.Duration) {
	t.Helper()
	b.setPlan(t, plan)
	build := b.start(t)
	if build.Status != store.BuildLaunching {
		t.Fatalf("a build of %s waits: %+v", plan, build)
	}
	b.claim(t, "session")
	b.clock = b.clock.Add(length)
	b.end(t, build)
	b.setPlan(t, "")
}

func (b *buildHarness) end(t *testing.T, build store.Build) {
	t.Helper()
	if !b.app.endBuild(context.Background(), build.ID, store.BuildSucceeded, "") {
		t.Fatalf("build %d did not end", build.ID)
	}
}

func TestBudgetStopsFreeBuildsOnly(t *testing.T) {
	h, logs := budgetHarness(t)
	noon := h.clock
	h.runFor(t, "team", 100*time.Minute)

	// 20 minutes are left of the two hours, and a free build can need 45.
	if resp := h.postForm(t, "/builds", h.form(t, nil)); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("a free build over the budget = %d", resp.StatusCode)
	}
	audit, err := h.store.WorkspaceEvents(context.Background(), h.workspaceID, 0, 1)
	if err != nil || !strings.Contains(audit[0].Subject, "paused until 2026-12-11 (UTC)") {
		t.Fatalf("audit = %+v, %v", audit, err)
	}
	h.maintainAt(t, h.clock.Add(time.Minute))
	h.maintainAt(t, h.clock.Add(time.Minute))
	if got := strings.Count(logs.String(), "the build budget is used up, so free builds stopped"); got != 1 {
		t.Fatalf("the operator was told %d times\n%s", got, logs)
	}

	// At the end of the day a short build fits again, and the operator hears nothing more about that day.
	afternoon := h.clock
	h.maintainAt(t, noon.Truncate(24*time.Hour).Add(24*time.Hour-10*time.Minute))
	if strings.Contains(logs.String(), "80 percent") {
		t.Fatalf("a budget that was used up is reported again\n%s", logs)
	}
	h.clock = afternoon

	// Paid builds go on, also beyond the budget.
	for range 3 {
		h.runFor(t, "starter", time.Hour)
	}
	// The next day has a new budget.
	h.clock = noon.AddDate(0, 0, 1)
	if build := h.start(t); build.Status != store.BuildLaunching {
		t.Fatalf("a free build of the next day = %+v", build)
	}
}

func TestQueuedFreeBuildWaitsForTheBudget(t *testing.T) {
	h, logs := budgetHarness(t)
	h.setPlan(t, "team")
	paid := h.start(t)
	h.claim(t, "session")
	h.clock = h.clock.Add(10 * time.Minute)
	h.setPlan(t, "")
	// The paid build holds 90 minutes and has used ten. So the free one may be created, and cannot start beside it.
	waiting := h.start(t)
	if waiting.Status != store.BuildQueued {
		t.Fatalf("free build = %+v", waiting)
	}
	page := "/builds/" + apiID(waiting.ID)
	if _, body := h.get(t, page); !strings.Contains(body, "the builds that run now may need the rest of the spending limit for free builds") || strings.Contains(body, "2026-12-11") {
		t.Fatal("the page does not say why the build waits")
	}
	h.app.watchBudget(context.Background(), h.clock)
	if strings.Contains(logs.String(), "budget") {
		t.Fatalf("time that a machine only holds was reported as used\n%s", logs)
	}
	h.end(t, paid)
	h.maintainAt(t, h.clock)
	if got := h.latest(t); got.ID != waiting.ID || got.Status != store.BuildLaunching {
		t.Fatalf("the free build did not start after the machine was gone: %+v", got)
	}
	if _, body := h.get(t, page); strings.Contains(body, "spending limit") {
		t.Fatal("a build that started still waits")
	}
}

func TestBudgetEndsAFreeBuildWithItsReason(t *testing.T) {
	h, _ := budgetHarness(t)
	noon := h.clock
	h.setPlan(t, "enterprise")
	paid := h.start(t)
	h.claim(t, "session")
	h.setPlan(t, "")
	waiting := h.start(t)
	h.clock = noon.Add(2 * time.Hour)
	h.end(t, paid)
	h.maintainAt(t, noon.Add(3*time.Hour))
	if got := h.latest(t); got.Status != store.BuildQueued {
		t.Fatalf("free build = %+v", got)
	}
	h.maintainAt(t, noon.Add(buildQueueTimeout+time.Minute))
	got := h.latest(t)
	if got.ID != waiting.ID || got.Status != store.BuildError || !strings.Contains(got.Reason, "spending limit for free builds is reached until 2026-12-11 (UTC)") || got.BilledCredits != 0 {
		t.Fatalf("free build = %+v", got)
	}
}

func TestOperatorHearsOfTheBudgetBeforeItEnds(t *testing.T) {
	h, logs := budgetHarness(t)
	h.app.cfg.Builds.DailyBudgetUSD, h.app.cfg.Builds.MonthlyBudgetUSD = 0, 5 // Ten hours of machine time.
	for range 4 {
		h.maintainAt(t, h.clock)
		if strings.Contains(logs.String(), "budget") {
			t.Fatalf("reported too early\n%s", logs)
		}
		h.runFor(t, "enterprise", 2*time.Hour)
	}
	h.maintainAt(t, h.clock)
	h.maintainAt(t, h.clock.Add(time.Minute))
	if got := strings.Count(logs.String(), "80 percent of the build budget is used"); got != 1 || strings.Contains(logs.String(), "stopped") {
		t.Fatalf("the operator was told %d times\n%s", got, logs)
	}
	if !strings.Contains(logs.String(), "used_usd=4.00 budget_usd=5.00") {
		t.Fatalf("logs:\n%s", logs)
	}
}

func TestBudgetAsMachineTime(t *testing.T) {
	h := newBuildHarness(t, "", "")
	h.app.cfg.Builds.MachineHourUSD = 0.15
	if budget := h.app.buildBudget(); budget != (store.MachineTime{}) {
		t.Fatalf("a deployment without a budget has %+v", budget)
	}
	h.app.cfg.Builds.DailyBudgetUSD, h.app.cfg.Builds.MachineHourUSD = 1e6, 0.000001
	if budget := h.app.buildBudget(); budget.Day <= 0 || budget.Month != 0 {
		t.Fatalf("a very large budget = %+v", budget)
	}
}
