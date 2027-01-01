package server

import (
	"net/http"
	"regexp"
	"strings"
	"testing"
)

// Browsers and the proxy in front of the service keep files for hours. A page must never get a script from before the last upgrade.
func TestPagesAskForFilesByTheirContent(t *testing.T) {
	h := newHarness(t, nil)
	_, page := h.get(t, "/login")
	links := regexp.MustCompile(`"(/static/[^"#]+\.(?:js|css|svg)[^"#]*)[#"]`).FindAllStringSubmatch(page, -1)
	if len(links) < 4 {
		t.Fatalf("the page links %q", links)
	}
	for _, link := range links {
		if resp, _ := h.get(t, link[1]); resp.StatusCode != http.StatusOK || resp.Header.Get("Cache-Control") != "public, max-age=31536000, immutable" {
			t.Errorf("%s = %d, kept with %q", link[1], resp.StatusCode, resp.Header.Get("Cache-Control"))
		}
	}
	// A page from before an upgrade asks for a version that is gone.
	if resp, script := h.get(t, "/static/ui.js?v=000000000000"); resp.StatusCode != http.StatusOK || script == "" || resp.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("an old version = %d, kept with %q", resp.StatusCode, resp.Header.Get("Cache-Control"))
	}
}

func TestTemplatesLinkFilesWithTheirVersion(t *testing.T) {
	files, err := assets.ReadDir("templates")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		source, err := assets.ReadFile("templates/" + file.Name())
		if err != nil {
			t.Fatal(err)
		}
		// The style sheet asks for the font by its plain name, and the preload has to match that.
		if text := strings.ReplaceAll(string(source), `"/static/geist.woff2"`, ""); strings.Contains(text, "/static/") {
			t.Errorf(`%s links a file without {{static "..."}}`, file.Name())
		}
	}
}
