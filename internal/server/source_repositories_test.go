package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/nsgo-dev/nsgo-labic/internal/buildrunner"
	"github.com/nsgo-dev/nsgo-labic/internal/githubclient"
	"github.com/nsgo-dev/nsgo-labic/internal/githubstub"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

var libraryRepo = githubclient.Repo{ID: 102, FullName: "acme/lib", Private: true}

// canRead gives a person more repositories of an installation, on GitHub and in the stored list.
func (b *buildHarness) canRead(t *testing.T, login string, installationID int64, repos ...githubclient.Repo) {
	t.Helper()
	ctx := context.Background()
	user, err := b.store.UserByLogin(ctx, login)
	if err != nil {
		t.Fatal(err)
	}
	installation, err := b.store.UpsertInstallation(ctx, user.ID, installationID, "acme")
	if err != nil {
		t.Fatal(err)
	}
	token := login + "-token"
	if b.github.repos[token] == nil {
		b.github.repos[token] = map[int64][]githubclient.Repo{}
	}
	all := append(slices.Clone(b.github.repos[token][installationID]), repos...)
	b.github.repos[token][installationID] = all
	rows := []store.Repository{}
	for _, repo := range all {
		rows = append(rows, store.Repository{GitHubID: repo.ID, FullName: repo.FullName, Private: repo.Private, DefaultBranch: "main"})
	}
	if err := b.store.ReplaceRepositories(ctx, user.ID, installation.ID, rows); err != nil {
		t.Fatal(err)
	}
}

func (b *buildHarness) source(t *testing.T, path, source string) (int, string) {
	t.Helper()
	resp, body := b.postFormBody(t, path, url.Values{"csrf": {b.cookie(t, csrfCookie)}, "repository": {"101"}, "source": {source}})
	return resp.StatusCode, body
}

const allowPath = "/workspace/source-repositories"

// claimSpec returns what a runner gets for the last machine.
func (b *buildHarness) claimSpec(t *testing.T) (int, buildrunner.Spec) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, b.server.URL+buildrunner.ClaimPath, strings.NewReader(fmt.Sprintf(`{"protocol": %d, "session_token": %q}`, buildrunner.Protocol, strings.Repeat("s", 40))))
	req.Header.Set("Authorization", "Bearer "+b.machines.last(t).LaunchToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var spec buildrunner.Spec
	if resp.StatusCode == http.StatusOK {
		if err := json.NewDecoder(resp.Body).Decode(&spec); err != nil {
			t.Fatal(err)
		}
	}
	return resp.StatusCode, spec
}

// startAlone ends the builds before it, which would hold it back.
func (b *buildHarness) startAlone(t *testing.T) {
	t.Helper()
	open, err := b.store.OpenBuilds(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, build := range open {
		b.app.endBuild(context.Background(), build.ID, store.BuildCancelled, "")
	}
	b.start(t)
}

func (b *buildHarness) actions(t *testing.T) map[string]string {
	t.Helper()
	events, err := b.store.WorkspaceEvents(context.Background(), b.workspaceID, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]string{}
	for _, event := range events {
		if seen[event.Action] == "" {
			seen[event.Action] = event.Actor + ": " + event.Subject
		}
	}
	return seen
}

func TestSourceRepositories(t *testing.T) {
	h := newBuildHarness(t, "https://api.github.test", "starter")
	if _, page := h.get(t, "/workspace"); strings.Contains(page, `id="sources"`) {
		t.Fatal("the page offers something without a second private repository")
	}
	h.canRead(t, "alice", 10, libraryRepo)
	if _, page := h.get(t, "/workspace"); !strings.Contains(page, "Private code from other repositories") || !strings.Contains(page, `<option value="101" selected>acme/one</option>`) || !strings.Contains(page, `<option value="102" selected>acme/lib</option>`) {
		t.Fatal("the page does not offer the private repository")
	}

	h.startAlone(t)
	if status, spec := h.claimSpec(t); status != http.StatusOK || spec.SourceToken != "source-10-101" || len(spec.Repositories) != 0 || spec.GitHub != "https://api.github.test" {
		t.Fatalf("claim = %d, %+v", status, spec)
	}

	if status, page := h.source(t, allowPath, "999"); status != http.StatusNotFound || !strings.Contains(page, `id="sources"`) {
		t.Fatalf("allow an unknown repository = %d", status)
	}
	if status, _ := h.source(t, allowPath, "102"); status != http.StatusSeeOther && status != http.StatusOK {
		t.Fatalf("allow = %d", status)
	}
	if _, page := h.get(t, "/workspace"); !strings.Contains(page, `<b>acme/one</b> <span class="dim">reads</span> <b>acme/lib</b>`) || !strings.Contains(page, `allowed by alice`) {
		t.Fatal("the page does not show the allowed repository")
	}
	// Only the repository that is built joins the workspace.
	if repos, err := h.store.WorkspaceRepositories(context.Background(), h.workspaceID); err != nil || len(repos) != 1 {
		t.Fatalf("repositories = %+v, %v", repos, err)
	}

	h.startAlone(t)
	if status, spec := h.claimSpec(t); status != http.StatusOK || spec.SourceToken != "source-10-101-102" || !slices.Equal(spec.Repositories, []string{"acme/lib"}) || len(spec.Notes) != 0 {
		t.Fatalf("claim = %d, %+v", status, spec)
	}
	if seen := h.actions(t); seen["source_repository_allowed"] != "alice: acme/lib for acme/one" || !strings.HasSuffix(seen["source_repository_used"], " acme/lib") {
		t.Fatalf("audit = %v", seen)
	}

	// Every build asks again.
	left := func(when, reason string) {
		t.Helper()
		h.startAlone(t)
		status, spec := h.claimSpec(t)
		if status != http.StatusOK || spec.SourceToken != "source-10-101" || len(spec.Repositories) != 0 || len(spec.Notes) != 1 || !strings.HasPrefix(spec.Notes[0], "This build cannot read acme/lib: "+reason) {
			t.Fatalf("%s: claim = %d, %+v", when, status, spec)
		}
	}
	repos := h.github.repos["alice-token"][10]
	h.github.repos["alice-token"][10] = repos[:1]
	left("the admin lost access", "alice, who allowed it, cannot read it on GitHub any more")
	h.github.repos["alice-token"][10] = repos
	h.github.accessErr = fmt.Errorf("%w: %w", githubclient.ErrGone, errors.New("404"))
	left("the App lost access", "the GitHub App has no access")
	h.github.accessErr = fmt.Errorf("%w: 403", githubclient.ErrRefused)
	left("GitHub refuses", "GitHub did not confirm access")

	// An outage is no answer, so the runner asks again.
	h.github.accessErr = errors.New("outage")
	h.startAlone(t)
	if status, _ := h.claimSpec(t); status != http.StatusServiceUnavailable {
		t.Fatalf("claim during an outage = %d", status)
	}
	h.github.accessErr = nil
	if status, spec := h.claimSpec(t); status != http.StatusOK || spec.SourceToken != "source-10-101-102" {
		t.Fatalf("claim after the outage = %d, %+v", status, spec)
	}

	// So does the plan, which can end while a build waits.
	h.startAlone(t)
	if err := h.store.SetWorkspacePlan(context.Background(), h.workspaceID, ""); err != nil {
		t.Fatal(err)
	}
	if status, spec := h.claimSpec(t); status != http.StatusOK || spec.SourceToken != "source-10-101" || len(spec.Repositories) != 0 || !slices.ContainsFunc(spec.Notes, func(note string) bool {
		return strings.Contains(note, "the plan does not include private repositories")
	}) {
		t.Fatalf("claim after the plan ended = %d, %+v", status, spec)
	}
	if err := h.store.SetWorkspacePlan(context.Background(), h.workspaceID, "starter"); err != nil {
		t.Fatal(err)
	}

	if status, _ := h.source(t, allowPath+"/delete", "102"); status != http.StatusSeeOther && status != http.StatusOK {
		t.Fatalf("remove = %d", status)
	}
	h.startAlone(t)
	if _, spec := h.claimSpec(t); spec.SourceToken != "source-10-101" || len(spec.Notes) != 0 {
		t.Fatalf("claim = %+v", spec)
	}
	if seen := h.actions(t); !strings.HasPrefix(seen["source_repository_removed"], "alice: acme/lib") {
		t.Fatalf("audit = %v", seen)
	}
}

// TestSourceOfAFormerAdmin takes the right away from the one who allowed a repository, while the workspace has another admin.
func TestSourceOfAFormerAdmin(t *testing.T) {
	ctx := context.Background()
	h := newBuildHarness(t, "", "starter")
	h.canRead(t, "alice", 10, libraryRepo)
	alice, err := h.store.UserByLogin(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := h.store.UpsertUser(ctx, 2, "bob", "", "")
	if err != nil {
		t.Fatal(err)
	}
	team, err := h.store.CreateWorkspace(ctx, bob.ID, "Acme", h.app.now())
	if err != nil {
		t.Fatal(err)
	}
	build := store.Build{WorkspaceID: team.ID, RepositoryGitHubID: 101, InstallationGitHubID: 10}
	source := store.SourceRepository{WorkspaceID: team.ID, RepositoryGitHubID: 101, GitHubID: 102, FullName: "acme/lib", UserID: alice.ID, Login: "alice"}
	const gone = "alice, who allowed it, is no admin of this workspace any more"
	if reason, err := h.app.sourceRefusal(ctx, build, source); err != nil || reason != gone {
		t.Fatalf("a stranger: %q, %v", reason, err)
	}
	for role, want := range map[store.Role]string{store.RoleDeveloper: gone, store.RoleAdmin: ""} {
		invitation, err := h.store.Invite(ctx, store.Invitation{WorkspaceID: team.ID, GitHubID: 1, Role: role, ExpiresAt: h.app.now().Add(invitationTTL)})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.store.AcceptInvitation(ctx, invitation.ID, alice, -1, h.app.now()); err != nil {
			t.Fatal(err)
		}
		if reason, err := h.app.sourceRefusal(ctx, build, source); err != nil || reason != want {
			t.Fatalf("as %s: %q, %v", role, reason, err)
		}
		if err := h.store.RemoveMember(ctx, team.ID, alice.ID); err != nil {
			t.Fatal(err)
		}
	}
}

// TestBuildReadsAllowedRepositories runs the real runner with a private Go module and a private submodule.
func TestBuildReadsAllowedRepositories(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the nsgo stand-in is a shell script")
	}
	library := map[string]string{"go.mod": "module github.com/acme/lib\n", "lib.go": "package lib\n\nconst Name = \"private library\"\n"}
	sums, err := githubstub.GoSum("github.com/acme/lib", "v1.0.0", library)
	if err != nil {
		t.Fatal(err)
	}
	source := newSourceServer(t, map[string]string{
		"nsgo.yaml": "name: Demo\n", "go.mod": "module example.com/demo\n\ngo 1.26\n\nrequire github.com/acme/lib v1.0.0\n", "go.sum": sums,
		"main.go": "package main\n\nimport \"github.com/acme/lib\"\n\nfunc main() { println(lib.Name) }\n",
	})
	if err := source.git.Add("acme/lib", githubstub.Source{Files: library, Tags: []string{"v1.0.0"}}); err != nil {
		t.Fatal(err)
	}
	source.ids["acme/lib"] = "102"
	h := newSourceHarness(t, source, "starter")
	h.canRead(t, "alice", 10, libraryRepo)
	nsgo := filepath.Join(t.TempDir(), "nsgo")
	if err := os.WriteFile(nsgo, []byte("#!/bin/sh\nset -e\n[ $1 != version ] || exit 0\nmkdir -p \"$5/releases\"\ngo run .\nprintf package >\"$5/releases/demo.deb\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOPROXY", "direct")
	run := func() (store.Build, string) {
		t.Helper()
		h.start(t)
		launch := h.machines.last(t)
		runner := &buildrunner.Runner{URL: h.server.URL, LaunchToken: launch.LaunchToken, WorkDir: filepath.Join(t.TempDir(), "w"), Command: nsgo, Go: "go"}
		if err := runner.Run(context.Background()); err != nil {
			t.Fatal(err)
		}
		build := h.latest(t)
		lines, err := h.store.BuildLogsAfter(context.Background(), build.ID, 0, 1000)
		if err != nil {
			t.Fatal(err)
		}
		log := ""
		for _, line := range lines {
			log += line.Text + "\n"
		}
		return build, log
	}
	if build, log := run(); build.Status != store.BuildFailed || !strings.Contains(build.Reason, "acme/lib does not exist, or is private and not open to builds of this repository") {
		t.Fatalf("build = %+v\n%s", build, log)
	}
	h.source(t, allowPath, "102")
	source.mu.Lock()
	source.token, source.revoked = "source-10-101-102", false
	source.mu.Unlock()
	if build, log := run(); build.Status != store.BuildSucceeded || !strings.Contains(log, "private library") {
		t.Fatalf("build = %+v\n%s", build, log)
	}
}

func TestBuildKnowsItsNSGo(t *testing.T) {
	h := newBuildHarness(t, "", "starter")
	version := func() string {
		t.Helper()
		if resp := h.postForm(t, "/builds", h.form(t, url.Values{"app_dir": {"apps/notes"}})); resp.StatusCode != http.StatusSeeOther {
			t.Fatalf("start = %d", resp.StatusCode)
		}
		return h.latest(t).NSGoVersion
	}
	const require = "module example.com/app\n\nrequire (\n\tgithub.com/nsgo-dev/nsgo %s\n)\n"
	h.github.contents = map[string]string{"go.mod": fmt.Sprintf(require, "v0.5.0"), "apps/go.mod": fmt.Sprintf(require, "v0.7.1")}
	if got := version(); got != "v0.7.1" {
		t.Fatalf("version = %q", got)
	}
	if _, page := h.get(t, fmt.Sprintf("/builds/%d", h.latest(t).ID)); !strings.Contains(page, `<dt>NSGo</dt><dd class="mono">v0.7.1</dd>`) {
		t.Fatal("the page does not show the version")
	}
	h.github.contents["apps/go.mod"] = fmt.Sprintf(require, "v0.8.1-nightly.20261201")
	if got := version(); got != "v0.8.1-nightly.20261201" {
		t.Fatalf("version = %q", got)
	}
	// What cannot be read is the build's to report.
	replaced := "module example.com/app\n\nrequire github.com/nsgo-dev/nsgo v0.0.0-00010101000000-000000000000\n\nreplace github.com/nsgo-dev/nsgo => github.com/acme/nsgo v0.8.0\n"
	for _, content := range []string{"", "module example.com/app\n", "<html>", replaced} {
		h.github.contents["apps/go.mod"] = content
		if got := version(); got != "" {
			t.Fatalf("version of %q = %q", content, got)
		}
	}
	h.github.fileErr = errors.New("outage")
	if got := version(); got != "" {
		t.Fatalf("version during an outage = %q", got)
	}
}
