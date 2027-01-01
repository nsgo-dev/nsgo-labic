package server

import (
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/i18n"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

// The pages of operators are English.
var operatorTemplates = []string{"agent", "agent-new", "agents", "cloud", "dashboard", "events", "groups", "job", "jobs", "operator_parts", "queue", "runners"}

// customerTemplates are the sources of the pages with texts in every language.
func customerTemplates(t *testing.T) map[string]string {
	t.Helper()
	files, err := filepath.Glob("templates/*.html")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, file := range files {
		name := strings.TrimSuffix(filepath.Base(file), ".html")
		if slices.Contains(operatorTemplates, name) {
			continue
		}
		source, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		text := string(source)
		if name == "layout" {
			from, to := strings.Index(text, `{{define "operator-rail"}}`), strings.Index(text, `{{define "account-menu"}}`)
			text = text[:from] + text[to:]
		}
		out[name] = text
	}
	return out
}

var (
	templateAction = regexp.MustCompile(`(?s)\{\{.*?\}\}`)
	templateText   = regexp.MustCompile(`\b(?:t|rich) (?:\(or [^"]*)?("(?:[^"\\]|\\.)*")`)
	templateCount  = regexp.MustCompile(`\bcount (?:\([^)]*\)|\S+) ("[^"]*") ("[^"]*")`)
)

// templateTexts are the keys in the templates.
func templateTexts(t *testing.T) map[string]string {
	t.Helper()
	out := map[string]string{}
	for name, source := range customerTemplates(t) {
		for _, action := range templateAction.FindAllString(source, -1) {
			for _, match := range templateText.FindAllStringSubmatch(action, -1) {
				text, err := strconv.Unquote(match[1])
				if err != nil {
					t.Fatalf("%s: %s: %v", name, match[1], err)
				}
				out[text] = name + ".html"
			}
			for _, match := range templateCount.FindAllStringSubmatch(action, -1) {
				out["{n} "+strings.Trim(match[2], `"`)] = name + ".html"
			}
		}
	}
	return out
}

func TestTemplatesAreTranslated(t *testing.T) {
	keys := i18n.Japanese.Keys()
	texts := templateTexts(t)
	if len(texts) < 500 {
		t.Fatalf("found only %d texts", len(texts))
	}
	for text, file := range texts {
		if keys[text] == "" {
			t.Errorf("%s: %q has no translation", file, text)
		}
	}
	for _, text := range scriptTexts {
		if keys[text] == "" {
			t.Errorf("ui.js: %q has no translation", text)
		}
	}
}

// TestTemplatesHaveNoOtherText finds English that is not written as {{t "..."}}.
func TestTemplatesHaveNoOtherText(t *testing.T) {
	same := []string{"NSGo Cloud", "App Store", "App Store Connect", "Google Play", "Azure Artifact Signing", "GitHub", "SHA-256", "NSGo", "NSGO_EXAMPLE", "main", "UTC", "edition", "macOS", "Linux"}
	comment, script := regexp.MustCompile(`(?s)\{\{/\*.*?\*/\}\}|<!--.*?-->`), regexp.MustCompile(`(?s)<(script|style|code|pre)\b.*?</(script|style|code|pre)>`)
	attribute, tag := regexp.MustCompile(`\b(?:aria-label|title|placeholder|alt|data-label)="([^"]*)"`), regexp.MustCompile(`(?s)<[^>]*>`)
	word := regexp.MustCompile(`[A-Za-z]{2,}`)
	for name, source := range customerTemplates(t) {
		source = comment.ReplaceAllString(source, "")
		source = templateAction.ReplaceAllString(source, "\x00")
		source = script.ReplaceAllString(source, "")
		found := []string{}
		for _, match := range attribute.FindAllStringSubmatch(source, -1) {
			found = append(found, match[1])
		}
		found = append(found, strings.FieldsFunc(tag.ReplaceAllString(source, "\x00"), func(r rune) bool { return r == 0 || r == '\n' })...)
		for _, text := range found {
			text = strings.Trim(text, " \x00.,:|#()/")
			if word.MatchString(text) && !slices.Contains(same, text) {
				t.Errorf("%s.html: %q is not translated", name, text)
			}
		}
	}
}

// The functions that take a text for people, and the files whose answers only programs read.
var (
	textCalls = []string{"refuse", "refuseField", "fail", "failGitHub", "buildFailure", "invalid", "refuseOnWorkspace", "refuseOnTriggers", "refuseOnRepositories", "unconfirmed", "endBuild", "contact", "T"}
	programs  = regexp.MustCompile(`^(api|build_runner|build_uploads|cloud|agents?|jobs?|machines|runner|queue|observe|metrics|operator|logs?|group|webhook)[a-z_]*\.go$`)
	verbs     = regexp.MustCompile(`%(\[\d\])?[-+#0-9.]*[a-zA-Z]`)
)

// goText evaluates an expression with 7 for what is not constant.
func goText(e ast.Expr) (text string, ok bool) {
	switch x := e.(type) {
	case *ast.BasicLit:
		if x.Kind == token.STRING {
			text, err := strconv.Unquote(x.Value)
			return text, err == nil
		}
	case *ast.BinaryExpr:
		left, one := goText(x.X)
		right, other := goText(x.Y)
		return left + right, one || other
	case *ast.CallExpr:
		if f, isSelector := x.Fun.(*ast.SelectorExpr); isSelector && f.Sel.Name == "Sprintf" {
			format, ok := goText(x.Args[0])
			return strings.ReplaceAll(verbs.ReplaceAllString(format, "7"), "%%", "%"), ok
		}
	}
	return "7", false
}

// goTexts calls found for every text in a package, with the function that gets it.
func goTexts(t *testing.T, dir string, found func(file, call, text string)) {
	t.Helper()
	files, err := filepath.Glob(dir + "/*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		var walk func(ast.Node, string)
		walk = func(root ast.Node, call string) {
			ast.Inspect(root, func(n ast.Node) bool {
				if e, ok := n.(ast.Expr); ok {
					if text, ok := goText(e); ok {
						found(filepath.Base(path), call, text)
						return false
					}
				}
				if c, ok := n.(*ast.CallExpr); ok && n != root {
					name := ""
					switch f := c.Fun.(type) {
					case *ast.Ident:
						name = f.Name
					case *ast.SelectorExpr:
						name = f.Sel.Name
					}
					walk(c, name)
					return false
				}
				return true
			})
		}
		walk(file, "")
		// A translation can be a part of a longer text.
		ast.Inspect(file, func(n ast.Node) bool {
			if c, ok := n.(*ast.CallExpr); ok && len(c.Args) > 0 {
				if f, ok := c.Fun.(*ast.SelectorExpr); ok && (f.Sel.Name == "T" || f.Sel.Name == "Plain") {
					if text, ok := goText(c.Args[0]); ok {
						found(filepath.Base(path), "T", text)
					}
				}
			}
			return true
		})
	}
}

func TestAnswersAreTranslated(t *testing.T) {
	// The subjects of mails to the operator.
	subjects := []string{"Access to 7", "Stopped builds"}
	checked := 0
	goTexts(t, ".", func(file, call, text string) {
		if !slices.Contains(textCalls, call) || !strings.Contains(text, " ") || text == "{n} 7" || slices.Contains(subjects, text) || programs.MatchString(file) && call != "endBuild" {
			return
		}
		if file == "sign_in_operations.go" && !strings.HasPrefix(text, "This sign-in request") {
			return // Programs get the others.
		}
		checked++
		for _, lang := range i18n.All[1:] {
			if lang.T(text) == text {
				t.Errorf("%s: %q has no translation in %s", file, text, lang)
			}
		}
	})
	if checked < 200 {
		t.Fatalf("found only %d texts", checked)
	}
}

// TestNoTranslationIsLeftOver finds texts in the catalogs that nothing says any more.
func TestNoTranslationIsLeftOver(t *testing.T) {
	said := slices.Collect(maps.Keys(templateTexts(t)))
	said = append(said, scriptTexts...)
	for _, dir := range []string{".", "../store", "../plans", "../signing", "../../cmd/server"} {
		goTexts(t, dir, func(_, _, text string) {
			said = append(said, text, words(text)) // An action of the audit log is build_created in the code.
			said = append(said, strings.Split(text, "\n")...)
		})
	}
	for _, role := range []store.Role{store.RoleOwner, store.RoleAdmin, store.RoleDeveloper, store.RoleViewer} {
		said = append(said, string(role))
	}
	for _, status := range []store.BuildStatus{store.BuildAwaitingApproval, store.BuildSucceeded, store.BuildFailed, store.BuildCancelled, store.BuildError} {
		said = append(said, words("build_"+string(status)))
	}
	// Code puts these together from parts.
	said = append(said,
		"Rejected by {name}.", "Rejected by {name}: {reason}", "Cancelled by {name}.",
		"No build machines for that target are available. Apple targets have a waiting list.", "No build machines for that target are available. Apple targets have a waiting list. To join it, write to {email}.",
		"{n} min", "{n} days", "{n} credit", "{n} build", "{n} builds", "{n} ahead", "{price} a month", "a month", "universal",
		"{n} certificates", "{n} profiles", "certificate and profile", "{n} certificates and profile", "certificate and {n} profiles", "{n} certificates and {profiles} profiles",
		"Keystore expired", "Certificate expired", "Profile expired", "Key expired",
		"Apple certificate: {detail}", "Windows certificate: {detail}", "Android keystore: {detail}", "App Store Connect key: {detail}",
		"All build machines for this target are busy. This build is next.", "All build machines for this target are busy. {n} build starts before this one.", "All build machines for this target are busy. {n} builds start before this one.",
		"No build host of this workspace is free. This build is next.", "No build host of this workspace is free. {n} build starts before this one.", "No build host of this workspace is free. {n} builds start before this one.",
	)
	for _, need := range []string{"Android keystore", "Windows certificate", "Developer ID Application certificate", "Apple Distribution certificate", "Mac Installer Distribution certificate", "Provisioning profile or App Store Connect key"} {
		said = append(said, need)
	}
	placeholder := regexp.MustCompile(`\\\{[a-zA-Z]+!?\\\}`)
	for key := range i18n.Japanese.Keys() {
		if slices.Contains(said, key) {
			continue
		}
		pattern := regexp.MustCompile("^" + placeholder.ReplaceAllString(regexp.QuoteMeta(key), ".+") + "$")
		if !slices.ContainsFunc(said, pattern.MatchString) {
			t.Errorf("nothing says %q", key)
		}
	}
}

// inBrowser asks for a page with the languages of a browser.
func inBrowser(t *testing.T, client *http.Client, address, languages string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, address, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Accept-Language", languages)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, string(body)
}

func TestPublicPagesHaveAnAddressInEachLanguage(t *testing.T) {
	h := siteHarness(t, config.SitePublic)
	for _, page := range []string{"/", "/pricing", "/docs/signing"} {
		for languages, want := range map[string]string{"": "", "en-US": "", "fr": "", "ja-JP,ja;q=0.9": "/ja" + page, "zh-CN": "/zh-hans" + page} {
			resp, body := inBrowser(t, h.client, h.server.URL+page, languages)
			if got := resp.Header.Get("Location"); got != want || want == "" && resp.StatusCode != http.StatusOK {
				t.Errorf("%s in %q = %d %q, want %q", page, languages, resp.StatusCode, got, want)
			}
			if vary := resp.Header.Get("Vary"); !strings.Contains(vary, "Accept-Language") || !strings.Contains(vary, "Cookie") {
				t.Errorf("%s: Vary = %q", page, vary)
			}
			if want == "" && !strings.Contains(body, `<html lang="en">`) {
				t.Errorf("%s in %q is not English", page, languages)
			}
		}
		for _, lang := range i18n.All[1:] {
			// The address decides, not the browser.
			resp, body := inBrowser(t, h.client, h.server.URL+lang.Path()+page, "en-US")
			if resp.StatusCode != http.StatusOK || !strings.Contains(body, `<html lang="`+string(lang)+`">`) || !strings.Contains(body, lang.T("Pricing")) {
				t.Errorf("%s%s = %d in another language", lang.Path(), page, resp.StatusCode)
			}
			for _, other := range i18n.All {
				if link := fmt.Sprintf(`hreflang="%s" href="http://example.test%s%s"`, other, other.Path(), page); !strings.Contains(body, link) {
					t.Errorf("%s%s lacks %s", lang.Path(), page, link)
				}
			}
			if !strings.Contains(body, `href="`+lang.Path()+`/pricing"`) {
				t.Errorf("%s%s leads to another language", lang.Path(), page)
			}
		}
	}
}

func TestChosenLanguageIsKept(t *testing.T) {
	h := siteHarness(t, config.SitePublic)
	resp := h.postForm(t, "/language", url.Values{"lang": {"ja"}, "next": {"/login?a=b"}})
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/login?a=b" {
		t.Fatalf("answer = %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if _, body := inBrowser(t, h.client, h.server.URL+"/login", "en-US"); !strings.Contains(body, `<html lang="ja">`) {
		t.Error("the choice does not win over the browser")
	}
	if resp, _ := inBrowser(t, h.client, h.server.URL+"/pricing", "en-US"); resp.Header.Get("Location") != "/ja/pricing" {
		t.Errorf("/pricing leads to %q", resp.Header.Get("Location"))
	}
	if resp := h.postForm(t, "/language", url.Values{"lang": {"xx"}}); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("an unknown language = %d", resp.StatusCode)
	}
}

func TestLanguageMenuReturnsToThePage(t *testing.T) {
	for _, tc := range []struct{ method, address, want string }{
		{"GET", "/builds?status=failed", "/builds?status=failed"}, {"POST", "/builds", "/"}, {"GET", "/auth/callback?code=used", "/"},
	} {
		if got := pagePath(httptest.NewRequest(tc.method, tc.address, nil)); got != tc.want {
			t.Errorf("pagePath(%s %s) = %q, want %q", tc.method, tc.address, got, tc.want)
		}
	}
	for _, tc := range []struct {
		page string
		lang i18n.Lang
		want string
	}{
		{"/builds/7?x=1", i18n.Japanese, "/builds/7?x=1"},
		{"/ja/pricing", i18n.Chinese, "/zh-hans/pricing"},
		{"/ja/", i18n.English, "/"},
		{"/zh-hans/", i18n.Japanese, "/ja/"},
		{"/pricing", i18n.Japanese, "/pricing"}, // It leads on to /ja/pricing.
		{"/japan", i18n.English, "/japan"},
		{"/legal/terms?lang=en", i18n.Japanese, "/legal/terms"},
		{"", i18n.Japanese, "/ja/"},
		{"https://evil.example/", i18n.English, "/"},
		{"//evil.example/", i18n.English, "/"},
		{"/ja//evil.example/", i18n.English, "/"},
		{`/\evil.example/`, i18n.English, "/"},
		{"/%5cevil.example/", i18n.English, "/"},
		{"javascript:alert(1)", i18n.English, "/"},
	} {
		if got := inOtherLanguage(tc.page, tc.lang); got != tc.want {
			t.Errorf("inOtherLanguage(%q, %s) = %q, want %q", tc.page, tc.lang, got, tc.want)
		}
	}
}

func TestScriptsGetTheirWords(t *testing.T) {
	source, err := os.ReadFile("static/ui.js")
	if err != nil {
		t.Fatal(err)
	}
	said := []string{}
	for _, match := range regexp.MustCompile(`say\((?:own \? )?("[^"]*")(?: : ("[^"]*"))?`).FindAllStringSubmatch(string(source), -1) {
		for _, text := range match[1:] {
			if text != "" {
				said = append(said, strings.Trim(text, `"`))
			}
		}
	}
	slices.Sort(said)
	want := slices.Sorted(slices.Values(scriptTexts))
	if said = slices.Compact(said); !slices.Equal(said, want) {
		t.Errorf("ui.js says %q, and the page brings %q", said, want)
	}
	words := map[string]string{}
	if out, err := scriptWords(i18n.Japanese); err != nil || json.Unmarshal([]byte(out), &words) != nil || words["Copied"] != "コピーしました" {
		t.Errorf("words = %s, %v", out, err)
	}
}

func TestMailIsInTheLanguageOfThePerson(t *testing.T) {
	h, ctx := newBuildHarness(t, "", "starter"), context.Background()
	mailer := mailHarness(t, h)
	send := func() (subject, body string) {
		t.Helper()
		h.app.endBuild(ctx, h.start(t).ID, store.BuildFailed, "")
		h.app.workOutbox(ctx)
		if len(mailer.sent) != 1 {
			t.Fatalf("sent = %q", mailer.take())
		}
		message := mailer.sent[0]
		mailer.take()
		return message.Subject, message.Body
	}
	if subject, _ := send(); !strings.Contains(subject, " failed: acme/one") {
		t.Errorf("without a choice: %q", subject)
	}
	h.postForm(t, "/language", url.Values{"lang": {"ja"}, "next": {"/builds"}})
	subject, body := send()
	if !strings.HasSuffix(subject, " が失敗しました：acme/one") {
		t.Errorf("subject = %q", subject)
	}
	if !strings.Contains(body, "向けビルドが失敗しました。\n\nhttp://example.test/builds/") || !strings.Contains(body, "で停止できます：http://example.test/account#email\n") {
		t.Errorf("body = %s", body)
	}
}

func TestMessagesAreTranslated(t *testing.T) {
	checked := 0
	goTexts(t, ".", func(file, call, text string) {
		if call != "message" || !strings.Contains(text, " ") {
			return
		}
		checked++
		subject, body := translateMessage(store.Notification{Subject: text, Body: text, Language: "ja"})
		lines := strings.Split(body, "\n")
		if len(lines) == 1 {
			lines = append(lines, subject)
		}
		for _, line := range lines {
			if !regexp.MustCompile(`[ぁ-んァ-ヶ一-龠]`).MatchString(line) && line != "7" {
				t.Errorf("%s: %q stays English", file, line)
			}
		}
	})
	if checked < 9 {
		t.Fatalf("found only %d texts", checked)
	}
}
