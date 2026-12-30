package server

import (
	"bytes"
	"fmt"
	"html/template"
	"io/fs"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"

	"github.com/nsgo-dev/nsgo-labic/docs/cloud"
	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/plans"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

// siteDocs orders the pages of docs/cloud. The first one is /docs.
var siteDocs = []string{"getting-started", "builds", "signing", "workspaces", "billing", "security"}

type siteDoc struct {
	ID    string
	Title string
	Body  template.HTML
}

type siteView struct {
	Title string
	// Active is the current entry of the site's navigation.
	Active string
	// Preview marks a service that is not on sale yet.
	Preview     bool
	Plans       []plans.Plan
	Targets     []buildTarget
	MacRate     int64
	PackCredits int
	PackPrice   string
	Docs        []siteDoc
	Doc         siteDoc
}

func (siteView) Size(bytes int64) string { return store.SizeText(bytes) }

// MacMinutes is how many minutes on a Mac the plan's credits buy.
func (v siteView) MacMinutes(plan plans.Plan) int64 { return plan.Credits / v.MacRate }

// docLink matches links between the Markdown files, which work on GitHub too.
var docLink = regexp.MustCompile(`href="([a-z-]+)\.md(#[^"]*)?"`)

// loadSite prepares the product pages: landing page, prices and user docs.
func (s *Server) loadSite() error {
	for _, name := range []string{"home", "pricing", "docs"} {
		page, err := template.ParseFS(assets, "templates/site.html", "templates/support.html", "templates/site_"+name+".html")
		if err != nil {
			return fmt.Errorf("parse site %s template: %w", name, err)
		}
		s.pages["site_"+name] = page
	}
	markdown := goldmark.New(goldmark.WithExtensions(extension.Table), goldmark.WithParserOptions(parser.WithAutoHeadingID()))
	s.docs = map[string]siteDoc{}
	for _, id := range siteDocs {
		source, err := fs.ReadFile(cloud.Files, id+".md")
		if err != nil {
			return err
		}
		heading, _, _ := strings.Cut(string(source), "\n")
		var body bytes.Buffer
		if err := markdown.Convert(source, &body); err != nil {
			return fmt.Errorf("render docs %s: %w", id, err)
		}
		s.docs[id] = siteDoc{
			ID: id, Title: strings.TrimPrefix(heading, "# "),
			// The Markdown is part of this program, and goldmark drops raw HTML.
			Body: template.HTML(docLink.ReplaceAllString(body.String(), `href="/docs/$1$2"`)),
		}
	}
	return nil
}

func (s *Server) renderSite(w http.ResponseWriter, r *http.Request, page string, view siteView) {
	data := pageData{Site: &view}
	if user, ok := s.currentUser(r); ok {
		data.User = &user
	}
	view.Preview = s.cfg.Builds.Site == config.SitePreview
	view.Plans, view.Targets = plans.All, allBuildTargets
	if !s.sellsApple() {
		view.Targets = slices.DeleteFunc(slices.Clone(allBuildTargets), func(t buildTarget) bool { return t.OS == store.OSMacOS })
	}
	view.PackCredits, view.PackPrice = plans.PackCredits, plans.Dollars(plans.PackCents)
	view.MacRate = 1
	if rate, ok := s.cfg.RateForOS(store.OSMacOS); ok && rate > 0 {
		view.MacRate = rate
	}
	s.render(w, "site_"+page, data)
}

func (s *Server) handlePricing(w http.ResponseWriter, r *http.Request) {
	s.renderSite(w, r, "pricing", siteView{Title: "Pricing", Active: "pricing"})
}

func (s *Server) handleDocs(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("page")
	if id == "" {
		id = siteDocs[0]
	}
	doc, ok := s.docs[id]
	if !ok {
		s.fail(w, r, http.StatusNotFound, "That page does not exist.")
		return
	}
	view := siteView{Title: doc.Title, Active: "docs", Doc: doc}
	for _, id := range siteDocs {
		view.Docs = append(view.Docs, s.docs[id])
	}
	s.renderSite(w, r, "docs", view)
}
