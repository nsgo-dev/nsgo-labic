package server

import (
	"fmt"
	"html/template"
	"strconv"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/i18n"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

// pageSpec is one page of the console. Its template is templates/<name>.html, which defines "content".
type pageSpec struct {
	name string
	// title is the text of the browser's tab. A handler can set pageData.Title instead.
	title string
	// styles are loaded after app.css, by the name of their file in static. Every area has its own, so that people who work on different pages do not edit one file.
	styles []string
	// operator marks the pages for self-hosted runners, which have a side bar of their own without a workspace.
	operator bool
	// alone marks a page that people have to answer before the others open. It has no side bar, like the pages for people who are not signed in.
	alone bool
}

var consolePages = []pageSpec{
	{name: "builds", title: "Builds", styles: []string{"builds"}},
	{name: "build", styles: []string{"builds"}},
	{name: "builds-new", title: "New build", styles: []string{"builds"}},

	{name: "releases", title: "Releases", styles: []string{"manage"}},
	{name: "triggers", title: "Triggers", styles: []string{"manage"}},
	{name: "signing", title: "Signing", styles: []string{"manage"}},
	{name: "workspace", title: "Workspace", styles: []string{"account"}},
	{name: "workspace-delete", title: "Delete workspace", styles: []string{"account"}},
	{name: "repositories", title: "Repositories", styles: []string{"account"}},
	{name: "billing", title: "Billing", styles: []string{"account"}},
	{name: "account", title: "Account", styles: []string{"account"}},
	{name: "devices", title: "Devices", styles: []string{"account"}},

	{name: "dashboard", title: "Runner service", styles: []string{"operator"}, operator: true},
	{name: "agents", title: "Agents", styles: []string{"operator"}, operator: true},
	{name: "agent", title: "New agent", styles: []string{"operator"}, operator: true},
	{name: "groups", title: "Groups", styles: []string{"operator"}, operator: true},
	{name: "queue", title: "Queue", styles: []string{"operator"}, operator: true},
	{name: "runners", title: "Runners", styles: []string{"operator"}, operator: true},
	{name: "jobs", title: "Jobs", styles: []string{"operator"}, operator: true},
	// The page of a job has the stops, the failure and the log of the page of a build.
	{name: "job", title: "Job", styles: []string{"builds", "operator"}, operator: true},
	{name: "cloud", title: "Cloud", styles: []string{"operator"}, operator: true},
	{name: "events", title: "Events", styles: []string{"operator"}, operator: true},

	{name: "login", title: "Sign in", styles: []string{"account"}},
	{name: "authorize", title: "Allow access", styles: []string{"account"}},
	{name: "pair", title: "Connect a phone", styles: []string{"account"}},
	{name: "terms", title: "Terms", styles: []string{"account"}, alone: true},
	{name: "farewell", title: "Account deleted", styles: []string{"account"}},
	{name: "error", title: "Error", styles: []string{"account"}},
}

// parseTemplates reads a page with the shell and the parts that all pages share. The parts are described in DESIGN.md.
func parseTemplates(files ...string) (*template.Template, error) {
	for i, file := range files {
		files[i] = "templates/" + file + ".html"
	}
	return template.New("page").Funcs(templateFuncs).Funcs(languageFuncs(i18n.English)).ParseFS(assets, files...)
}

func (s *Server) loadPages() error {
	for _, spec := range consolePages {
		page, err := parseTemplates("layout", "parts", "support", "source_repositories", "operator_parts", spec.name)
		if err != nil {
			return fmt.Errorf("parse %s template: %w", spec.name, err)
		}
		if err := s.addPage(spec, page); err != nil {
			return err
		}
	}
	return nil
}

// templateFuncs are what templates call besides the methods of the views. DESIGN.md shows them in use.
var templateFuncs = template.FuncMap{
	"icon": icon, "tile": tile, "took": took, "args": args, "commas": commas, "size": sizeText, "short": shortCommit, "labels": labels, "words": words, "link": link, "static": staticURL,
	"languages": func() []i18n.Lang { return i18n.All },
}

// languageFuncs are the functions whose result depends on the language of the page.
func languageFuncs(lang i18n.Lang) template.FuncMap {
	return template.FuncMap{
		"t": lang.T, "rich": lang.Rich, "lang": func() string { return string(lang) }, "scriptWords": func() (template.JS, error) { return scriptWords(lang) },
		// gap stands between two sentences. Chinese and Japanese have no space there.
		"gap": func() string {
			if lang == i18n.English {
				return " "
			}
			return ""
		},
		// site is the address of a public page in the language.
		"site":        func(path string) string { return lang.Path() + path },
		"role":        func(role any) string { return lang.T(fmt.Sprint(role)) },
		"publication": func(status string) string { return lang.T(publicationLabel(status)) },
		"state":       func(status any) template.HTML { return state(lang, status) },
		"glyph":       func(status any) template.HTML { return glyph(lang, status) },
		"word":        func(status any) string { _, word := stateWord(status); return lang.T(word) },
		"count":       func(n any, one, many string) string { return counted(lang, n, one, many) },
		"target":      func(id string) string { return lang.T(targetName(id)) },
		"targetNames": func(triggers []store.BuildTrigger) string { return targetNames(lang, triggers) },
		// All times are in UTC. A page says so once, in the head of the column or with moment.
		"clock":  func(t any) template.HTML { return timeText(lang, t, "15:04") },
		"date":   func(t any) template.HTML { return timeText(lang, t, "2 January 2006") },
		"day":    func(t any) template.HTML { return timeText(lang, t, "2 Jan 2006") },
		"moment": func(t any) template.HTML { return timeText(lang, t, "2 Jan 2006, 15:04 UTC") },
		// dated is a time without markup, in an English layout of i18n.
		"dated": func(t any, layout string) string { at, _ := timeOf(t); return lang.Date(at, layout) },
	}
}

// icon draws a symbol of static/icons.svg. The classes are optional. It says nothing to a screen reader, so a word stands beside it or in the name of its control.
func icon(name string, classes ...string) template.HTML {
	return template.HTML(`<svg class="` + template.HTMLEscapeString(strings.Join(append([]string{"i"}, classes...), " ")) +
		`" aria-hidden="true"><use href="` + string(staticURL("icons.svg")) + `#` + template.HTMLEscapeString(name) + `"/></svg>`)
}

// tileIcons are the drawings of the systems. Their colors and outlines are in app.css.
var tileIcons = map[string]string{
	"linux": "p-linux", "windows": "p-windows", "android": "p-android", "web": "globe", "macos": "laptop", "ios": "smartphone", "tvos": "tv", "watchos": "watch",
}

// tile draws the tile of a system. It takes the id of a system or of a target, such as windows or windows_x64, and a class for its size: s, m, l or xl.
func tile(target, size string) template.HTML {
	system, _, _ := strings.Cut(target, "_")
	drawing, ok := tileIcons[system]
	if !ok {
		system, drawing = "other", "package"
	}
	return template.HTML(`<span class="tile t-` + system + ` ` + template.HTMLEscapeString(size) + `" aria-hidden="true"><svg><use href="` + string(staticURL("icons.svg")) + `#` + drawing + `"/></svg></span>`)
}

// stateWords are the names of the states of a build. The keys are also the names of the glyphs.
var stateWords = map[string]string{
	string(store.BuildAwaitingApproval): "Waiting for approval", string(store.BuildQueued): "Queued", string(store.BuildLaunching): "Launching", string(store.BuildRunning): "Running", string(store.BuildSucceeded): "Succeeded",
	string(store.BuildFailed): "Failed", string(store.BuildCancelled): "Cancelled", string(store.BuildError): "Error",
}

func stateWord(status any) (id, word string) {
	id = fmt.Sprint(status)
	word, ok := stateWords[id]
	if !ok {
		return "queued", id
	}
	return id, word
}

// state writes a state as its glyph and its word.
func state(lang i18n.Lang, status any) template.HTML {
	id, word := stateWord(status)
	word = lang.T(word)
	return template.HTML(`<span class="st st-` + id + `">` + string(icon("s-"+id)) + `<span class="word">` + template.HTMLEscapeString(word) + `</span></span>`)
}

// glyph writes a state as its glyph, and its word for screen readers alone.
func glyph(lang i18n.Lang, status any) template.HTML {
	id, word := stateWord(status)
	word = lang.T(word)
	return template.HTML(`<span class="st st-` + id + `">` + string(icon("s-"+id)) + `<span class="sr">` + template.HTMLEscapeString(word) + `</span></span>`)
}

// timeOf reads a time or a pointer to one. It is false for neither and for nil.
func timeOf(value any) (time.Time, bool) {
	switch t := value.(type) {
	case time.Time:
		return t.UTC(), true
	case *time.Time:
		if t != nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

func timeText(lang i18n.Lang, value any, layout string) template.HTML {
	t, ok := timeOf(value)
	if !ok {
		return ""
	}
	return template.HTML(`<time datetime="` + t.Format(time.RFC3339) + `">` + lang.Date(t, layout) + `</time>`)
}

// took writes a duration in the way of every page: 58s, 2m 04s, 1h 02m.
func took(d time.Duration) string {
	seconds := int64(d.Round(time.Second) / time.Second)
	switch {
	case seconds < 0:
		return "0s"
	case seconds < 60:
		return fmt.Sprintf("%ds", seconds)
	case seconds < 3600:
		return fmt.Sprintf("%dm %02ds", seconds/60, seconds%60)
	}
	return fmt.Sprintf("%dh %02dm", seconds/3600, seconds/60%60)
}

// counted writes a number and what it counts: 1 build, 3 builds.
func counted(lang i18n.Lang, n any, one, many string) string {
	text := commas(n)
	if text == "1" && lang == i18n.English {
		return "1 " + one
	}
	return lang.T("{n} "+many, text)
}

// commas writes a whole number with its thousands apart: 1,486.
func commas(n any) string {
	text := fmt.Sprint(n)
	digits := strings.TrimPrefix(text, "-")
	if _, err := strconv.ParseUint(digits, 10, 64); err != nil {
		return text
	}
	for at := len(digits) - 3; at > 0; at -= 3 {
		digits = digits[:at] + "," + digits[at:]
	}
	return text[:len(text)-len(strings.TrimPrefix(text, "-"))] + digits
}

// targetName is what pages call a target, such as Windows x64 for windows_x64.
func targetName(id string) string {
	if target, ok := lookupTarget(id); ok {
		return target.Label
	}
	return id
}

// args puts several values into the one that a part takes: {{template "targets" (args "Grid" .Grid "Rates" true)}}.
func args(pairs ...any) (map[string]any, error) {
	if len(pairs)%2 != 0 {
		return nil, fmt.Errorf("args takes names with their values")
	}
	out := map[string]any{}
	for i := 0; i < len(pairs); i += 2 {
		name, ok := pairs[i].(string)
		if !ok {
			return nil, fmt.Errorf("args: %v is not a name", pairs[i])
		}
		out[name] = pairs[i+1]
	}
	return out, nil
}

func shortCommit(sha string) string { return sha[:min(len(sha), 7)] }
