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
	clock  *core.Signal[time.Time]
	me     *remote[cloudapi.Me]
	chosen *core.Signal[string]
}

func showHome(cx *core.Scope, a *app, s *session) core.Node {
	h := &home{owner: ownerOf(cx), a: a, s: s, clock: core.NewSignalFunc(cx, cx.WallTime(), time.Time.Equal), me: newRemote[cloudapi.Me](cx, a, s)}
	h.chosen = core.NewSignal(cx, core.Untracked(cx, func() string { id, _ := cx.Storage().GetItem(cachePrefix + "workspace"); return id }))
	every(cx, 15*time.Second, func() bool { return true }, h.tick)
	h.me.recall("me")
	h.loadMe()
	h.whenOnline(cx, h.loadMe)
	current := core.NewMemo(cx, h.workspace)
	return core.Dynamic(func(cx *core.Scope) core.Node {
		if w := current.Get(); w.ID != "" {
			return newShell(cx, h, w).view(cx)
		}
		return h.noWorkspace(cx)
	})
}

func (h *home) tick() { h.clock.Set(h.cx.WallTime()) }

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
	return core.View{Style: ui.FillRest, StyleFunc: background(cx), Children: []core.Node{core.View{
		Style: core.Style{Padding: core.All(pad), PaddingEnv: core.EnvEdges{Top: core.EnvSafeArea}, Gap: 12},
		Children: []core.Node{
			h.guarded(cx, h.me.stands, h.loadMe, 6, func(*core.Scope) core.Node {
				return message{icon: lucide.Boxes, title: m.NoWorkspace(), testID: "no-workspace"}
			}),
			core.Show{When: func() bool { return !h.me.get().loading }, Then: func(*core.Scope) core.Node {
				return ui.Button{Text: m.SignOut(), Variant: ui.ButtonGhost, TestID: "sign-out", Style: core.Style{AlignSelf: core.AlignCenter}, OnPress: h.a.signOut}
			}},
		},
	}}}
}

// route is a page of a tab's stack.
type route struct {
	Page string
	ID   string
}

const (
	pageBuild   = "build"
	pageLog     = "log"
	pageDevices = "devices"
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
}

func newShell(cx *core.Scope, h *home, w cloudapi.WorkspaceRef) *shell {
	s := &shell{home: h, owner: ownerOf(cx), workspace: w, mayBuild: w.Role != cloudapi.RoleViewer,
		space: newRemote[cloudapi.Workspace](cx, h.a, h.s), repos: newRemote[[]cloudapi.Repository](cx, h.a, h.s), targets: newRemote[[]cloudapi.Target](cx, h.a, h.s),
		stack: base.NewNav(cx, route{})}
	s.builds = newBuildList(cx, s)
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
	if id := h.a.target; id != "" {
		h.a.target = ""
		s.stack.Push(route{Page: pageBuild, ID: id})
	}
	return s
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
	set(s.a.tab, 0)
	s.stack.SetRoutes(route{}, route{Page: pageBuild, ID: id})
}

func (s *shell) view(cx *core.Scope) core.Node {
	m := locales.For(cx)
	tabs := []ui.ShellTab{{Text: m.Builds(), SystemIcon: "hammer", Icon: lucide.Hammer, TestID: "tab-builds", SectionTestID: "builds", Content: s.buildsTab}}
	if s.mayBuild {
		tabs = append(tabs, ui.ShellTab{Text: m.Start(), SystemIcon: "plus.circle", Icon: lucide.CirclePlus, TestID: "tab-start", SectionTestID: "start", Content: s.startTab})
	}
	tabs = append(tabs,
		ui.ShellTab{Text: m.Usage(), SystemIcon: "gauge.with.needle", Icon: lucide.Gauge, TestID: "tab-usage", SectionTestID: "usage", Content: s.usageTab},
		ui.ShellTab{Text: m.Settings(), SystemIcon: "gearshape", Icon: lucide.Settings, TestID: "tab-settings", SectionTestID: "settings", Content: s.settingsTab})
	return ui.TabShell{Label: m.Sections(), Tabs: tabs, TestID: "tabs", OnChange: func(i int) { set(s.a.tab, i) },
		Selected: func() int { return min(max(s.a.tab.Get(), 0), len(tabs)-1) },
		Widths:   []ui.TabShellWidth{{MinWidth: 600, Edge: mobile.TabBarLeading}, {MinWidth: 1000, Form: ui.TabShellSidebar}}}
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
