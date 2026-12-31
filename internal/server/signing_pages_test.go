package server

import (
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/githubclient"
	"github.com/nsgo-dev/nsgo-labic/internal/signing"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

// saveSecrets stores descriptions of credentials for the first repository.
func (b *buildHarness) saveSecrets(t *testing.T, secrets ...store.BuildSecret) {
	t.Helper()
	for _, secret := range secrets {
		secret.WorkspaceID, secret.RepositoryGitHubID, secret.Ciphertext, secret.UpdatedAt = b.workspaceID, 101, []byte("x"), time.Now()
		b.must(t, b.store.SetBuildSecret(t.Context(), secret))
	}
}

func TestSigningGroupsSayWhatIsMissing(t *testing.T) {
	h := newBuildHarness(t, "", "starter")
	now := h.clock
	h.app.now = func() time.Time { return now }
	expired := now.AddDate(0, 0, -1)
	repo := h.app.signingOf(store.WorkspaceRepository{GitHubID: 101}, []store.BuildSecret{
		{ID: 1, Kind: signing.AppleCertificate, Name: signing.Distribution, Detail: "Distribution", ExpiresAt: &expired},
		{ID: 2, Kind: signing.AppleCertificate, Name: signing.DeveloperID, Detail: "Developer ID"},
		{ID: 3, Kind: signing.AppleAPIKey, Name: signing.OnlyName, Detail: "Key"},
		{ID: 4, Kind: signing.AndroidKeystore, Name: signing.OnlyName, Detail: "Keystore", ExpiresAt: &expired},
	}, nil)
	groups := map[string]signingGroup{}
	for _, group := range repo.Groups {
		groups[group.ID] = group
	}
	if windows := groups["windows"]; len(windows.Stored) != 0 || len(windows.Missing) != 1 || windows.Missing[0].Name != "Windows certificate" || !windows.Forms[0].Offered {
		t.Errorf("Windows = %+v", windows)
	}
	// Android keeps accepting a keystore whose certificate has expired, so the page must not ask for another.
	if android := groups["android"]; len(android.Missing) != 0 || len(android.Stored) != 1 || android.Stored[0].Ends != "" || android.Forms[0].Offered || android.Forms[0].Label != "Replace the Android keystore" {
		t.Errorf("Android = %+v", android)
	}
	apple := groups["apple"]
	stored := []string{}
	for _, credential := range apple.Stored {
		stored = append(stored, credential.Detail+"|"+credential.For+"|"+credential.Ends)
	}
	if want := []string{"Distribution|Mac App Store, iOS, tvOS, watchOS|over", "Developer ID|macOS|", "Key|macOS|"}; !slices.Equal(stored, want) {
		t.Errorf("stored for Apple = %q, want %q", stored, want)
	}
	// What has expired is replaced in its own row, so only the installer certificate is missing.
	if len(apple.Missing) != 1 || apple.Missing[0].Name != "Mac Installer Distribution certificate" || apple.Missing[0].For != "Mac App Store" {
		t.Errorf("missing for Apple = %+v", apple.Missing)
	}
	texts := []string{}
	for _, system := range repo.Systems {
		texts = append(texts, system.Text())
	}
	if want := []string{"Needs certificate", "Ready", "Ready", "Certificate expired", "Certificate expired", "Certificate expired", "Certificate expired"}; !slices.Equal(texts, want) {
		t.Errorf("texts = %q", texts)
	}
	empty := h.app.signingOf(store.WorkspaceRepository{GitHubID: 101}, nil, nil)
	if got := empty.Systems[3].Text(); got != "Needs 2 certificates and profile" {
		t.Errorf("Mac App Store = %q", got)
	}
	if missing := empty.Groups[2].Missing; len(missing) != 4 || missing[3].Name != "Provisioning profile or App Store Connect key" || !missing[3].OrKey || missing[3].For != "Mac App Store, iOS, tvOS, watchOS" {
		t.Errorf("missing without any credential = %+v", missing)
	}
}

// Every link that adds something has to lead to a form of the page.
func TestSigningLinksLeadToForms(t *testing.T) {
	h := newBuildHarness(t, "", "starter")
	soon := time.Now().AddDate(0, 0, 9)
	h.saveSecrets(t, store.BuildSecret{Kind: signing.WindowsCertificate, Name: signing.OnlyName, Detail: "Acme", ExpiresAt: &soon})
	_, page := h.get(t, "/signing")
	links := regexp.MustCompile(`href="#(add-[a-z_]+)"`).FindAllStringSubmatch(page, -1)
	if len(links) < 8 {
		t.Errorf("%d links to forms", len(links))
	}
	for _, link := range links {
		if strings.Count(page, `<form class="form" id="`+link[1]+`"`) != 1 {
			t.Errorf("the page has no single form %s", link[1])
		}
	}
	if !strings.Contains(page, `aria-label="Replace Windows certificate Acme"`) || !strings.Contains(page, "expires <time") {
		t.Error("the page does not offer to replace what expires soon")
	}
}

func TestRefusalOfSigningStandsAtItsForm(t *testing.T) {
	h := newBuildHarness(t, "", "starter")
	h.saveSecrets(t, store.BuildSecret{Kind: signing.Variable, Name: "NSGO_A"}, store.BuildSecret{Kind: signing.Variable, Name: "NSGO_B"})
	secrets, err := h.store.BuildSecrets(t.Context(), h.workspaceID, 101)
	h.must(t, err)
	for _, tc := range []struct {
		name, path string
		form       url.Values
		before     string // The last thing before the message that tells the forms apart.
	}{
		{"scope", "/builds/secrets/" + apiID(secrets[0].ID) + "/targets", url.Values{"systems": nil}, `<b class="mono">` + secrets[0].Name + `</b>`},
		{"unknown value", "/builds/secrets/999/targets", url.Values{"systems": {"web"}}, `<h1>Signing</h1>`},
		{"delete", "/builds/secrets/999/delete", nil, `<h1>Signing</h1>`},
		{"variable", "/builds/secrets", url.Values{"kind": {"env"}, "name": {"PATH"}, "value": {"x"}}, `name="name" value="PATH"`},
		{"tags", "/builds/signing-refs", url.Values{"tags": {"a["}}, `name="tags" value="a["`},
		{"unknown kind", "/builds/credentials", url.Values{"kind": {"other"}}, `<h1>Signing</h1>`},
	} {
		resp, page := h.postFormBody(t, tc.path, h.form(t, tc.form))
		at := strings.Index(page, `role="alert"`)
		if resp.StatusCode < 400 || resp.StatusCode >= 500 || strings.Count(page, `role="alert"`) != 1 {
			t.Errorf("%s = %d with %d messages", tc.name, resp.StatusCode, strings.Count(page, `role="alert"`))
			continue
		}
		before := page[:at]
		if !strings.Contains(before, tc.before) {
			t.Errorf("%s: the message is not at its form", tc.name)
		}
		if tc.before == `<h1>Signing</h1>` && strings.Contains(before, `id="signing"`) {
			t.Errorf("%s: the message is not above the page", tc.name)
		}
	}
}

func TestSigningPageWithoutAPaidPlan(t *testing.T) {
	h := newBuildHarness(t, "", "free")
	h.saveSecrets(t, store.BuildSecret{Kind: signing.AndroidKeystore, Name: signing.OnlyName, Detail: "alias release"})
	_, page := h.get(t, "/signing")
	for _, want := range []string{"Signing needs a paid plan.", `href="/billing"`, "alias release", "/delete"} {
		if !strings.Contains(page, want) {
			t.Errorf("the page has no %s", want)
		}
	}
	for _, unwanted := range []string{"/builds/credentials", "/builds/signing-refs", "/builds/signing-pause", `href="#add-`} {
		if strings.Contains(page, unwanted) {
			t.Errorf("the page offers %s", unwanted)
		}
	}
}

func TestManyRepositoriesAreInAMenu(t *testing.T) {
	h := newBuildHarness(t, "", "starter")
	if _, page := h.get(t, "/signing"); !strings.Contains(page, `class="tabs"`) || strings.Contains(page, "repo-menu") {
		t.Error("a few repositories are not in tabs")
	}
	repos := []githubclient.Repo{}
	for i := range 7 {
		repos = append(repos, githubclient.Repo{ID: int64(101 + i), FullName: "acme/app-" + string(rune('a'+i)), Private: true})
	}
	h.github.repos["alice-token"][10] = repos
	if got := h.send(t, "/repositories/refresh", nil); got != http.StatusSeeOther {
		t.Fatalf("refresh = %d", got)
	}
	if _, page := h.get(t, "/signing?repository=104"); !strings.Contains(page, "repo-menu") || strings.Contains(page, `class="tabs"`) || !strings.Contains(page, `href="/signing?repository=104" aria-current="page"`) {
		t.Error("many repositories are not in a menu")
	}
}

func TestRefusedPushesOfACommitAreOneRow(t *testing.T) {
	h := newBuildHarness(t, "", "starter")
	push := func(ref, target string, code cloudapi.Code) store.RefusedPush {
		return store.RefusedPush{Repository: "acme/one", RefKind: store.RefTag, Ref: ref, CommitSHA: "c", AppDir: ".", Target: target, Code: code, Reason: string(code)}
	}
	pushes := []store.RefusedPush{
		push("v2", "ios", cloudapi.CodeSigningRequired), push("v2", "tvos", cloudapi.CodeSigningRequired), push("v2", "web", cloudapi.CodeCreditsExhausted), push("v1", "web", cloudapi.CodeCreditsExhausted),
	}
	got := []string{}
	for _, row := range h.app.refusedPushes(pushes, store.RoleOwner) {
		text := row.Ref + " " + row.Fix.URL
		for _, target := range row.Targets {
			text += " " + target.Target
		}
		got = append(got, text)
	}
	if want := []string{"v2 /signing ios tvos", "v2 /billing web", "v1 /billing web"}; !slices.Equal(got, want) {
		t.Errorf("rows = %q, want %q", got, want)
	}
}

func TestTriggerFormIsOpenWhenItIsNeeded(t *testing.T) {
	h := newBuildHarness(t, "", "starter")
	opened := `id="new-trigger" open>`
	if _, page := h.get(t, "/triggers"); !strings.Contains(page, opened) {
		t.Error("the form is closed although there is no trigger")
	}
	form := url.Values{"ref_kind": {"tag"}, "pattern": {"v*"}, "target": {"web"}}
	if resp := h.postForm(t, "/builds/triggers", h.form(t, form)); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("add = %d", resp.StatusCode)
	}
	if _, page := h.get(t, "/triggers"); strings.Contains(page, opened) || !strings.Contains(page, `id="new-trigger">`) {
		t.Error("the form is open although there is a trigger")
	}
	if _, page := h.postFormBody(t, "/builds/triggers", h.form(t, form)); !strings.Contains(page, opened) || !strings.Contains(page, "That trigger exists already.") {
		t.Error("the refused form is closed")
	}
}

// Credentials alone sign nothing. The strip must not say Ready while no branch or tag may use them.
func TestCredentialsWithoutABranchAreNotReady(t *testing.T) {
	h := newBuildHarness(t, "", "starter")
	h.saveSecrets(t, store.BuildSecret{Kind: signing.WindowsCertificate, Name: signing.OnlyName, Detail: "Acme"})
	const ready, warning = `<span class="ready">`, `<a class="lacks warn" href="#signing-refs">No branch may sign</a>`
	if _, page := h.get(t, "/signing"); strings.Contains(page, ready) || strings.Count(page, warning) != 1 || !strings.Contains(page, `id="signing-refs"`) {
		t.Error("the page says that Windows is ready although no branch may sign")
	}
	h.must(t, h.store.SaveWorkspaceRepository(t.Context(), store.WorkspaceRepository{WorkspaceID: h.workspaceID, GitHubID: 101, InstallationGitHubID: 10, FullName: "acme/one", Private: true, DefaultBranch: "main"}))
	h.must(t, h.store.SetSigningRules(t.Context(), h.workspaceID, 101, []store.SigningRule{{RefKind: store.RefBranch, Pattern: "main"}}))
	if _, page := h.get(t, "/signing"); strings.Count(page, ready) != 1 || strings.Contains(page, warning) {
		t.Error("the page does not say that Windows is ready")
	}
}
