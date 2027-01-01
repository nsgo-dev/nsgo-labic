package main

import (
	"context"
	"slices"
	"time"

	"github.com/nsgo-dev/nsgo/base"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/icons/lucide"
	"github.com/nsgo-dev/nsgo/mobile"
	"github.com/nsgo-dev/nsgo/ui"

	"github.com/nsgo-dev/nsgo-labic/app/locales"
	"github.com/nsgo-dev/nsgo-labic/cloudapi"
)

// home is a signed-in account: who it is and which workspace shows.
type home struct {
	owner
	a *app
	s *session
	// clock is the time that ages and durations are shown against.
	clock *core.Signal[time.Time]
	// second is the clock of what runs, which goes on every second while something does.
	second *core.Signal[time.Time]
	me     *remote[cloudapi.Me]
	chosen *core.Signal[string]
}

func showHome(cx *core.Scope, a *app, s *session) core.Node {
	h := &home{owner: ownerOf(cx), a: a, s: s, clock: core.NewSignalFunc(cx, cx.WallTime(), time.Time.Equal), second: core.NewSignalFunc(cx, cx.WallTime(), time.Time.Equal), me: newRemote[cloudapi.Me](cx, a, s)}
	h.chosen = core.NewSignal(cx, core.Untracked(cx, func() string { id, _ := cx.Storage().GetItem(cachePrefix + "workspace"); return id }))
	every(cx, 15*time.Second, func() bool { return true }, h.tick)
	h.me.recall("me")
	h.loadMe()
	h.whenOnline(cx, h.loadMe)
	if !s.demo {
		a.keepTold()
		h.whenOnline(cx, func() {
			if _, untold := cx.Storage().GetItem(untoldKey); untold {
				a.keepTold()
			}
		})
	}
	current := core.NewMemo(cx, h.workspace)
	return core.Dynamic(func(cx *core.Scope) core.Node {
		if w := current.Get(); w.ID != "" {
			return newShell(cx, h, w).view(cx)
		}
		return h.noWorkspace(cx)
	})
}

func (h *home) tick() {
	h.clock.Set(h.cx.WallTime())
	h.tickSecond()
}

func (h *home) tickSecond() { h.second.Set(h.cx.WallTime()) }

func (h *home) online() bool { return h.cx.Env().Network().Online }

// whenOnline runs load when the connection comes back and when the app comes back to the front.
func (h *home) whenOnline(cx *core.Scope, load func()) {
	ready := core.NewMemo(cx, func() bool { return h.online() && cx.Env().Lifecycle() != core.LifecycleBackground })
	was := true
	cx.Effect(func() {
		is := ready.Get()
		if is && !was {
			core.Untracked(cx, func() bool { h.tick(); load(); return true })
		}
		was = is
	})
}

func (h *home) loadMe() {
	h.me.load(h.s.client.Me, func(me cloudapi.Me) { h.me.save("me", me) })
}

// workspace is the one to show: the chosen one, or the first while none is chosen or the user left it.
func (h *home) workspace() cloudapi.WorkspaceRef {
	all := h.me.get().value.Workspaces
	if i := slices.IndexFunc(all, func(w cloudapi.WorkspaceRef) bool { return w.ID == h.chosen.Get() }); i >= 0 {
		return all[i]
	}
	if len(all) > 0 {
		return all[0]
	}
	return cloudapi.WorkspaceRef{}
}

func (h *home) choose(id string) {
	h.chosen.Set(id)
	if !h.s.demo {
		keep(h.cx, cachePrefix+"workspace", id)
	}
}

// noWorkspace shows while the account loads or has nothing to show.
func (h *home) noWorkspace(cx *core.Scope) core.Node {
	m := locales.For(cx)
	return alone(cx, page{title: m.AppName(), inline: true, testID: "no-workspace-page"},
		h.guarded(cx, h.me.stands, h.loadMe, func(cx *core.Scope) core.Node {
			return message{symbol: "square.stack.3d.up.slash", icon: lucide.Boxes, title: m.NoWorkspace(), testID: "no-workspace", room: pageRoom(cx, 120)}
		}),
		core.Show{When: func() bool { return !h.me.get().loading }, Then: func(cx *core.Scope) core.Node {
			return group(cx, ui.FormRow{Title: m.SignOut(), Variant: ui.FormRowDanger, TestID: "sign-out", OnPress: h.a.signOut})
		}},
	)
}

// route is a page of a tab's stack.
type route struct {
	Page string
	ID   string
}

const (
	pageBuild   = "build"
	pageLog     = "log"
	pageUsage   = "usage"
	pageDevices = "devices"
	pageDelete  = "delete"
	// pageRepository chooses the repository to build.
	pageRepository = "repository"
)

// shell is one workspace with its tabs.
type shell struct {
	*home
	owner
	workspace cloudapi.WorkspaceRef
	mayBuild  bool
	space     *remote[cloudapi.Workspace]
	repos     *remote[[]cloudapi.Repository]
	targets   *remote[[]cloudapi.Target]
	builds    *buildList
	stack     *base.Nav[route]
	// options are the pages of the Settings tab.
	options *base.Nav[route]
	form    *startForm
	// starting says that the sheet for a new build shows.
	starting *core.Signal[bool]
}

func newShell(cx *core.Scope, h *home, w cloudapi.WorkspaceRef) *shell {
	s := &shell{home: h, owner: ownerOf(cx), workspace: w, mayBuild: w.Role != cloudapi.RoleViewer,
		space: newRemote[cloudapi.Workspace](cx, h.a, h.s), repos: newRemote[[]cloudapi.Repository](cx, h.a, h.s), targets: newRemote[[]cloudapi.Target](cx, h.a, h.s),
		stack: base.NewNav(cx, route{}), options: base.NewNav(cx, route{}), starting: core.NewSignal(cx, false)}
	s.builds = newBuildList(cx, s)
	s.form = newStartForm(cx, s)
	s.space.recall("workspace/" + w.ID)
	s.repos.recall("repositories/" + w.ID)
	s.loadSpace()
	s.loadRepos()
	h.whenOnline(cx, func() { s.loadSpace(); s.loadRepos(); s.builds.reload() })
	h.a.showing = func() string {
		if routes := s.stack.Routes(); len(routes) > 1 {
			return routes[len(routes)-1].ID
		}
		return ""
	}
	h.a.show = func(id string) {
		s.open(id)
		s.settle(id)
	}
	if id := h.a.target; id != "" {
		h.a.target = ""
		s.stack.Push(route{Page: pageBuild, ID: id})
		s.settle(id)
	}
	return s
}

// settle changes to the workspace of a build that was opened from outside the lists, while the build still shows.
func (s *shell) settle(id string) {
	all := s.me.now().value.Workspaces
	if len(all) < 2 {
		return
	}
	run(s.owner, func(ctx context.Context) (cloudapi.BuildDetail, error) { return s.s.client.Build(ctx, id) }, func(b cloudapi.BuildDetail, err error) {
		if err != nil || b.Workspace == s.workspace.ID || s.a.showing == nil || s.a.showing() != id || !slices.ContainsFunc(all, func(w cloudapi.WorkspaceRef) bool { return w.ID == b.Workspace }) {
			return
		}
		s.a.target = id
		s.choose(b.Workspace)
	})
}

func (s *shell) loadSpace() {
	s.space.load(func(ctx context.Context) (cloudapi.Workspace, error) {
		return s.s.client.Workspace(ctx, s.workspace.ID)
	},
		func(w cloudapi.Workspace) { s.space.save("workspace/"+w.ID, w) })
}

func (s *shell) loadRepos() {
	s.repos.load(func(ctx context.Context) ([]cloudapi.Repository, error) {
		page, err := s.s.client.Repositories(ctx, s.workspace.ID)
		return page.Items, err
	}, func(all []cloudapi.Repository) { s.repos.save("repositories/"+s.workspace.ID, all) })
}

func (s *shell) loadTargets() {
	s.targets.load(func(ctx context.Context) ([]cloudapi.Target, error) {
		page, err := s.s.client.Targets(ctx, s.workspace.ID)
		return page.Items, err
	}, nil)
}

// open shows a build on the Builds tab.
func (s *shell) open(id string) {
	set(s.a.tab, tabBuilds)
	s.stack.SetRoutes(route{}, route{Page: pageBuild, ID: id})
}

// log shows the log of a build.
func (s *shell) log(id string) { s.stack.Push(route{Page: pageLog, ID: id}) }

// share offers the address of a build's page.
func (s *shell) share(id string) {
	s.a.cx.Share(core.ShareOptions{Text: s.s.Server + "/builds/" + id}, nil)
}

// on reports whether the page at the top of the first tab is this one, and in sight.
func (s *shell) on(r route) bool {
	routes := s.stack.Routes()
	return s.a.tab.Get() == tabBuilds && routes[len(routes)-1] == r
}

// These IDs are stored under "section". Keep them stable when reordering the bar.
const (
	tabBuilds = iota
	tabUsage
	tabSettings
	tabRepositories
	tabReleases
)

// selectTab shows a tab. The one that shows already goes back to its first page, as in the system's apps.
func (s *shell) selectTab(tab int) {
	if tab != s.a.tab.GetUntracked() {
		set(s.a.tab, tab)
		if tab == tabSettings && s.options.Depth() > 0 {
			// Builds have used more since the page was last shown.
			s.loadSpace()
		}
		return
	}
	switch tab {
	case tabBuilds:
		s.stack.PopToRoot()
	case tabSettings:
		s.options.PopToRoot()
	}
}

func (s *shell) view(cx *core.Scope) core.Node {
	m := locales.For(cx)
	order := [...]int{tabBuilds, tabRepositories, tabReleases, tabSettings}
	tabs := []ui.ShellTab{
		{Text: m.Builds(), SystemIcon: "hammer.fill", Icon: lucide.Hammer, TestID: "tab-builds", SectionTestID: "builds", Content: s.buildsTab},
		{Text: m.Projects(), SystemIcon: "folder.fill", Icon: lucide.FolderGit2, TestID: "tab-repositories", SectionTestID: "repositories", Content: s.repositoriesTab},
		{Text: m.Releases(), SystemIcon: "paperplane.fill", Icon: lucide.Send, TestID: "tab-releases", SectionTestID: "releases", Content: s.releasesTab},
		{Text: m.Settings(), SystemIcon: "gearshape.fill", Icon: lucide.Settings, TestID: "tab-settings", SectionTestID: "settings", Content: s.settingsTab},
	}
	return core.Group{
		ui.TabShell{Label: m.Sections(), Tabs: tabs, TestID: "tabs", OnChange: func(i int) { s.selectTab(order[i]) },
			Selected: func() int {
				id := s.a.tab.Get()
				if id == tabUsage {
					id = tabSettings
				}
				return max(0, slices.Index(order[:], id))
			},
			// A log takes the whole height.
			BarHidden: func() bool {
				routes := s.stack.Routes()
				return s.a.tab.Get() == tabBuilds && routes[len(routes)-1].Page == pageLog
			},
			Widths: []ui.TabShellWidth{{MinWidth: 600, Edge: mobile.TabBarLeading}, {MinWidth: 1000, Form: ui.TabShellSidebar}}},
		s.form.sheet(cx),
	}
}

// workspaceMenu chooses the workspace, at the start of a page's header. Whoever has only one sees none.
func (s *shell) workspaceMenu(cx *core.Scope, testID string) []core.Node {
	m := locales.For(cx)
	all := core.Untracked(cx, s.me.get).value.Workspaces
	if len(all) < 2 {
		return nil
	}
	return []core.Node{ui.Select[string]{Label: m.Workspace(), TestID: testID, Style: core.Style{MaxWidth: core.Pt(200)}, Value: func() string { return s.workspace.ID }, OnChange: s.choose,
		Options: options(all, func(w cloudapi.WorkspaceRef) (string, string) { return w.ID, w.Name })}}
}

func (s *shell) buildsTab(*core.Scope) core.Node {
	back := func() { s.stack.Pop(1) }
	return s.stack.Stack(core.Style{FlexGrow: 1}, func(cx *core.Scope, r route, _ func() int) base.NavPage {
		switch r.Page {
		case pageBuild:
			return newBuildPage(cx, s, r.ID).view(cx, back)
		case pageLog:
			return newLogPage(cx, s, r.ID).view(cx, back)
		}
		return s.builds.view(cx)
	})
}
