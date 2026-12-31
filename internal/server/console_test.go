package server

import (
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/signing"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

func pageHeading(t *testing.T, page string) string {
	t.Helper()
	match := regexp.MustCompile(`<h1>([^<]*)</h1>`).FindAllStringSubmatch(page, -1)
	if len(match) != 1 {
		t.Fatalf("the page has %d headings of the first level", len(match))
	}
	return match[0][1]
}

func TestConsolePagesHaveTheirOwnRoutes(t *testing.T) {
	h := newBuildHarness(t, "", "starter")
	for path, heading := range map[string]string{"/builds/new": "New build", "/triggers": "Triggers", "/signing": "Signing"} {
		resp, page := h.get(t, path)
		if resp.StatusCode != http.StatusOK || pageHeading(t, page) != heading {
			t.Errorf("%s = %d %q", path, resp.StatusCode, pageHeading(t, page))
		}
		if !strings.Contains(page, `class="btn wide new" href="/builds/new"`) {
			t.Errorf("%s has no button for a new build", path)
		}
		if current := `href="` + path + `" aria-current="page"`; path != "/builds/new" && !strings.Contains(page, current) {
			t.Errorf("%s is not marked in the navigation", path)
		}
	}
	if resp, _ := h.get(t, "/builds/nonsense"); resp.StatusCode != http.StatusNotFound {
		t.Errorf("an address that is no build = %d", resp.StatusCode)
	}

	// Links from before these pages existed name a section of the builds page, which only a script can see.
	h.start(t)
	if _, page := h.get(t, "/builds"); !strings.Contains(page, `/static/anchors.js`) || !strings.Contains(page, `id="new-build"`) || !strings.Contains(page, `id="builds"`) {
		t.Error("the builds page does not follow old links")
	}
	_, script := h.get(t, "/static/anchors.js")
	for _, want := range []string{`"#triggers": "/triggers"`, `"#signing": "/signing"`, `"/builds/new"`} {
		if !strings.Contains(script, want) {
			t.Errorf("the script does not know %s", want)
		}
	}
}

func TestComposerOptionsKeepTheDraftWithoutStartingBuilds(t *testing.T) {
	h := newBuildHarness(t, "", "starter")
	h.start(t)
	_, list := h.get(t, "/builds")
	if !strings.Contains(list, `formaction="/builds/new"`) {
		t.Fatal("the composer has no separate action for more options")
	}
	for _, targets := range [][]string{{"windows_x64", "web"}, {}} {
		form := h.form(t, url.Values{"ref": {"release/a&b"}, "target": targets})
		resp, page := h.postFormBody(t, "/builds/new", form)
		if resp.StatusCode != http.StatusOK || pageHeading(t, page) != "New build" {
			t.Fatalf("options returned %d", resp.StatusCode)
		}
		for _, want := range []string{`value="101" data-branch="main" selected`, `name="ref" value="release/a&amp;b"`, `name="app_dir" value="."`} {
			if !strings.Contains(page, want) {
				t.Errorf("missing %s", want)
			}
		}
		for _, id := range []string{"linux_x64", "windows_x64", "web"} {
			checked := strings.Contains(page, `name="target" value="`+id+`" checked`)
			if checked != slices.Contains(targets, id) {
				t.Errorf("%s checked = %v for %v", id, checked, targets)
			}
		}
	}
	builds, err := h.store.BuildsByWorkspace(t.Context(), h.workspaceID, store.BuildFilter{Limit: 2})
	if err != nil || len(builds) != 1 {
		t.Fatalf("after opening options: %d builds, %v", len(builds), err)
	}
}

// Every form reports a refusal once, on the page that has it.
func TestRefusalsAppearOnThePageOfTheirForm(t *testing.T) {
	h := newBuildHarness(t, "", "starter")
	h.start(t) // Without a build the builds page has the first steps instead of the sentence.
	for name, tc := range map[string]struct {
		path    string
		form    url.Values
		heading string
		field   string
	}{
		"sentence, wrong ref":         {"/builds", url.Values{"form": {"composer"}, "ref": {"missing"}}, "Builds", `name="ref"`},
		"sentence, no target":         {"/builds", url.Values{"form": {"composer"}, "target": {}}, "Builds", ""},
		"sentence, field of the page": {"/builds", url.Values{"form": {"composer"}, "app_dir": {"../x"}}, "New build", `name="app_dir"`},
		"new build":                   {"/builds", url.Values{"ref": {"missing"}}, "New build", `name="ref"`},
		"trigger":                     {"/builds/triggers", url.Values{"ref_kind": {"tag"}, "pattern": {"v["}}, "Triggers", `name="pattern"`},
		"delete triggers":             {"/triggers/delete", url.Values{"id": {"999"}}, "Triggers", ""},
		"secret":                      {"/builds/secrets", url.Values{"kind": {"env"}, "name": {"PATH"}, "value": {"x"}}, "Signing", ""},
		"signing refs":                {"/builds/signing-refs", url.Values{"branches": {"a["}}, "Signing", ""},
	} {
		resp, page := h.postFormBody(t, tc.path, h.form(t, tc.form))
		if resp.StatusCode < 400 || resp.StatusCode >= 500 || pageHeading(t, page) != tc.heading || strings.Count(page, `role="alert"`) != 1 {
			t.Errorf("%s = %d on %q with %d messages", name, resp.StatusCode, pageHeading(t, page), strings.Count(page, `role="alert"`))
			continue
		}
		if tc.field == "" {
			continue
		}
		input := regexp.MustCompile(`<input[^>]*` + tc.field + `[^>]*>`).FindString(page)
		if !strings.Contains(input, `aria-invalid="true"`) || !strings.Contains(input, `aria-describedby="refused"`) || !strings.Contains(page, `id="refused"`) {
			t.Errorf("%s: the field does not point to the message: %s", name, input)
		}
	}
}

func TestReleaseStaysOnOnePageOfTheList(t *testing.T) {
	h := newBuildHarness(t, "", "starter")
	create := func(commit string, targets ...string) {
		t.Helper()
		for _, target := range targets {
			build := store.Build{WorkspaceID: h.workspaceID, UserID: 1, RepositoryGitHubID: 101, Repository: "acme/one", Ref: "v1.0", RefKind: store.RefTag, CommitSHA: commit, AppDir: ".", Target: target, HostOS: store.OSLinux, Pool: store.PoolPlatform}
			if _, err := h.store.CreateBuild(t.Context(), build, store.BuildLimits{Credits: -1, Builds: -1, MaxMinutes: 1}, h.clock, h.clock); err != nil {
				t.Fatal(err)
			}
		}
	}
	release := []string{"linux_x64", "linux_arm64", "windows_x64", "windows_arm64", "android_arm64", "web"}
	create("oldest", "web")
	create("release", release...)
	for i := range listPageSize - 3 {
		create(fmt.Sprint("commit-", i), "web")
	}
	// Three of its builds would fit, and all six are there.
	if pages := h.listed(t, "/builds"); len(pages) != 2 || len(pages[0]) != listPageSize-3+len(release) || len(pages[1]) != 1 {
		t.Fatalf("pages = %v", pages)
	}
}

func TestMoreTargetsOfACommit(t *testing.T) {
	h := newBuildHarness(t, "", "starter")
	first := h.start(t)
	h.github.head = strings.Repeat("d", 40)
	path := "/builds/new?commit_of=" + apiID(first.ID)
	if _, page := h.get(t, buildPage(first.ID)); !strings.Contains(page, `href="`+path+`"`) {
		t.Error("the page of the build does not lead to more targets")
	}
	resp, page := h.get(t, path)
	if resp.StatusCode != http.StatusOK || !strings.Contains(page, `name="commit_of" value="`+apiID(first.ID)+`"`) || !strings.Contains(page, shortCommit(first.CommitSHA)) || strings.Contains(page, `name="ref"`) {
		t.Fatalf("the form = %d, without the commit or with another choice of it", resp.StatusCode)
	}
	if strings.Contains(page, ` checked data-rate`) {
		t.Error("the form proposes a target that the commit already has")
	}
	form := h.form(t, url.Values{"commit_of": {apiID(first.ID)}, "target": {"web", "windows_x64"}, "ref": {"other"}, "repository": {"999"}})
	if resp := h.postForm(t, "/builds", form); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("start = %d", resp.StatusCode)
	}
	commit, err := h.store.CommitBuilds(t.Context(), first)
	if err != nil || len(commit) != 3 {
		t.Fatalf("the commit has %d builds, %v", len(commit), err)
	}
	for _, build := range commit {
		if build.CommitSHA != first.CommitSHA || build.Ref != first.Ref || build.RefKind != first.RefKind || build.RepositoryGitHubID != 101 {
			t.Errorf("build %d is of %s %s", build.ID, build.Ref, build.CommitSHA)
		}
	}
	// A refused form is still about the commit.
	form["app_dir"] = []string{"../x"}
	if resp, page := h.postFormBody(t, "/builds", form); resp.StatusCode != http.StatusBadRequest || !strings.Contains(page, `name="commit_of" value="`+apiID(first.ID)+`"`) || !strings.Contains(page, `value="web" checked`) {
		t.Errorf("refused = %d, without the commit", resp.StatusCode)
	}

	// The builds of others stay unknown.
	mallory := h.asUser(t, "mallory", 3)
	if resp, _ := mallory.get(t, path); resp.StatusCode != http.StatusNotFound {
		t.Errorf("another person's form = %d", resp.StatusCode)
	}
	user, err := h.store.UserByLogin(t.Context(), "mallory")
	h.must(t, err)
	own, err := h.store.PersonalWorkspace(t.Context(), user.ID)
	h.must(t, err)
	if status := mallory.send(t, "/builds", url.Values{"commit_of": {apiID(first.ID)}, "target": {"web"}, "app_dir": {"."}, "workspace": {apiID(own.ID)}}); status != http.StatusNotFound {
		t.Errorf("another person's build = %d", status)
	}
	if commit, _ := h.store.CommitBuilds(t.Context(), first); len(commit) != 3 {
		t.Errorf("the commit has %d builds now", len(commit))
	}
}

func TestReadLog(t *testing.T) {
	page := func(texts ...string) cloudapi.LogPage {
		out := cloudapi.LogPage{}
		for i, text := range texts {
			out.Lines = append(out.Lines, cloudapi.LogLine{ID: apiID(int64(100 + i)), Text: text})
		}
		out.Next = apiID(int64(100 + len(texts) - 1))
		return out
	}
	excerpt := func(from, to int64) (lines []store.BuildLogLine) {
		for id := 100 + from; id < 100+to; id++ {
			lines = append(lines, store.BuildLogLine{ID: id})
		}
		return lines
	}
	texts := []string{
		"Fetched the source in 1.8 s", "Running nsgo build -target web", "example.com/app/model", "# example.com/app/sync",
		"sync/merge.go:84:17: undefined: conflictOf", "sync/merge.go:91:9: too many return values", "	have (Entry, error)", "sync/queue.go:142:23: cannot use since", "nsgo build: exit status 1",
	}
	for name, tc := range map[string]struct {
		excerpt          []store.BuildLogLine
		earlier, first   int
		errorStarts      string
		errorHasLastLine bool
	}{
		"no failure":                          {nil, 0, 0, "", false},
		"the excerpt has all errors":          {excerpt(3, 9), 2, 5, "sync/merge.go:84:17", true},
		"the excerpt starts among the errors": {excerpt(7, 9), 2, 5, "sync/merge.go:84:17", true},
		"the excerpt names no error":          {excerpt(0, 3), 0, 0, "", false},
		"the lines of the excerpt are gone":   {excerpt(50, 52), 0, 0, "", false},
	} {
		view := readLog(page(texts...), tc.excerpt)
		if view.Count() != len(texts) || len(view.Earlier) != tc.earlier || view.Next != "108" {
			t.Errorf("%s: %d lines, %d of them earlier, then %s", name, view.Count(), len(view.Earlier), view.Next)
		}
		first := 0
		for i, line := range slices.Concat(view.Earlier, view.Lines) {
			if line.Number != i+1 || line.Text != texts[i] || line.Step != (i == 1) {
				t.Errorf("%s: line %d = %+v", name, i+1, line)
			}
			if line.First {
				if first != 0 {
					t.Errorf("%s: two lines are the first error", name)
				}
				first = line.Number
			}
		}
		if first != tc.first || !strings.HasPrefix(view.Error, tc.errorStarts) || (tc.errorStarts == "") != (view.Error == "") || strings.Contains(view.Error, "cannot use since") != tc.errorHasLastLine {
			t.Errorf("%s: the first error is line %d, and the text to copy %q", name, first, view.Error)
		}
	}
	// What a button copies has an end.
	many := slices.Repeat([]string{"a.go:1:1: undefined: b"}, 3*maxErrorText)
	if view := readLog(page(many...), excerpt(0, int64(len(many)))); strings.Count(view.Error, "\n") != maxErrorText-1 {
		t.Errorf("the text to copy has %d lines", strings.Count(view.Error, "\n")+1)
	}
	if view := readLog(cloudapi.LogPage{Next: "7"}, nil); view.Count() != 0 || view.Next != "7" {
		t.Errorf("an empty log = %+v", view)
	}
}

func TestStepsOf(t *testing.T) {
	start := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	at := func(seconds int) *time.Time { return new(start.Add(time.Duration(seconds) * time.Second)) }
	for name, tc := range map[string]struct {
		build store.Build
		want  string
	}{
		"queued":          {store.Build{Status: store.BuildQueued}, "[Queued] Machine- Building- Packages-"},
		"queued again":    {store.Build{Status: store.BuildQueued, LaunchedAt: at(2)}, "[Queued] Machine- Building- Packages-"},
		"launching":       {store.Build{Status: store.BuildLaunching, LaunchedAt: at(2)}, "Queued [Machine 2s] Building- Packages-"},
		"running":         {store.Build{Status: store.BuildRunning, LaunchedAt: at(2), ClaimedAt: at(21)}, "Queued Machine 2s [Building 19s] Packages-"},
		"succeeded":       {store.Build{Status: store.BuildSucceeded, LaunchedAt: at(2), ClaimedAt: at(21), FinishedAt: at(145)}, "Queued Machine 2s Building 19s Packages 2m 04s"},
		"failed":          {store.Build{Status: store.BuildFailed, LaunchedAt: at(2), ClaimedAt: at(21), FinishedAt: at(22)}, "Queued Machine 2s Building 19s Failed 1s"},
		"cancelled early": {store.Build{Status: store.BuildCancelled, FinishedAt: at(9)}, "Queued Machine- Building- Cancelled 9s"},
	} {
		tc.build.CreatedAt = start
		got := []string{}
		for _, step := range stepsOf(tc.build) {
			text := strings.TrimSpace(step.Name + " " + step.After)
			if step.At == nil {
				text += "-"
			}
			if step.Now {
				text = "[" + text + "]"
			}
			got = append(got, text)
		}
		if got := strings.Join(got, " "); got != tc.want {
			t.Errorf("%s = %s, want %s", name, got, tc.want)
		}
	}
}

func TestSiblingsOf(t *testing.T) {
	build := func(id int64, target, channel string) store.Build {
		return store.Build{ID: id, Target: target, Channel: channel}
	}
	// The newest come first, as the store returns them.
	commit := []store.Build{build(9, "ios", "store"), build(8, "web", ""), build(7, "linux_x64", ""), build(6, "web", ""), build(5, "ios", ""), build(4, "linux_x64", ""), build(3, "linux_x64", "")}
	ids := func(builds []store.Build) (ids []int64) {
		for _, b := range builds {
			ids = append(ids, b.ID)
		}
		return ids
	}
	siblings, newer := siblingsOf(commit[5], commit)
	if !slices.Equal(ids(siblings), []int64{4, 8, 5, 9}) || newer == nil || newer.ID != 7 {
		t.Errorf("siblings of an old build = %v, newer %v", ids(siblings), newer)
	}
	if siblings, newer = siblingsOf(commit[2], commit); !slices.Equal(ids(siblings), []int64{7, 8, 5, 9}) || newer != nil {
		t.Errorf("siblings of the newest build = %v, newer %v", ids(siblings), newer)
	}
}

func TestSortPackages(t *testing.T) {
	names := func(views []packageView) (names []string) {
		for _, v := range views {
			names = append(names, v.Name)
		}
		return names
	}
	of := func(names ...string) (all []cloudapi.Package) {
		for _, name := range names {
			all = append(all, cloudapi.Package{Name: name})
		}
		return all
	}
	packages, files := sortPackages(of("checksums.txt", "notes.DMG", "notes.dmg.sig", "notes.tar.gz"))
	if !slices.Equal(names(packages), []string{"notes.DMG", "notes.tar.gz"}) || !slices.Equal(names(files), []string{"checksums.txt", "notes.dmg.sig"}) {
		t.Errorf("packages %v, files %v", names(packages), names(files))
	}
	if packages, files = sortPackages(of("notes.bin")); len(packages) != 1 || len(files) != 0 {
		t.Errorf("an unknown name alone is no package: %v, %v", packages, files)
	}
}

// The page of a build shows the other targets of its commit, and of a good one their packages.
func TestBuildPageShowsItsRelease(t *testing.T) {
	h := newBuildHarness(t, "", "starter")
	h.app.now = func() time.Time { return h.clock }
	if resp := h.postForm(t, "/builds", h.form(t, url.Values{"target": {"linux_x64", "web"}})); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("start = %d", resp.StatusCode)
	}
	for _, launch := range h.machines.launched {
		_, err := h.store.ClaimBuild(t.Context(), hashToken(launch.LaunchToken), hashToken(launch.RunnerID), h.clock)
		h.must(t, err)
	}
	builds, err := h.store.BuildsByWorkspace(t.Context(), h.workspaceID, store.BuildFilter{Limit: 10})
	h.must(t, err)
	for _, build := range builds {
		artifact, err := h.store.ReserveBuildArtifact(t.Context(), store.BuildArtifact{BuildID: build.ID, Name: build.Target + ".zip", Size: 7, SHA256: strings.Repeat("a", 64), StorageKey: build.Target, ExpiresAt: h.clock}, store.ArtifactLimits{Bytes: 1 << 30, Files: 1})
		h.must(t, err)
		h.must(t, h.store.CommitBuildArtifact(t.Context(), artifact.ID, h.clock.AddDate(0, 0, 30)))
	}
	h.app.endBuild(t.Context(), builds[0].ID, store.BuildSucceeded, "")
	_, page := h.get(t, buildPage(builds[0].ID))
	if !strings.Contains(page, `href="`+buildPage(builds[1].ID)+`"`) || strings.Contains(page, `id="more"`) {
		t.Error("the page does not lead to the other target, or shows packages of a build that runs")
	}
	h.app.endBuild(t.Context(), builds[1].ID, store.BuildSucceeded, "")
	_, page = h.get(t, buildPage(builds[0].ID))
	if !strings.Contains(page, `id="more"`) || !strings.Contains(page, builds[1].Target+".zip") || !strings.Contains(page, buildPage(builds[1].ID)+"/packages/") {
		t.Error("the page does not have the packages of the other target")
	}
	// A failed build shows what it had sent before.
	third := h.start(t)
	h.claim(t, "session")
	artifact, err := h.store.ReserveBuildArtifact(t.Context(), store.BuildArtifact{BuildID: third.ID, Name: "early.deb", Size: 7, SHA256: strings.Repeat("b", 64), StorageKey: "early", ExpiresAt: h.clock}, store.ArtifactLimits{Bytes: 1 << 30, Files: 1})
	h.must(t, err)
	h.must(t, h.store.CommitBuildArtifact(t.Context(), artifact.ID, h.clock.AddDate(0, 0, 30)))
	h.app.endBuild(t.Context(), third.ID, store.BuildFailed, "nsgo build failed: exit status 1")
	if _, page := h.get(t, buildPage(third.ID)); !strings.Contains(page, "early.deb") || !strings.Contains(page, `class="failure"`) {
		t.Error("the page of a failed build does not have its package")
	}
}

func TestQueuePlacesAreInTheList(t *testing.T) {
	h := newBuildHarness(t, "", "starter")
	h.app.now = func() time.Time { return h.clock }
	h.platformHost(t) // It never asks for work, so Apple builds wait.
	for range 3 {
		h.startTarget(t, url.Values{"target": {"macos_arm64"}})
	}
	_, page := h.get(t, "/builds")
	waits := []string{}
	for _, match := range regexp.MustCompile(`<span class="wait">([^<]+)</span>`).FindAllStringSubmatch(page, -1) {
		waits = append(waits, match[1])
	}
	if !slices.Equal(waits, []string{"2 ahead", "1 ahead", "next"}) {
		t.Errorf("places = %q", waits)
	}
}

func TestTriggerRows(t *testing.T) {
	trigger := func(id int64, repository int64, pattern, target string) store.BuildTrigger {
		return store.BuildTrigger{ID: id, RepositoryGitHubID: repository, RefKind: store.RefTag, Pattern: pattern, AppDir: ".", Target: target, UserID: 1}
	}
	store2 := trigger(5, 101, "v*", "ios")
	store2.Channel = channelStore
	rows := triggerRows([]store.BuildTrigger{trigger(1, 101, "v*", "web"), trigger(2, 101, "w*", "web"), trigger(3, 101, "v*", "linux_x64"), trigger(4, 102, "v*", "web"), store2},
		[]store.WorkspaceRepository{{GitHubID: 101, FullName: "acme/one"}})
	got := []string{}
	for _, row := range rows {
		text := row.Repository + " " + row.Pattern + row.Channel
		for _, t := range row.Triggers {
			text += " " + t.Target
		}
		got = append(got, text)
	}
	if want := []string{"acme/one v* web linux_x64", "acme/one w* web", " v* web", "acme/one v*store ios"}; !slices.Equal(got, want) {
		t.Errorf("rows = %q", got)
	}
}

func TestDeleteTriggersOfARow(t *testing.T) {
	h := newBuildHarness(t, "", "starter")
	add := func(pattern string, targets ...string) {
		t.Helper()
		if resp := h.postForm(t, "/builds/triggers", h.form(t, url.Values{"ref_kind": {"tag"}, "pattern": {pattern}, "target": targets})); resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/triggers" {
			t.Fatalf("add = %d to %q", resp.StatusCode, resp.Header.Get("Location"))
		}
	}
	add("v*", "linux_x64", "web")
	add("w*", "web")
	triggers, err := h.store.BuildTriggers(t.Context(), h.workspaceID)
	h.must(t, err)
	ids := []string{}
	for _, trigger := range triggers {
		if trigger.Pattern == "v*" {
			ids = append(ids, apiID(trigger.ID))
		}
	}
	if _, page := h.get(t, "/triggers"); len(ids) != 2 || strings.Count(page, `action="/triggers/delete"`) != 4 || strings.Count(page, `name="id"`) != 5 {
		t.Fatalf("%d triggers of one pattern, or the rows are wrong", len(ids))
	}
	if got := h.asUser(t, "mallory", 3).send(t, "/triggers/delete", url.Values{"id": ids, "workspace": {apiID(h.workspaceID)}}); got < 400 {
		t.Errorf("another person deletes = %d", got)
	}
	if got := h.send(t, "/triggers/delete", url.Values{"id": ids}); got != http.StatusSeeOther {
		t.Fatalf("delete = %d", got)
	}
	if triggers, _ = h.store.BuildTriggers(t.Context(), h.workspaceID); len(triggers) != 1 || triggers[0].Pattern != "w*" {
		t.Errorf("triggers left = %+v", triggers)
	}
}

func TestSigningCoverageOfARepository(t *testing.T) {
	h := newBuildHarness(t, "", "starter")
	now := h.clock
	h.app.now = func() time.Time { return now }
	expired := now.AddDate(0, 0, -1)
	secrets := []store.BuildSecret{
		{Kind: signing.AndroidKeystore, Name: signing.OnlyName, Detail: "alias release", Ciphertext: []byte("secret")},
		{Kind: signing.WindowsCertificate, Name: signing.OnlyName, ExpiresAt: &expired},
		{Kind: signing.Variable, Name: "NSGO_KEY"},
	}
	rules := []store.SigningRule{{RepositoryGitHubID: 101, RefKind: store.RefBranch, Pattern: "main"}, {RepositoryGitHubID: 101, RefKind: store.RefBranch, Pattern: "release/*"}, {RepositoryGitHubID: 101, RefKind: store.RefTag, Pattern: "v*"}, {RepositoryGitHubID: 102, RefKind: store.RefTag, Pattern: "x"}}
	repo := h.app.signingOf(store.WorkspaceRepository{GitHubID: 101, FullName: "acme/one"}, secrets, rules)
	if repo.Refs(store.RefBranch) != "main release/*" || repo.Refs(store.RefTag) != "v*" {
		t.Errorf("branches %q, tags %q", repo.Refs(store.RefBranch), repo.Refs(store.RefTag))
	}
	if len(repo.Secrets) != 3 || len(repo.Values) != 1 || repo.Secrets[0].Ciphertext != nil {
		t.Errorf("%d secrets, %d values, or a secret reaches the page", len(repo.Secrets), len(repo.Values))
	}
	systems := map[string]signingSystem{}
	for _, system := range repo.Systems {
		systems[system.Name] = system
	}
	if android := systems["Android"]; !android.Ready() || len(android.Uses) != 1 || android.Uses[0].Detail != "alias release" || len(android.Needs) != 0 {
		t.Errorf("Android = %+v", android)
	}
	if windows := systems["Windows"]; windows.Ready() || len(windows.Needs) != 1 || windows.Needs[0].Kind != signing.WindowsCertificate || !windows.Needs[0].Expired {
		t.Errorf("Windows = %+v", windows)
	}
	for _, name := range []string{"macOS", "Mac App Store", "iOS", "tvOS", "watchOS"} {
		if system := systems[name]; system.Ready() || len(system.Needs) == 0 || system.Needs[0].Kind != signing.AppleCertificate || system.Needs[0].Expired {
			t.Errorf("%s = %+v", name, system)
		}
	}
}

func TestSigningPageKeepsTheRepository(t *testing.T) {
	h := newBuildHarness(t, "", "starter")
	resp := h.postForm(t, "/builds/secrets", h.form(t, url.Values{"kind": {"env"}, "name": {"NSGO_KEY"}, "value": {"typed-value"}}))
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/signing?repository=101" {
		t.Fatalf("save = %d to %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if _, page := h.get(t, "/signing?repository=101"); !strings.Contains(page, "NSGO_KEY") || !strings.Contains(page, `href="/signing?repository=101" aria-current="page"`) || strings.Contains(page, "typed-value") {
		t.Error("the page does not show what was saved for the repository")
	}
}

// A team without a plan cannot build, so its pages lead to the plan before they offer anything else.
func TestTeamWithoutAPlanIsLedToOne(t *testing.T) {
	h := newBuildHarness(t, "", "")
	ctx := t.Context()
	if got := h.send(t, "/workspaces", url.Values{"name": {"Acme"}}); got != http.StatusSeeOther {
		t.Fatalf("create = %d", got)
	}
	alice, err := h.store.UserByLogin(ctx, "alice")
	h.must(t, err)
	memberships, err := h.store.WorkspacesByUser(ctx, alice.ID)
	h.must(t, err)
	team := memberships[len(memberships)-1].ID
	h.must(t, h.store.SaveWorkspaceRepository(ctx, store.WorkspaceRepository{WorkspaceID: team, GitHubID: 101, InstallationGitHubID: 10, FullName: "acme/one", DefaultBranch: "main"}))
	bob := h.asUser(t, "bob", 2)
	user, err := h.store.UserByLogin(ctx, "bob")
	h.must(t, err)
	invitation, err := h.store.Invite(ctx, store.Invitation{WorkspaceID: team, GitHubID: 2, Login: "bob", Role: store.RoleAdmin, InvitedBy: "alice", ExpiresAt: time.Now().Add(time.Hour)})
	h.must(t, err)
	_, err = h.store.AcceptInvitation(ctx, invitation.ID, user, 25, time.Now())
	h.must(t, err)
	if got := bob.send(t, "/workspace/switch", url.Values{"workspace": {apiID(team)}}); got != http.StatusSeeOther {
		t.Fatalf("switch = %d", got)
	}

	const needed, ask = "Team workspaces need a paid plan to build.", "An owner of this workspace can choose one."
	for _, path := range []string{"/builds", "/builds/new", "/triggers"} {
		_, page := h.get(t, path)
		_, asked := bob.get(t, path)
		if strings.Count(page, needed) != 1 || strings.Contains(page, ask) || !regexp.MustCompile(`class="btn [a-z ]*primary[a-z ]*" href="/billing#plans"`).MatchString(page) {
			t.Errorf("%s does not lead the owner to the plans", path)
		}
		if strings.Count(asked, needed) != 1 || !strings.Contains(asked, ask) || strings.Contains(asked, `href="/billing#plans"`) {
			t.Errorf("%s does not tell an admin whom to ask", path)
		}
		if strings.Contains(page, `action="/builds"`) || strings.Contains(page, `class="offer"`) {
			t.Errorf("%s offers builds that the workspace cannot start", path)
		}
	}
	if _, page := h.get(t, "/builds"); !regexp.MustCompile(`<li aria-current="step">[^\n]*<h2>Choose a plan</h2>`).MatchString(page) || strings.Count(page, `aria-current="step"`) != 1 {
		t.Error("the plan is not the step to take now")
	}

	h.must(t, h.store.SetWorkspacePlan(ctx, team, "starter"))
	for _, path := range []string{"/builds", "/builds/new", "/triggers"} {
		if _, page := h.get(t, path); strings.Contains(page, needed) {
			t.Errorf("%s still asks for a plan", path)
		}
	}
}

// The switch of the workspace stays on a page that exists in the other one. What belongs to one workspace leads to the list of the other.
func TestSwitchedPage(t *testing.T) {
	roles := []store.Role{store.RoleOwner, store.RoleAdmin, store.RoleDeveloper, store.RoleViewer}
	for next, want := range map[string][]string{
		"builds":       {"/builds", "/builds", "/builds", "/builds"},
		"triggers":     {"/triggers", "/triggers", "/triggers", "/triggers"},
		"signing":      {"/signing", "/signing", "/builds", "/builds"},
		"workspace":    {"/workspace", "/workspace", "/workspace", "/workspace"},
		"repositories": {"/repositories", "/repositories", "/repositories", "/repositories"},
		"billing":      {"/billing", "/billing", "/builds", "/builds"},
		"account":      {"/builds", "/builds", "/builds", "/builds"},
		"":             {"/builds", "/builds", "/builds", "/builds"},
		"//evil.test":  {"/builds", "/builds", "/builds", "/builds"},
	} {
		for i, role := range roles {
			if got := switchedPage(next, role); got != want[i] {
				t.Errorf("%q for the role %s leads to %s, not %s", next, role, got, want[i])
			}
		}
	}
}

// Two people may delete the same trigger, and the second one has what they wanted.
func TestDeleteTriggersThatAreGone(t *testing.T) {
	h := newBuildHarness(t, "", "starter")
	if got := h.postForm(t, "/builds/triggers", h.form(t, url.Values{"ref_kind": {"tag"}, "pattern": {"v*"}, "target": {"linux_x64", "windows_x64"}})).StatusCode; got != http.StatusSeeOther {
		t.Fatalf("add = %d", got)
	}
	triggers, err := h.store.BuildTriggers(t.Context(), h.workspaceID)
	h.must(t, err)
	if len(triggers) != 2 {
		t.Fatalf("%d triggers", len(triggers))
	}
	for _, trigger := range triggers {
		if _, page := h.get(t, "/triggers"); !strings.Contains(page, `popovertarget="stop-`+apiID(trigger.ID)+`"`) {
			t.Errorf("trigger %d is deleted without a question", trigger.ID)
		}
	}
	both := h.form(t, url.Values{"id": {"999", apiID(triggers[0].ID), apiID(triggers[1].ID)}})
	if got := h.postForm(t, "/triggers/delete", both).StatusCode; got != http.StatusSeeOther {
		t.Errorf("delete with one that is gone = %d", got)
	}
	if left, _ := h.store.BuildTriggers(t.Context(), h.workspaceID); len(left) != 0 {
		t.Errorf("%d triggers are left", len(left))
	}
	if got := h.postForm(t, "/triggers/delete", both).StatusCode; got < 400 {
		t.Errorf("delete when all are gone = %d", got)
	}
}
