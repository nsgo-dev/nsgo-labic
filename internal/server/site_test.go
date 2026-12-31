package server

import (
	"io/fs"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/nsgo-dev/nsgo-labic/docs/cloud"
	"github.com/nsgo-dev/nsgo-labic/internal/config"
)

func siteHarness(t *testing.T, mode string) *harness {
	t.Helper()
	return newHarness(t, func(cfg *config.Config, gh *fakeGitHub) {
		singleUser(t, gh)
		cfg.Builds = config.Builds{Enabled: true, ArtifactDir: t.TempDir(), MaxRunners: 10, RunnerURL: "http://runner.test", Site: mode, Apple: config.AppleOn}
	})
}

func TestSiteIsOffByDefault(t *testing.T) {
	h := siteHarness(t, "")
	if resp, _ := h.get(t, "/"); resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/login" {
		t.Fatalf("/ = %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	for _, path := range []string{"/pricing", "/docs"} {
		if resp, _ := h.get(t, path); resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s = %d", path, resp.StatusCode)
		}
	}
}

// Before launch, no page may look like an offer.
func TestSitePreviewSellsNothing(t *testing.T) {
	for mode, preview := range map[string]bool{config.SitePreview: true, config.SitePublic: false} {
		h := siteHarness(t, mode)
		for _, path := range []string{"/", "/pricing", "/docs"} {
			resp, body := h.get(t, path)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("%s %s = %d", mode, path, resp.StatusCode)
			}
			if strings.Contains(body, "Nothing is on sale yet") != preview || strings.Contains(body, `content="noindex"`) != preview {
				t.Errorf("%s %s has the wrong notice", mode, path)
			}
			if preview && strings.Contains(body, "Start for free") {
				t.Errorf("%s invites people to sign up", path)
			}
			// The security policy blocks inline styles and scripts.
			if strings.Contains(body, "style=") || strings.Contains(body, "<script>") {
				t.Errorf("%s has inline styles or scripts", path)
			}
		}
	}
}

func TestPricingShowsThePlans(t *testing.T) {
	h := siteHarness(t, config.SitePreview)
	_, body := h.get(t, "/pricing")
	for _, want := range []string{"<b>$19</b><span>a month", "<b>$149</b><span>a month", "<dd>4,000</dd>", "<dd>666 min</dd>", `<dd class="no">Not included</dd>`, "uses 6 credits", "1000 prepaid credits for $15", "<dd>25 GiB</dd>", "<dd>400 GiB</dd>"} {
		if !strings.Contains(body, want) {
			t.Errorf("the pricing page lacks %q", want)
		}
	}
}

func TestSiteStatesWhatTheAppMayDo(t *testing.T) {
	for writes, want := range map[bool]string{false: "It reads your code and writes nothing.", true: "It reads your code, and writes nothing but the result of a build on a commit."} {
		h := closedHarness(t, func(cfg *config.Config) { cfg.Builds.CommitStatus = writes })
		if _, body := h.get(t, "/"); !strings.Contains(body, want) {
			t.Errorf("the site does not say %q", want)
		}
	}
}

func TestSiteLinksToTheOperator(t *testing.T) {
	h := closedHarness(t, nil)
	for _, path := range []string{"/", "/pricing", "/docs", "/login"} {
		_, body := h.get(t, path)
		for _, want := range []string{`href="mailto:support@example.com"`, `href="https://example.com/terms"`, `href="https://example.com/privacy"`} {
			if !strings.Contains(body, want) {
				t.Errorf("%s lacks %s", path, want)
			}
		}
	}
	if _, body := h.get(t, "/pricing"); !strings.Contains(body, "Contact us about Enterprise") {
		t.Error("the pricing page does not say how to get the Enterprise plan")
	}
}

func TestDocsPagesAndLinks(t *testing.T) {
	h := siteHarness(t, config.SitePreview)
	files, err := fs.Glob(cloud.Files, "*.md")
	if err != nil || len(files) != len(siteDocs) {
		t.Fatalf("%d files, %d pages in the navigation: %v", len(files), len(siteDocs), err)
	}
	link := regexp.MustCompile(`href="([^"]+)"`)
	for _, id := range siteDocs {
		resp, body := h.get(t, "/docs/"+id)
		if resp.StatusCode != http.StatusOK || strings.Count(body, "<h1") != 1 {
			t.Fatalf("%s = %d", id, resp.StatusCode)
		}
		for _, match := range link.FindAllStringSubmatch(body, -1) {
			path, anchor, _ := strings.Cut(match[1], "#")
			if strings.Contains(path, ".md") && !strings.HasPrefix(path, "https://") {
				t.Errorf("%s links to the file %s", id, path)
			}
			page, isDoc := strings.CutPrefix(path, "/docs/")
			if !isDoc {
				continue
			}
			if !slices.Contains(siteDocs, page) {
				t.Errorf("%s links to %s", id, path)
			}
			if _, target := h.get(t, path); anchor != "" && !strings.Contains(target, `id="`+anchor+`"`) {
				t.Errorf("%s links to %s#%s", id, path, anchor)
			}
		}
	}
	if resp, _ := h.get(t, "/docs/missing"); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("missing page = %d", resp.StatusCode)
	}
}

func TestSignedInPeopleCanReadTheSite(t *testing.T) {
	h := siteHarness(t, config.SitePublic)
	h.login(t, "alice-code")
	if resp, _ := h.get(t, "/"); resp.StatusCode != http.StatusFound {
		t.Fatalf("/ = %d", resp.StatusCode)
	}
	if _, body := h.get(t, "/pricing"); !strings.Contains(body, "Open builds") || !strings.Contains(body, `href="/billing"`) {
		t.Fatal("the pricing page does not know the user")
	}
}
