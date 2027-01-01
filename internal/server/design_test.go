package server

import (
	"math"
	"regexp"
	"strconv"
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
		"--canvas:", "--rail:", "--sunken:", "--raised:", "--line:", "--line-strong:", "--control:",
		"--ink:", "--ink-2:", "--ink-3:", "--accent:", "--on-accent:", "--accent-ink:", "--accent-soft:", "--accent-line:",
		"--good:", "--bad:", "--bad-soft:", "--bad-line:", "--warn:", "--warn-soft:", "--warn-line:",
		"--tile-android:", "--tile-windows:", "--tile-linux:", "--tile-web:", "--tile-apple:",
		"--font:", "--mono:", "--r-1:", "--r-2:", "--r-3:", "--shadow:",
	} {
		if !strings.Contains(css, token) {
			t.Fatalf("stylesheet is missing token %s", token)
		}
	}
	// Every color names its value in both themes. The page follows the system, unless a theme is chosen.
	for _, want := range []string{"color-scheme: light dark", `:root[data-theme="light"]`, `:root[data-theme="dark"]`, "--ink: light-dark("} {
		if !strings.Contains(css, want) {
			t.Fatalf("stylesheet is missing %s", want)
		}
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
	// The sheets of the areas have no tokens of their own.
	for _, area := range []string{"builds", "account", "manage", "operator", "site"} {
		_, sheet := h.get(t, "/static/"+area+".css")
		components += sheet
	}
	hexColour := regexp.MustCompile(`#[0-9a-fA-F]{3,8}`)
	if match := hexColour.FindString(components); match != "" {
		t.Fatalf("component styles contain a raw colour %q", match)
	}
	for _, banned := range []string{"rgb(", "rgba(", "gradient", "light-dark("} {
		if strings.Contains(components, banned) {
			t.Fatalf("component styles contain raw value %q", banned)
		}
	}
}

// pageParts are the names that a template asks for: symbols of icons.svg and files of /static.
var (
	usedSymbol = regexp.MustCompile(`{{static "icons\.svg"}}#([a-z0-9-]+)`)
	usedFile   = regexp.MustCompile(`(?:"/static/|{{static ")([^"#]+)`)
	usedIcon   = regexp.MustCompile(`{{-? ?icon "([^"]+)"`)
)

// A missing symbol draws nothing, and no page would tell.
func TestPagesUseSymbolsAndFilesThatExist(t *testing.T) {
	icons, err := assets.ReadFile("static/icons.svg")
	if err != nil {
		t.Fatal(err)
	}
	files, err := assets.ReadDir("templates")
	if err != nil {
		t.Fatal(err)
	}
	symbols := map[string]bool{}
	for _, name := range tileIcons {
		symbols[name] = true
	}
	for status := range stateWords {
		symbols["s-"+status] = true
	}
	for _, file := range files {
		source, err := assets.ReadFile("templates/" + file.Name())
		if err != nil {
			t.Fatal(err)
		}
		for _, match := range append(usedIcon.FindAllSubmatch(source, -1), usedSymbol.FindAllSubmatch(source, -1)...) {
			symbols[string(match[1])] = true
		}
		for _, match := range usedFile.FindAllSubmatch(source, -1) {
			if name := string(match[1]); !strings.Contains(name, "{{") {
				if _, err := assets.ReadFile("static/" + name); err != nil {
					t.Errorf("%s: %v", file.Name(), err)
				}
			}
		}
	}
	for name := range symbols {
		if !strings.Contains(string(icons), `id="`+name+`"`) {
			t.Errorf("icons.svg has no %s", name)
		}
	}
}

// The content security policy forbids styles and scripts in the page, so a browser would drop them without a word.
func TestTemplatesHaveNoInlineStylesOrScripts(t *testing.T) {
	inline := regexp.MustCompile(`<style|\sstyle="|<script>|\son[a-z]+="|https?://[^" ]+\.(?:css|js|woff2)`)
	files, err := assets.ReadDir("templates")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		source, err := assets.ReadFile("templates/" + file.Name())
		if err != nil {
			t.Fatal(err)
		}
		if match := inline.Find(source); match != nil {
			t.Errorf("%s contains %q", file.Name(), match)
		}
	}
}

func TestThemeToggleAndScript(t *testing.T) {
	h := repoHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	_, dashboard := h.get(t, "/dashboard")
	for _, want := range []string{`data-theme-set="system"`, `data-theme-set="light"`, `data-theme-set="dark"`, `aria-pressed="false"`, `/static/theme.js`} {
		if !strings.Contains(dashboard, want) {
			t.Fatalf("dashboard is missing %s", want)
		}
	}
	signedOut := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	_, login := signedOut.get(t, "/login")
	if !strings.Contains(login, `data-theme-set="dark"`) {
		t.Fatal("the sign-in page has no theme toggle")
	}
	resp, script := h.get(t, "/static/theme.js")
	if resp.StatusCode != 200 {
		t.Fatalf("theme script = %d", resp.StatusCode)
	}
	for _, want := range []string{`dataset.theme`, `localStorage`, `prefers-color-scheme`, `[data-theme-set]`, `[data-theme-toggle]`} {
		if !strings.Contains(script, want) {
			t.Fatalf("theme script is missing %s", want)
		}
	}
}

func TestAgentScriptAnimatesChangedValues(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	resp, script := h.get(t, "/static/agents.js")
	if resp.StatusCode != 200 {
		t.Fatalf("agents script = %d", resp.StatusCode)
	}
	for _, want := range []string{"prefers-reduced-motion", `classList.add("changed")`, `data-field`} {
		if !strings.Contains(script, want) {
			t.Fatalf("agents script is missing %s", want)
		}
	}
}

// The arrow keys change a closed select on the way to the wanted choice, so only a form that reads may submit itself.
func TestOnlyFiltersSubmitThemselves(t *testing.T) {
	form := regexp.MustCompile(`<form[^>]*>`)
	files, err := assets.ReadDir("templates")
	if err != nil {
		t.Fatal(err)
	}
	filters, saved := 0, 0
	for _, file := range files {
		source, err := assets.ReadFile("templates/" + file.Name())
		if err != nil {
			t.Fatal(err)
		}
		for _, tag := range form.FindAllString(string(source), -1) {
			posts := strings.Contains(tag, `method="post"`)
			if strings.Contains(tag, "data-auto") {
				filters++
				if posts {
					t.Errorf("%s: a form that changes something submits itself: %s", file.Name(), tag)
				}
			}
			if strings.Contains(tag, "data-save") {
				saved++
				if !posts {
					t.Errorf("%s: a filter waits for a button: %s", file.Name(), tag)
				}
			}
		}
	}
	if filters == 0 || saved < 3 {
		t.Errorf("%d filters and %d values with a button", filters, saved)
	}
}

// contrastPairs are the texts and the grounds they stand on, as tokens.
var contrastPairs = map[string][]string{
	"ink":        {"canvas", "rail", "raised", "sunken", "hover", "pressed", "thumb", "accent-soft", "bad-soft", "warn-soft"},
	"ink-2":      {"canvas", "rail", "raised", "sunken", "hover", "pressed", "accent-soft", "bad-soft", "warn-soft"},
	"ink-3":      {"canvas", "rail", "raised", "sunken", "hover", "accent-soft"},
	"accent-ink": {"canvas", "rail", "raised", "sunken", "hover", "accent-soft"},
	"on-accent":  {"accent", "accent-hover"},
	"good":       {"canvas", "raised", "hover"},
	"bad":        {"canvas", "raised", "sunken", "hover", "bad-soft"},
	"warn":       {"canvas", "raised", "hover", "warn-soft"},
}

func TestTextsHaveEnoughContrast(t *testing.T) {
	css, err := assets.ReadFile("static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	colors := map[string][2]string{}
	for _, token := range regexp.MustCompile(`--([a-z0-9-]+): light-dark\((#[0-9a-f]{6}), (#[0-9a-f]{6})\);`).FindAllStringSubmatch(string(css), -1) {
		colors[token[1]] = [2]string{token[2], token[3]}
	}
	luminance := func(color string) float64 {
		sum := 0.0
		for i, weight := range []float64{0.2126, 0.7152, 0.0722} {
			value, err := strconv.ParseUint(color[1+2*i:3+2*i], 16, 8)
			if err != nil {
				t.Fatal(err)
			}
			part := float64(value) / 255
			if part <= 0.04045 {
				part /= 12.92
			} else {
				part = math.Pow((part+0.055)/1.055, 2.4)
			}
			sum += weight * part
		}
		return sum
	}
	check := func(text, ground string, least float64) {
		for theme, name := range []string{"light", "dark"} {
			front, back := colors[text][theme], colors[ground][theme]
			if front == "" || back == "" {
				t.Errorf("--%s or --%s is no color of both themes", text, ground)
				return
			}
			a, b := luminance(front), luminance(back)
			if ratio := (max(a, b) + 0.05) / (min(a, b) + 0.05); ratio < least {
				t.Errorf("--%s on --%s reaches %.2f:1 in the %s theme, not %.1f:1", text, ground, ratio, name, least)
			}
		}
	}
	for text, grounds := range contrastPairs {
		for _, ground := range grounds {
			check(text, ground, 4.5)
		}
	}
	check("control", "canvas", 3)
}
