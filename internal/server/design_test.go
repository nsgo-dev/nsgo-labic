package server

import (
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/nsgo-dev/nsgo-labic/internal/config"
)

func TestDesignTokensAndNoRawColoursInComponents(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	resp, css := h.get(t, "/static/app.css")
	if resp.StatusCode != 200 {
		t.Fatalf("stylesheet = %d", resp.StatusCode)
	}
	for _, token := range []string{
		"--aui-font:", "--aui-ink:", "--aui-muted:", "--aui-surface:", "--aui-subtle:",
		"--aui-border:", "--aui-border-strong:", "--aui-radius:", "--aui-radius-lg:",
		"--aui-focus:", "--aui-shadow-card:",
		"--aui-info:", "--aui-info-soft:", "--aui-success:", "--aui-success-soft:",
		"--aui-warning:", "--aui-warning-soft:", "--aui-danger:", "--aui-danger-soft:",
		"--aui-blue:", "--aui-green:", "--aui-amber:", "--aui-orange:", "--aui-red:",
		"--aui-pink:", "--aui-purple:", "--aui-teal:", "--aui-cyan:",
	} {
		if !strings.Contains(css, token) {
			t.Fatalf("stylesheet is missing token %s", token)
		}
	}
	if !strings.Contains(css, `:root[data-theme="dark"]`) {
		t.Fatal("stylesheet has no dark theme block")
	}
	if !strings.Contains(css, "prefers-reduced-motion") {
		t.Fatal("stylesheet does not honour reduced motion")
	}
	if !strings.Contains(css, "font-variant-numeric: tabular-nums") {
		t.Fatal("stylesheet does not set tabular numbers")
	}
	marker := "/* Components */"
	idx := strings.Index(css, marker)
	if idx < 0 {
		t.Fatal("stylesheet has no component section marker")
	}
	components := css[idx:]
	hexColour := regexp.MustCompile(`#[0-9a-fA-F]{3,8}`)
	if match := hexColour.FindString(components); match != "" {
		t.Fatalf("component styles contain a raw colour %q", match)
	}
	for _, banned := range []string{"rgb(", "rgba(", "gradient"} {
		if strings.Contains(components, banned) {
			t.Fatalf("component styles contain raw value %q", banned)
		}
	}
}

func TestThemeToggleAndScript(t *testing.T) {
	h, _, _ := machineHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	_, dashboard := h.get(t, "/dashboard")
	for _, want := range []string{`data-theme-toggle`, `aria-pressed="false"`, `/static/theme.js`} {
		if !strings.Contains(dashboard, want) {
			t.Fatalf("dashboard is missing %s", want)
		}
	}
	signedOut := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	_, login := signedOut.get(t, "/login")
	if !strings.Contains(login, `data-theme-toggle`) {
		t.Fatal("the sign-in page has no theme toggle")
	}
	resp, script := h.get(t, "/static/theme.js")
	if resp.StatusCode != 200 {
		t.Fatalf("theme script = %d", resp.StatusCode)
	}
	for _, want := range []string{`dataset.theme`, `localStorage`, `prefers-color-scheme`, `[data-theme-toggle]`} {
		if !strings.Contains(script, want) {
			t.Fatalf("theme script is missing %s", want)
		}
	}
}

func TestCardsSitOnTrays(t *testing.T) {
	h, _, _ := machineHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	enrollTestAgent(t, h)
	_, dashboard := h.get(t, "/dashboard")
	for _, want := range []string{
		`class="tray"`, `class="card"`, `class="card-head"`, `class="card-foot"`,
		`class="entity-dot"`, `class="card-desc"`,
	} {
		if !strings.Contains(dashboard, want) {
			t.Fatalf("dashboard is missing %s", want)
		}
	}
	resp, body := h.postFormBody(t, "/agent-tokens", url.Values{"csrf": {h.cookie(t, csrfCookie)}})
	if resp.StatusCode != 200 || !strings.Contains(body, `class="tray"`) || !strings.Contains(body, `class="card"`) {
		t.Fatalf("agent page is not on a tray-card layout: %d", resp.StatusCode)
	}
}

func TestAgentScriptAnimatesChangedValues(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	resp, script := h.get(t, "/static/agents.js")
	if resp.StatusCode != 200 {
		t.Fatalf("agents script = %d", resp.StatusCode)
	}
	for _, want := range []string{"prefers-reduced-motion", `classList.add("tick")`, `data-field`} {
		if !strings.Contains(script, want) {
			t.Fatalf("agents script is missing %s", want)
		}
	}
}
