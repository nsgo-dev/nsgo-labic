package server

import (
	"context"
	"encoding/json"
	"html"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	"github.com/nsgo-dev/nsgo-labic/internal/i18n"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

// languageCookie keeps the language that a person chose in the menu. Without it, the browser's own languages decide.
const languageCookie = "lang"

type languageKey struct{}

// inLanguage serves a public page at its address in a language.
func inLanguage(lang i18n.Lang, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		next(w, r.WithContext(context.WithValue(r.Context(), languageKey{}, lang)))
	}
}

// languageOf is the language of the address, or the one that the person prefers.
func (s *Server) languageOf(r *http.Request) i18n.Lang {
	if lang, ok := r.Context().Value(languageKey{}).(i18n.Lang); ok {
		return lang
	}
	if cookie, err := r.Cookie(languageCookie); err == nil {
		if lang, ok := i18n.Parse(cookie.Value); ok {
			return lang
		}
	}
	return i18n.Match(r.Header.Get("Accept-Language"))
}

// leadToLanguage sends a visitor of an English public page to the one in their language. Search engines send no language and get the page.
func (s *Server) leadToLanguage(w http.ResponseWriter, r *http.Request, path string) bool {
	if _, chosen := r.Context().Value(languageKey{}).(i18n.Lang); chosen {
		return false
	}
	w.Header().Add("Vary", "Accept-Language, Cookie")
	lang := s.languageOf(r)
	if lang == i18n.English {
		return false
	}
	http.Redirect(w, r, lang.Path()+path, http.StatusFound)
	return true
}

// handleLanguage keeps the chosen language and returns to the page.
func (s *Server) handleLanguage(w http.ResponseWriter, r *http.Request) {
	lang, ok := i18n.Parse(r.PostFormValue("lang"))
	if !ok {
		s.fail(w, r, http.StatusBadRequest, "That language does not exist.")
		return
	}
	s.setCookie(w, languageCookie, string(lang), 365*24*60*60, true)
	if user, ok := s.currentUser(r); ok {
		// Messages by email follow the menu too.
		if err := s.store.SetMailLanguage(r.Context(), user.ID, string(lang)); err != nil {
			slog.WarnContext(r.Context(), "save the language of messages failed", "user", user.ID, "error", err)
		}
	}
	http.Redirect(w, r, inOtherLanguage(r.PostFormValue("next"), lang), http.StatusSeeOther)
}

// inOtherLanguage is the same page of this server in a language. Only public pages have the language in their address.
func inOtherLanguage(page string, lang i18n.Lang) string {
	target, err := url.Parse(page)
	if err != nil || target.Host != "" || target.Scheme != "" || !strings.HasPrefix(target.Path, "/") || strings.HasPrefix(target.Path, "//") || strings.Contains(target.Path, `\`) {
		return lang.Path() + "/"
	}
	for _, from := range i18n.All {
		rest, ok := strings.CutPrefix(target.Path, from.Path()+"/")
		if from != i18n.English && ok {
			target.Path = lang.Path() + "/" + rest
			break
		}
	}
	if strings.HasPrefix(target.Path, "//") {
		return lang.Path() + "/"
	}
	// The menu decides from now on, not the link that led to the page.
	if query := target.Query(); query.Has("lang") {
		query.Del("lang")
		target.RawQuery = query.Encode()
	}
	return target.RequestURI()
}

// pagePath is the address to come back to. The answer to a form has none, and a sign-in that failed cannot be opened a second time.
func pagePath(r *http.Request) string {
	if r.Method != http.MethodGet && r.Method != http.MethodHead || strings.HasPrefix(r.URL.Path, "/auth/") {
		return "/"
	}
	return r.URL.RequestURI()
}

// addPage makes a page for every language from its template.
func (s *Server) addPage(spec pageSpec, page *template.Template) error {
	s.pages[spec.name], s.specs[spec.name] = map[i18n.Lang]*template.Template{}, spec
	for _, lang := range i18n.All {
		own, err := page.Clone()
		if err != nil {
			return err
		}
		s.pages[spec.name][lang] = own.Funcs(languageFuncs(lang))
	}
	return nil
}

// link makes the attribute of a link in a text with markup: <a{link}>. Like html/template, it follows no scheme that could run a script.
func link(address string) template.HTML {
	target, err := url.Parse(address)
	if err != nil || target.Scheme != "" && target.Scheme != "https" && target.Scheme != "http" && target.Scheme != "mailto" {
		address = "#"
	}
	return template.HTML(` href="` + html.EscapeString(address) + `"`)
}

// scriptTexts are what the scripts in static say, in English.
var scriptTexts = []string{
	"Copied", "{n} selected", "{n} targets", "Choose targets", "Start {n} builds", "Start build",
	"{target} requires NSGo Cloud.", "{target} requires your build hosts.", "{target} has no app store package.", "Choose at least one target.",
	"Send again in {n} s",
}

// scriptWords is the translation of scriptTexts as JSON. The scripts fall back to their own English.
func scriptWords(lang i18n.Lang) (template.JS, error) {
	words := map[string]string{}
	if lang != i18n.English {
		for _, text := range scriptTexts {
			words[text] = lang.T(text)
		}
	}
	out, err := json.Marshal(words)
	return template.JS(out), err
}

func targetNames(lang i18n.Lang, triggers []store.BuildTrigger) string {
	names := make([]string, len(triggers))
	for i, trigger := range triggers {
		names[i] = lang.T(targetName(trigger.Target))
	}
	return strings.Join(names, ", ")
}
