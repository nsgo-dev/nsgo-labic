package main

import (
	"context"
	"strconv"
	"strings"

	"github.com/nsgo-dev/nsgo/base"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/icons/lucide"
	"github.com/nsgo-dev/nsgo/mobile"
	"github.com/nsgo-dev/nsgo/ui"

	"github.com/nsgo-dev/nsgo-labic/app/locales"
	"github.com/nsgo-dev/nsgo-labic/cloudapi"
)

func (s *shell) repositoriesTab(cx *core.Scope) core.Node {
	return base.NewNav(cx, route{}).Stack(core.Style{FlexGrow: 1}, func(cx *core.Scope, _ route, _ func() int) base.NavPage {
		m := locales.For(cx)
		query := core.NewSignal(cx, "")
		pull := core.NewSignal(cx, false)
		// One workspace page supplies recent activity even when Builds is filtered. Older repositories still open their full history.
		recent := newRemote[cloudapi.Page[cloudapi.Build]](cx, s.a, s.s)
		recent.recall(s.builds.cacheKey())
		loadRecent := func() {
			recent.load(func(ctx context.Context) (cloudapi.Page[cloudapi.Build], error) {
				return s.s.client.Builds(ctx, s.workspace.ID, cloudapi.BuildFilter{Limit: 100})
			}, nil)
		}
		cx.Effect(func() {
			if s.a.tab.Get() == tabRepositories && s.online() {
				loadRecent()
			}
		})
		cx.Effect(func() {
			if !s.repos.get().loading && !recent.get().loading {
				pull.Set(false)
			}
		})
		refresh := func() {
			pull.Set(true)
			mobile.PlayHaptic(cx, mobile.HapticSelection)
			s.loadRepos()
			loadRecent()
		}
		p := page{title: m.Projects(), testID: "repositories-page", leading: s.workspaceMenu(cx, "repositories-workspace"),
			search: &core.HeaderSearch{Placeholder: m.Find(), TextFunc: query.Get, OnChange: query.Set, TestID: "repos-search"}}
		return p.scrolling(cx, refresh, pull.Get, s.guarded(cx, s.repos.stands, s.loadRepos, func(cx *core.Scope) core.Node {
			return core.Dynamic(func(cx *core.Scope) core.Node {
				repos := s.repos.get().value
				if len(repos) == 0 {
					return s.noRepositories(cx)
				}
				activity := recent.get()
				latest := make(map[string]cloudapi.Build)
				for _, b := range activity.value.Items {
					if _, ok := latest[b.Repository]; !ok {
						latest[b.Repository] = b
					}
				}
				needle := strings.ToLower(strings.TrimSpace(query.Get()))
				var rows []core.Node
				var apps []core.Node
				for _, repo := range repos {
					for _, app := range repo.StoreApps {
						if !strings.Contains(strings.ToLower(repo.FullName+" "+app.Identifier+" "+app.Directory), needle) {
							continue
						}
						apps = append(apps, ui.FormRow{Icon: lucide.Package, Symbol: "shippingbox.fill", IconVariant: ui.FormRowIconPlain, IconColor: core.ColorAccent, Title: app.Identifier, Detail: facts(destination(app.Target), repo.FullName, app.Directory), DetailMaxLines: 3, TestID: "store-app-" + repo.ID + "-" + app.Target, OnPress: func() { set(s.a.tab, tabReleases) }})
					}
					if !strings.Contains(strings.ToLower(repo.FullName), needle) {
						continue
					}
					row := ui.FormRow{Icon: lucide.FolderGit2, Symbol: "folder", IconVariant: ui.FormRowIconPlain, IconColor: core.ColorTextMuted, Detail: repo.DefaultBranch}
					if b, ok := latest[repo.FullName]; ok {
						look := lookOf(m, b.Status)
						row = stateRow(func() statusLook { return look })
						row.Detail = facts("#"+strconv.FormatInt(b.Number, 10), look.word, targetName(b.Target), b.Ref)
						row.DetailMaxLines = 2
					}
					row.Title, row.TestID = repo.FullName, "repo-"+repo.ID
					row.OnPress = func() { s.repositoryHistory(repo.ID) }
					if s.mayBuild {
						row.Accessory = ui.FormRowAccessoryNone
						row.Control = ui.IconButton{Icon: lucide.Plus, Size: 44, IconSize: 20, Label: m.StartInRepository(repo.FullName), TestID: "repo-start-" + repo.ID,
							Tint: func() core.Color { return core.ColorAccent }, OnPress: func() { s.form.openFor(repo.ID) }}
					}
					rows = append(rows, row)
				}
				if len(apps) > 0 {
					connected := group(cx, apps...)
					connected.Title = m.ConnectedApps()
					if len(rows) == 0 {
						return connected
					}
					others := group(cx, rows...)
					others.Title = m.Repositories()
					return core.Group{connected, others}
				}
				if len(rows) == 0 {
					return message{symbol: "magnifyingglass", icon: lucide.Search, title: m.NothingFound(), testID: "repos-none", room: pageRoom(cx, 0)}
				}
				return group(cx, rows...)
			})
		}))
	})
}

func (s *shell) repositoryHistory(id string) {
	s.builds.choose(filter{show: showAll, repository: id})
	s.stack.SetRoutes(route{})
	set(s.a.tab, tabBuilds)
}
