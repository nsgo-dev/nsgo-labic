package main

import (
	"context"
	"slices"
	"strconv"
	"time"

	"github.com/nsgo-dev/nsgo/base"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/icons/lucide"
	"github.com/nsgo-dev/nsgo/mobile"
	"github.com/nsgo-dev/nsgo/ui"

	"github.com/nsgo-dev/nsgo-labic/app/locales"
	"github.com/nsgo-dev/nsgo-labic/cloudapi"
)

const (
	pageSize = 30
	// listEvery and detailEvery are how often unfinished builds are asked for.
	listEvery   = 10 * time.Second
	detailEvery = 5 * time.Second
)

// filter is which builds the list shows.
type filter struct {
	show       string
	repository string
}

const (
	showAll     = "all"
	showMine    = "mine"
	showRunning = "running"
	showFailed  = "failed"
)

func (f filter) query() cloudapi.BuildFilter {
	q := cloudapi.BuildFilter{RepositoryID: f.repository, Mine: f.show == showMine, Limit: pageSize}
	switch f.show {
	case showRunning:
		q.Status = []cloudapi.BuildStatus{cloudapi.BuildAwaitingApproval, cloudapi.BuildQueued, cloudapi.BuildLaunching, cloudapi.BuildRunning}
	case showFailed:
		q.Status = []cloudapi.BuildStatus{cloudapi.BuildFailed, cloudapi.BuildError}
	}
	return q
}

// buildList is the builds of a workspace, newest first.
type buildList struct {
	h      *shell
	filter *core.Signal[filter]
	list   *remote[cloudapi.Page[cloudapi.Build]]
	more   *remote[cloudapi.Page[cloudapi.Build]]
}

func newBuildList(cx *core.Scope, h *shell) *buildList {
	b := &buildList{h: h, filter: core.NewSignal(cx, filter{show: showAll}),
		list: newRemote[cloudapi.Page[cloudapi.Build]](cx, h.a, h.s), more: newRemote[cloudapi.Page[cloudapi.Build]](cx, h.a, h.s)}
	b.list.merge = func(before, answer cloudapi.Page[cloudapi.Build]) cloudapi.Page[cloudapi.Build] {
		if b.filter.GetUntracked().show == showRunning {
			return answer
		}
		return mergeBuilds(before, answer)
	}
	b.list.recall(b.cacheKey())
	b.reload()
	every(cx, listEvery, func() bool {
		return h.online() && slices.ContainsFunc(b.items(), func(b cloudapi.Build) bool { return !b.Status.Ended() })
	}, b.reload)
	return b
}

func (b *buildList) cacheKey() string { return "builds/" + b.h.workspace.ID }

func (b *buildList) items() []cloudapi.Build { return b.list.get().value.Items }

// mergeBuilds puts the newest page in front of the older builds that were already loaded.
func mergeBuilds(before, answer cloudapi.Page[cloudapi.Build]) cloudapi.Page[cloudapi.Build] {
	if len(answer.Items) == 0 || answer.Next == "" {
		return answer
	}
	last := answer.Items[len(answer.Items)-1].Number
	older := slices.IndexFunc(before.Items, func(b cloudapi.Build) bool { return b.Number < last })
	if older <= 0 || before.Items[0].Number < last {
		// Nothing older was loaded, or builds between the two are missing.
		return answer
	}
	return cloudapi.Page[cloudapi.Build]{Items: slices.Concat(answer.Items, before.Items[older:]), Next: before.Next}
}

func (b *buildList) fetch(before string) func(context.Context) (cloudapi.Page[cloudapi.Build], error) {
	f := b.filter.GetUntracked()
	q := f.query()
	q.Before = before
	return func(ctx context.Context) (cloudapi.Page[cloudapi.Build], error) {
		return b.h.s.client.Builds(ctx, b.h.workspace.ID, q)
	}
}

func (b *buildList) reload() {
	f := b.filter.GetUntracked()
	b.list.load(b.fetch(""), func(p cloudapi.Page[cloudapi.Build]) {
		if f == (filter{show: showAll}) {
			p.Items = p.Items[:min(len(p.Items), pageSize)]
			b.list.save(b.cacheKey(), p)
		}
	})
}

func (b *buildList) loadMore() {
	next := b.list.now().value.Next
	if next == "" || b.more.now().loading || !b.h.online() {
		return
	}
	b.more.load(b.fetch(next), func(p cloudapi.Page[cloudapi.Build]) {
		l := b.list.now()
		if l.value.Next != next {
			return
		}
		l.value = cloudapi.Page[cloudapi.Build]{Items: slices.Concat(l.value.Items, p.Items), Next: p.Next}
		b.list.state.Set(l)
	})
}

func (b *buildList) choose(f filter) {
	b.filter.Set(f)
	b.list.reset()
	b.more.reset()
	b.reload()
}

// update shows what a page learned about a build of the list.
func (b *buildList) update(changed cloudapi.Build) {
	l := b.list.now()
	i := slices.IndexFunc(l.value.Items, func(b cloudapi.Build) bool { return b.ID == changed.ID })
	if i < 0 || l.value.Items[i].Status == changed.Status {
		return
	}
	l.value.Items = slices.Clone(l.value.Items)
	l.value.Items[i] = changed
	b.list.state.Set(l)
}

func (b *buildList) find(id string) (cloudapi.Build, bool) {
	items := b.list.now().value.Items
	if i := slices.IndexFunc(items, func(b cloudapi.Build) bool { return b.ID == id }); i >= 0 {
		return items[i], true
	}
	return cloudapi.Build{}, false
}

func (b *buildList) view(cx *core.Scope) base.NavPage {
	m := locales.For(cx)
	var scroll core.Ref
	pull := core.NewSignal(cx, false)
	cx.Effect(func() {
		if !b.list.get().loading {
			pull.Set(false)
		}
	})
	return page{title: m.Builds(), testID: "builds-page"}.with(cx, &scroll, core.List{
		Ref: &scroll, TestID: "builds-list", EstimatedSize: 66,
		Count: func() int { return len(b.items()) },
		Key:   func(i int) any { return b.items()[i].ID },
		Row:   b.row,
		StyleFunc: func() core.Style {
			return core.Style{FlexGrow: 1, Padding: core.Edges{Top: 12, Right: pad, Bottom: pad + ui.TabBarInset(cx), Left: pad}, PaddingEnv: core.EnvEdges{Right: core.EnvSafeArea, Left: core.EnvSafeArea}}
		},
		OnRefresh:  func() { pull.Set(true); mobile.PlayHaptic(cx, core.HapticSelection); b.reload(); b.h.loadSpace() },
		Refreshing: pull.Get, OnLoadMore: b.loadMore,
		Header: b.header(cx), Empty: core.Dynamic(b.empty),
		Footer: core.Show{When: func() bool { return b.more.get().loading }, Then: func(*core.Scope) core.Node {
			return core.View{Style: core.Style{AlignItems: core.AlignCenter, Padding: core.All(pad)}, Children: []core.Node{ui.Spinner{Size: 18, Label: m.Loading()}}}
		}, Else: func(*core.Scope) core.Node {
			return core.Show{When: func() bool { return b.more.get().err != nil }, Then: func(*core.Scope) core.Node {
				return ui.Button{Text: m.LoadMore(), Variant: ui.ButtonGhost, TestID: "load-more", Style: core.Style{AlignSelf: core.AlignCenter}, OnPress: b.loadMore}
			}}
		}},
	})
}

func (b *buildList) header(cx *core.Scope) core.Node {
	m := locales.For(cx)
	var chips []core.Node
	if all := core.Untracked(cx, b.h.me.get).value.Workspaces; len(all) > 1 {
		items := make([]core.Node, len(all))
		for i, w := range all {
			items[i] = ui.MenuItem{Text: w.Name, TestID: "workspace-" + w.ID, Checked: func() bool { return w.ID == b.h.workspace.ID }, OnSelect: func() { b.h.choose(w.ID) }}
		}
		chips = append(chips, ui.Menu{Label: m.WorkspaceNamed(b.h.workspace.Name), TestID: "workspace", Children: items, Trigger: ui.Button{Text: b.h.workspace.Name, Icon: lucide.ChevronsUpDown, Variant: ui.ButtonSecondary}})
	}
	chips = append(chips, core.Show{When: func() bool { return len(b.h.repos.get().value) > 1 }, Then: func(cx *core.Scope) core.Node { return b.repositoryMenu(cx) }})
	return core.View{Style: core.Style{Gap: 12, Padding: core.Edges{Bottom: 8}}, Children: []core.Node{
		core.View{Style: core.Style{Direction: core.Row, Wrap: core.Wrap, Gap: 8}, Children: chips},
		ui.Tabs[string]{Label: m.Filter(), TestID: "filter", Equal: true, Value: func() string { return b.filter.Get().show }, Options: []ui.Option[string]{
			{Value: showAll, Label: m.FilterAll(), TestID: "filter-all"}, {Value: showMine, Label: m.FilterMine(), TestID: "filter-mine"},
			{Value: showRunning, Label: m.FilterRunning(), TestID: "filter-running"}, {Value: showFailed, Label: m.FilterFailed(), TestID: "filter-failed"},
		}, OnChange: func(show string) { b.choose(filter{show: show, repository: b.filter.GetUntracked().repository}) }},
		core.Show{When: func() bool { return b.h.space.get().value.Suspended != "" }, Then: func(*core.Scope) core.Node {
			return notice{icon: lucide.CircleAlert, color: core.ColorDanger, testID: "suspended", text: m.ErrorSuspended}
		}},
		b.h.stale(cx, b.list.stands, b.reload),
	}}
}

func (b *buildList) repositoryMenu(cx *core.Scope) core.Node {
	m := locales.For(cx)
	pick := func(id string) { b.choose(filter{show: b.filter.GetUntracked().show, repository: id}) }
	items := []core.Node{ui.MenuItem{Text: m.AllRepositories(), TestID: "repository-all", Checked: func() bool { return b.filter.Get().repository == "" }, OnSelect: func() { pick("") }}}
	for _, r := range b.h.repos.get().value {
		items = append(items, ui.MenuItem{Text: repositoryName(r.FullName), TestID: "repository-" + r.ID, Checked: func() bool { return b.filter.Get().repository == r.ID }, OnSelect: func() { pick(r.ID) }})
	}
	name := func() string {
		for _, r := range b.h.repos.get().value {
			if r.ID == b.filter.Get().repository {
				return repositoryName(r.FullName)
			}
		}
		return m.AllRepositories()
	}
	return ui.Menu{LabelFunc: func() string { return m.RepositoryNamed(name()) }, TestID: "repository", Children: items, MaxHeight: 420, Trigger: ui.Button{TextFunc: name, Icon: lucide.ListFilter, Variant: ui.ButtonSecondary}}
}

// empty is the list without rows: still loading, not loaded, or with nothing to list.
func (b *buildList) empty(cx *core.Scope) core.Node {
	m := locales.For(cx)
	l := b.list.get()
	switch {
	case !l.known && l.err != nil && !l.loading:
		return b.h.failure(cx, l.err, b.reload)
	case !l.known:
		return core.View{Label: m.Loading(), Children: []core.Node{skeleton(7)}}
	case b.filter.Get() != filter{show: showAll}:
		return message{icon: lucide.ListFilter, title: m.NothingFiltered(), testID: "empty-filter",
			action: ui.Button{Text: m.ShowAll(), Variant: ui.ButtonSecondary, TestID: "show-all", OnPress: func() { b.choose(filter{show: showAll}) }}}
	}
	if r := b.h.repos.get(); r.known && len(r.value) == 0 {
		e := message{icon: lucide.GitBranch, title: m.NoRepository(), body: m.NoRepositoryBody(), testID: "no-repository"}
		if !b.h.s.demo {
			e.action = ui.Button{Text: m.OpenWeb(), Icon: lucide.ExternalLink, Variant: ui.ButtonSecondary, TestID: "open-web", OnPress: func() { b.h.browse("/builds") }}
		}
		return e
	}
	e := message{icon: lucide.Hammer, title: m.NoBuilds(), testID: "no-builds"}
	if b.h.mayBuild {
		e.action = ui.Button{Text: m.StartFirst(), TestID: "start-first", OnPress: func() { set(b.h.a.tab, 1) }}
	}
	return e
}

func (b *buildList) row(cx *core.Scope, r core.ListRow) core.Node {
	m, colors := locales.For(cx), ui.ColorsOf(cx)
	item := func() cloudapi.Build {
		if items, i := b.items(), r.Index(); i >= 0 && i < len(items) {
			return items[i]
		}
		return cloudapi.Build{}
	}
	look := func() statusLook { return lookOf(m, item().Status) }
	return base.Button{
		TestID: "build-row", OnPress: func(core.PressEvent) { b.h.stack.Push(route{Page: pageBuild, ID: core.Untracked(cx, item).ID}) },
		LabelFunc: func() string {
			v := item()
			return m.BuildLabel(repositoryName(v.Repository), targetName(v.Target), look().word, ago(cx, b.h.clock.Get(), v.CreatedAt))
		},
		Style:     core.Style{Direction: core.Row, Gap: 12, Padding: core.Symmetric(11, 0), Borders: core.Edges{Bottom: 1}, Active: &core.Style{Opacity: core.Alpha(0.55)}, FocusVisible: ui.FocusRing(2)},
		StyleFunc: func() core.Style { return core.Style{BorderColor: colors.Line()} },
		Children: []core.Node{
			core.Icon{SVGFunc: func() *core.SVG { return look().icon() }, Style: core.Style{Width: core.Pt(20), Height: core.Pt(20), FlexShrink: core.NoShrink, Margin: core.Edges{Top: 1}},
				StyleFunc: func() core.Style { return core.Style{Color: look().color} }},
			core.VStack(core.Style{Gap: 2, FlexGrow: 1, FlexShrink: core.Shrink(1), MinWidth: core.Pt(0)},
				core.HStack(core.Style{Gap: 8, AlignItems: core.AlignBaseline},
					core.Text{ContentFunc: func() string { return repositoryName(item().Repository) }, MaxLines: 1, Style: rowTitle.Merge(core.Style{FlexShrink: core.Shrink(1), MinWidth: core.Pt(0)})},
					core.Text{ContentFunc: func() string { return targetName(item().Target) }, MaxLines: 1, Style: rowSub.Merge(core.Style{FlexGrow: 1, FlexShrink: core.Shrink(1), MinWidth: core.Pt(0)})},
					core.Text{ContentFunc: func() string { return ago(cx, b.h.clock.Get(), item().CreatedAt) }, MaxLines: 1, Style: rowSub.Merge(core.Style{FlexShrink: core.NoShrink})}),
				core.Text{MaxLines: 1, Style: rowSub, SpansFunc: func() []core.Span {
					v := item()
					return []core.Span{{Content: look().word, Style: core.Style{Color: look().color, FontWeight: ui.Medium}}, {Content: " · #" + strconv.FormatInt(v.Number, 10) + " · " + v.Ref + " · " + v.CreatedBy}}
				}}),
		},
	}
}

// targetName is how people call a target.
func targetName(id string) string {
	if name, ok := targetNames[id]; ok {
		return name
	}
	return id
}

var targetNames = map[string]string{
	"linux_x64": "Linux x64", "linux_arm64": "Linux ARM64", "windows_x64": "Windows x64", "windows_arm64": "Windows ARM64", "android_arm64": "Android", "web": "Web",
	"macos_universal": "macOS", "macos_arm64": "macOS ARM64", "macos_x64": "macOS x64", "ios": "iOS", "tvos": "tvOS", "watchos": "watchOS",
}

// browse opens a page of the server in the browser.
func (h *home) browse(path string) { h.cx.OpenURL(h.s.Server+path, nil) }
