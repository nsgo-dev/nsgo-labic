package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"html"
	"html/template"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"

	"github.com/nsgo-dev/nsgo-labic/docs/cloud"
	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/i18n"
	"github.com/nsgo-dev/nsgo-labic/internal/plans"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

// siteDocs orders the pages of docs/cloud. The first one is /docs.
var siteDocs = []string{"getting-started", "builds", "signing", "workspaces", "billing", "security"}

type siteDoc struct {
	ID    string
	Title string
	Body  template.HTML
	// Lang is set when the page is in another language than the one around it.
	Lang i18n.Lang
	// Parts are the headings of the page, for the list beside it.
	Parts []docPart
}

type docPart struct{ ID, Title string }

// siteSystem is a system that packages can be for, with its variants as the console names them.
type siteSystem struct {
	ID, Name string
	Variants []string
}

// sitePlan is one column of the comparison of the plans.
type sitePlan struct {
	plans.Plan
	// Amount and Per are the price and what it is for.
	Amount, Per string
	Rows        []planRow
}

// planRow is one line of the comparison, on the page of prices and on the one for billing. No marks what a plan does not have.
type planRow struct {
	Name, Value string
	No          bool
}

type siteView struct {
	Title string
	// Path is the address of a page that exists in every language, without the language. It is empty for the others.
	Path string
	// Alternates are the addresses of the page in every language, for search engines.
	Alternates []siteAlternate
	// Active is the current entry of the site's navigation.
	Active string
	// Preview marks a service that is not on sale yet.
	Preview     bool
	Plans       []sitePlan
	Systems     []siteSystem
	MacRate     int64
	PackCredits int
	PackPrice   string
	// Linked shows the pages about the product in the navigation.
	Linked bool
	// Base is the path of the pages in Docs, and DocsName what they are.
	Base, DocsName string
	Docs           []siteDoc
	Doc            siteDoc
	// Before and After are the pages beside this one.
	Before, After *siteDoc
}

// planRows compares the plans. The names of the rows are the same for every plan, so that the columns stand beside each other.
func planRows(plan plans.Plan, apple string, macRate int64) []planRow {
	number := func(n int64, unlimited string) string {
		if n < 0 {
			return unlimited
		}
		return commas(n)
	}
	const macs = "Spent on a Mac"
	has := func(name string, ok bool) planRow {
		if ok {
			return planRow{Name: name, Value: "Yes"}
		}
		return planRow{Name: name, Value: "No", No: true}
	}
	rows := []planRow{{Name: "Credits a month", Value: number(plan.Credits, "By contract")}}
	switch {
	case apple == config.AppleOn && !plan.Apple:
		rows = append(rows, planRow{Name: macs, Value: "Not included", No: true})
	case apple == config.AppleOn && plan.Credits < 0:
		rows = append(rows, planRow{Name: macs, Value: "By contract"})
	case apple == config.AppleOn:
		rows = append(rows, planRow{Name: macs, Value: commas(plan.Credits/macRate) + " min"})
	case apple == config.AppleWaitlist && plan.SelfHosted:
		rows = append(rows, planRow{Name: "Apple targets", Value: "On your own Macs"})
	case apple == config.AppleWaitlist && plan.Apple:
		rows = append(rows, planRow{Name: "Apple targets", Value: "Waiting list"})
	case apple == config.AppleWaitlist:
		rows = append(rows, planRow{Name: "Apple targets", Value: "Not included", No: true})
	}
	return append(rows,
		planRow{Name: "Builds a month", Value: number(plan.Builds, "No limit")},
		planRow{Name: "Builds at a time", Value: commas(int64(plan.Concurrency))},
		planRow{Name: "Longest build", Value: commas(plan.MaxMinutes) + " min"},
		has("Private repositories", plan.Private),
		has("Signing", plan.Signing),
		planRow{Name: "Members", Value: number(int64(plan.Members), "No limit")},
		planRow{Name: "Packages of a build", Value: store.SizeText(plan.PackageBytes)},
		planRow{Name: "Packages stored", Value: store.SizeText(plan.StorageBytes)},
		planRow{Name: "Downloads a month", Value: store.SizeText(plan.DownloadBytes)},
		planRow{Name: "Packages and logs kept", Value: commas(int64(plan.RetentionDays)) + " days"},
		has("Your own build hosts", plan.SelfHosted),
	)
}

// macRate is the credits that a minute on a Mac uses.
func (s *Server) macRate() int64 {
	if rate, ok := s.cfg.RateForOS(store.OSMacOS); ok && rate > 0 {
		return rate
	}
	return 1
}

// siteSystems names the systems of the targets, each once, in the order of the targets.
func siteSystems(targets []buildTarget) []siteSystem {
	var systems []siteSystem
	for _, target := range targets {
		id, _, _ := strings.Cut(target.ID, "_")
		name, variant, _ := strings.Cut(target.Label, " ")
		at := slices.IndexFunc(systems, func(s siteSystem) bool { return s.ID == id })
		if at < 0 {
			systems = append(systems, siteSystem{ID: id, Name: name})
			at = len(systems) - 1
		}
		if variant != "" {
			systems[at].Variants = append(systems[at].Variants, variant)
		}
	}
	return systems
}

// docLink matches links between the Markdown files, which work on GitHub too.
var docLink = regexp.MustCompile(`href="([a-z-]+)\.md(#[^"]*)?"`)

// docHeading matches the headings of the parts of a page, as goldmark writes them, and htmlTag what is formatted in them.
var (
	docHeading = regexp.MustCompile(`<h2 id="([^"]+)">(.*?)</h2>`)
	headingID  = regexp.MustCompile(`<h[1-6] id="([^"]+)">`)
	htmlTag    = regexp.MustCompile(`<[^>]*>`)
)

// docParts lists the headings of the parts of a page.
func docParts(body string) []docPart {
	var parts []docPart
	for _, match := range docHeading.FindAllStringSubmatch(body, -1) {
		parts = append(parts, docPart{ID: match[1], Title: html.UnescapeString(htmlTag.ReplaceAllString(match[2], ""))})
	}
	return parts
}

// renderDoc turns a Markdown file into a page. goldmark drops raw HTML.
func renderDoc(id, base string, source []byte) (siteDoc, error) {
	markdown := goldmark.New(goldmark.WithExtensions(extension.Table), goldmark.WithParserOptions(parser.WithAutoHeadingID()))
	heading, _, _ := strings.Cut(string(source), "\n")
	var body bytes.Buffer
	if err := markdown.Convert(source, &body); err != nil {
		return siteDoc{}, fmt.Errorf("render %s%s: %w", base, id, err)
	}
	return siteDoc{
		ID: id, Parts: docParts(body.String()), Title: strings.TrimSpace(strings.TrimPrefix(heading, "# ")),
		Body: template.HTML(docLink.ReplaceAllString(body.String(), `href="`+base+`$1$2"`)),
	}, nil
}

// loadLegal prepares the operator's terms, privacy policy and other legal pages.
func (s *Server) loadLegal() error {
	page, err := parseTemplates("site", "parts", "support", "site_docs")
	if err != nil {
		return fmt.Errorf("parse site docs template: %w", err)
	}
	if err := s.addPage(pageSpec{name: "site_docs", styles: []string{"site"}}, page); err != nil {
		return err
	}
	s.legal = map[i18n.Lang][]siteDoc{}
	for _, id := range s.cfg.Support.Pages {
		source, err := os.ReadFile(filepath.Join(s.cfg.Support.Dir, id+".md"))
		if err != nil {
			return err
		}
		english, err := renderDoc(id, config.LegalPath, source)
		if err != nil {
			return err
		}
		for _, lang := range i18n.All {
			doc := english
			if lang != i18n.English {
				source, err := os.ReadFile(filepath.Join(s.cfg.Support.Dir, id+"."+string(lang)+".md"))
				if errors.Is(err, fs.ErrNotExist) {
					// Without a translation, the English page stands at the address of the language.
					doc.Lang = i18n.English
				} else if err != nil {
					return err
				} else if doc, err = translateDoc(english, lang.Path()+config.LegalPath, source); err != nil {
					return err
				}
			}
			s.legal[lang] = append(s.legal[lang], doc)
		}
	}
	return nil
}

// loadSite prepares the product pages: landing page, prices and user docs.
func (s *Server) loadSite() error {
	for _, name := range []string{"home", "pricing", "docs"} {
		page, err := parseTemplates("site", "parts", "support", "site_"+name)
		if err != nil {
			return fmt.Errorf("parse site %s template: %w", name, err)
		}
		if err := s.addPage(pageSpec{name: "site_" + name, styles: []string{"site"}}, page); err != nil {
			return err
		}
	}
	s.docs = map[i18n.Lang][]siteDoc{}
	for _, id := range siteDocs {
		source, err := fs.ReadFile(cloud.Files, id+".md")
		if err != nil {
			return err
		}
		english, err := renderDoc(id, "/docs/", source)
		if err != nil {
			return err
		}
		for _, lang := range i18n.All {
			doc := english
			if lang != i18n.English {
				source, err := fs.ReadFile(cloud.Files, string(lang)+"/"+id+".md")
				if err != nil {
					return err
				}
				if doc, err = translateDoc(english, lang.Path()+"/docs/", source); err != nil {
					return err
				}
			}
			s.docs[lang] = append(s.docs[lang], doc)
		}
	}
	return nil
}

// translateDoc turns the translation of a page into one. It takes the ids of the headings from the English page, so a link to a part leads to it in every language.
func translateDoc(english siteDoc, base string, source []byte) (siteDoc, error) {
	ids := headingID.FindAllStringSubmatch(string(english.Body), -1)
	doc, err := renderDoc(english.ID, base, source)
	if err != nil {
		return siteDoc{}, err
	}
	at := 0
	body := headingID.ReplaceAllStringFunc(string(doc.Body), func(heading string) string {
		at++
		if at > len(ids) {
			return heading
		}
		return ids[at-1][0]
	})
	if at != len(ids) {
		return siteDoc{}, fmt.Errorf("the translation %s%s has %d headings, and the English page %d", base, doc.ID, at, len(ids))
	}
	doc.Body = template.HTML(body)
	doc.Parts = docParts(body)
	return doc, nil
}

type siteAlternate struct{ Lang, URL string }

func (s *Server) renderSite(w http.ResponseWriter, r *http.Request, page string, view siteView) {
	if view.Path != "" {
		if s.leadToLanguage(w, r, view.Path) {
			return
		}
		for _, lang := range i18n.All {
			view.Alternates = append(view.Alternates, siteAlternate{string(lang), s.cfg.BaseURL + lang.Path() + view.Path})
		}
		view.Alternates = append(view.Alternates, siteAlternate{"x-default", s.cfg.BaseURL + view.Path})
	}
	data := pageData{Site: &view}
	if user, ok := s.currentUser(r); ok {
		data.User = &user
	}
	view.Preview, view.Linked = s.cfg.Builds.Site == config.SitePreview, s.cfg.Builds.Site != ""
	targets := allBuildTargets
	if !s.sellsApple() {
		targets = slices.DeleteFunc(slices.Clone(allBuildTargets), func(t buildTarget) bool { return t.OS == store.OSMacOS })
	}
	view.Systems = siteSystems(targets)
	view.PackCredits, view.PackPrice = plans.PackCredits, plans.Dollars(plans.PackCents)
	view.MacRate = s.macRate()
	for _, plan := range plans.All {
		amount, per, _ := strings.Cut(plan.Price(), "/")
		view.Plans = append(view.Plans, sitePlan{Plan: plan, Amount: amount, Per: per, Rows: planRows(plan, s.cfg.Builds.Apple, view.MacRate)})
	}
	s.render(w, r, "site_"+page, data)
}

func (s *Server) handlePricing(w http.ResponseWriter, r *http.Request) {
	s.renderSite(w, r, "pricing", siteView{Title: "Pricing", Active: "pricing", Path: "/pricing"})
}

func (s *Server) handleDocs(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("page")
	if id == "" {
		id = siteDocs[0]
	}
	at := slices.Index(siteDocs, id)
	if at < 0 {
		s.fail(w, r, http.StatusNotFound, "That page does not exist.")
		return
	}
	lang := s.languageOf(r)
	s.renderDocs(w, r, siteView{Active: "docs", Path: "/docs/" + id, Base: lang.Path() + "/docs/", DocsName: "Docs", Docs: s.docs[lang]}, at)
}

func (s *Server) handleLegal(w http.ResponseWriter, r *http.Request) {
	at := slices.Index(s.cfg.Support.Pages, r.PathValue("page"))
	if at < 0 {
		s.fail(w, r, http.StatusNotFound, "That page does not exist.")
		return
	}
	// The English text decides, so a translation links to it as /legal/terms?lang=en, which shows it to readers of every language.
	if _, chosen := r.Context().Value(languageKey{}).(i18n.Lang); !chosen && r.URL.Query().Get("lang") == string(i18n.English) {
		r = r.WithContext(context.WithValue(r.Context(), languageKey{}, i18n.English))
	}
	lang := s.languageOf(r)
	s.renderDocs(w, r, siteView{Path: config.LegalPath + s.cfg.Support.Pages[at], Base: lang.Path() + config.LegalPath, DocsName: "Legal", Docs: s.legal[lang]}, at)
}

// renderDocs shows the page at the index, with links to those beside it.
func (s *Server) renderDocs(w http.ResponseWriter, r *http.Request, view siteView, at int) {
	view.Doc, view.Title = view.Docs[at], view.Docs[at].Title
	if at > 0 {
		view.Before = &view.Docs[at-1]
	}
	if at+1 < len(view.Docs) {
		view.After = &view.Docs[at+1]
	}
	s.renderSite(w, r, "docs", view)
}
