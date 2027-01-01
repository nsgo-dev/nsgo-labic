package server

import (
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/nsgo-dev/nsgo-labic/docs/cloud"
	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/i18n"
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
	for _, page := range docPages() {
		id, base := page.id, page.lang.Path()+"/docs/"
		resp, body := h.get(t, base+id)
		if resp.StatusCode != http.StatusOK || strings.Count(body, "<h1") != 1 {
			t.Fatalf("%s%s = %d", base, id, resp.StatusCode)
		}
		if text := regexp.MustCompile(`<(code|pre)[^>]*>[^<]*</`).ReplaceAllString(body, ""); strings.Contains(text, "**") {
			t.Errorf("%s%s has bold text that Markdown does not understand", base, id)
		}
		for _, match := range link.FindAllStringSubmatch(body, -1) {
			path, anchor, _ := strings.Cut(match[1], "#")
			if strings.Contains(path, ".md") && !strings.HasPrefix(path, "https://") {
				t.Errorf("%s links to the file %s", id, path)
			}
			page, isDoc := strings.CutPrefix(path, base)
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

type docPage struct {
	lang i18n.Lang
	id   string
}

// docPages lists the page of every document in every language.
func docPages() []docPage {
	var pages []docPage
	for _, lang := range i18n.All {
		for _, id := range siteDocs {
			pages = append(pages, docPage{lang, id})
		}
	}
	return pages
}

// A translation has the links, the code and the tables of the English page, and calls the parts of the console what they are called there.
func TestTranslatedDocsFollowTheEnglishOnes(t *testing.T) {
	parts := map[string]*regexp.Regexp{"link": regexp.MustCompile(`\]\([^)]*\)`), "code": regexp.MustCompile("`[^`\n]+`"), "row": regexp.MustCompile(`(?m)^ *\|`), "item": regexp.MustCompile(`(?m)^(-|\d\.) `)}
	bold := regexp.MustCompile(`\*\*([^*]+)\*\*`)
	for _, page := range docPages() {
		if page.lang == i18n.English {
			continue
		}
		english, err := fs.ReadFile(cloud.Files, page.id+".md")
		if err != nil {
			t.Fatal(err)
		}
		translation, err := fs.ReadFile(cloud.Files, string(page.lang)+"/"+page.id+".md")
		if err != nil {
			t.Fatal(err)
		}
		for name, part := range parts {
			want, got := part.FindAllString(string(english), -1), part.FindAllString(string(translation), -1)
			slices.Sort(want)
			slices.Sort(got)
			if !slices.Equal(got, want) {
				t.Errorf("%s/%s.md: each %s is %q, want %q", page.lang, page.id, name, got, want)
			}
		}
		for _, match := range bold.FindAllStringSubmatch(string(english), -1) {
			for name := range strings.SplitSeq(match[1], " → ") {
				if called, ok := page.lang.Keys()[name]; ok && !strings.Contains(string(translation), called) {
					t.Errorf("%s/%s.md does not name %q as the console does: %q", page.lang, page.id, name, called)
				}
			}
		}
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

func TestLegalPages(t *testing.T) {
	for _, mode := range []string{"", config.SitePublic} {
		dir := t.TempDir()
		for name, text := range map[string]string{
			"terms":    "# Terms of Service\n\n## Payments\n\nSee the [privacy policy](privacy.md#data).\n\n<script>alert(1)</script>\n",
			"privacy":  "# Privacy Policy\n\n## Data\n\nText\n",
			"terms.ja": "# 利用規約\n\n## お支払い\n\n[プライバシーポリシー](privacy.md#data)\n",
			"seller":   "# 特定商取引法に基づく表記\n\n| 販売業者 | Example |\n| --- | --- |\n| 電話 | 03 |\n",
		} {
			if err := os.WriteFile(filepath.Join(dir, name+".md"), []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) {
			singleUser(t, gh)
			cfg.Builds = config.Builds{Enabled: true, ArtifactDir: t.TempDir(), MaxRunners: 10, RunnerURL: "http://runner.test", Site: mode}
			cfg.Support = config.Support{Dir: dir, Pages: []string{"terms", "privacy", "seller"}, TermsURL: "https://cloud.test/legal/terms"}
		})
		resp, body := h.get(t, "/legal/terms")
		if resp.StatusCode != http.StatusOK || strings.Contains(body, "alert(1)") {
			t.Fatalf("site %q: terms = %d", mode, resp.StatusCode)
		}
		for _, want := range []string{"Terms of Service | NSGo Cloud", `href="/legal/privacy#data"`, `href="/legal/seller"`, "特定商取引法に基づく表記", `href="#payments"`} {
			if !strings.Contains(body, want) {
				t.Errorf("site %q: the terms have no %s", mode, want)
			}
		}
		_, body = h.get(t, "/ja/legal/terms")
		for _, want := range []string{"利用規約 | NSGo Cloud", `<h2 id="payments">お支払い</h2>`, `href="/ja/legal/privacy#data"`, `href="#payments"`, `hreflang="ja" href="http://example.test/ja/legal/terms"`} {
			if !strings.Contains(body, want) {
				t.Errorf("site %q: the Japanese terms have no %s", mode, want)
			}
		}
		if resp, _ := inBrowser(t, h.client, h.server.URL+"/legal/terms", "ja"); resp.Header.Get("Location") != "/ja/legal/terms" {
			t.Errorf("site %q: a Japanese browser is led to %q", mode, resp.Header.Get("Location"))
		}
		if _, body := inBrowser(t, h.client, h.server.URL+"/legal/terms?lang=en", "ja"); !strings.Contains(body, "Terms of Service | NSGo Cloud") || !strings.Contains(body, `<html lang="en">`) {
			t.Errorf("site %q: a Japanese browser does not get the English terms", mode)
		}
		// A page without a translation stays English, and says so to screen readers.
		if _, body := h.get(t, "/ja/legal/privacy"); !strings.Contains(body, `<article class="prose" lang="en"><h1`) || !strings.Contains(body, `<html lang="ja">`) {
			t.Errorf("site %q: the page without a translation is %s", mode, body)
		}
		_, body = h.get(t, "/legal/terms")
		// Without the product site, its pages do not exist.
		if linked := strings.Contains(body, `href="/pricing"`); linked != (mode != "") {
			t.Errorf("site %q: links to the prices: %t", mode, linked)
		}
		if resp, _ := h.get(t, "/legal/missing"); resp.StatusCode != http.StatusNotFound {
			t.Errorf("site %q: missing page = %d", mode, resp.StatusCode)
		}
	}
}
