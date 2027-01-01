package main

import (
	"context"
	"slices"
	"strconv"
	"time"

	"github.com/nsgo-dev/nsgo/base"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/i18n"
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

// grouped reports whether the list has titles for the days.
func (f filter) grouped() bool { return f.show == showAll || f.show == showMine }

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
	unfinished := func() bool {
		return slices.ContainsFunc(b.items(), func(b cloudapi.Build) bool { return !b.Status.Ended() })
	}
	every(cx, listEvery, func() bool { return h.online() && unfinished() }, b.reload)
	every(cx, time.Second, func() bool { return h.on(route{}) && unfinished() }, h.tickSecond)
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
	if i < 0 || (l.value.Items[i].Status == changed.Status && l.value.Items[i].Publication == changed.Publication && l.value.Items[i].Review == changed.Review) {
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

// buildGroup is builds that stand together in the list. Only the groups of a grouped list have a title.
type buildGroup struct {
	title  string
	builds []cloudapi.Build
}

// groupsOf puts builds into groups. Grouped, what has not ended comes first, and the rest is by the day it was created where now is.
func groupsOf(m locales.Messages, lang string, builds []cloudapi.Build, now time.Time, grouped bool) []buildGroup {
	if len(builds) == 0 {
		return nil
	}
	if !grouped {
		return []buildGroup{{builds: builds}}
	}
	var active, days []buildGroup
	for _, b := range builds {
		if !b.Status.Ended() {
			if active == nil {
				active = []buildGroup{{title: m.Active()}}
			}
			active[0].builds = append(active[0].builds, b)
			continue
		}
		at := b.CreatedAt.In(now.Location())
		if at.After(now) {
			// A server's clock ahead of the device's makes no day after today.
			at = now
		}
		title := dayName(m, lang, at, now)
		i := slices.IndexFunc(days, func(g buildGroup) bool { return g.title == title })
		if i < 0 {
			i, days = len(days), append(days, buildGroup{title: title})
		}
		days[i].builds = append(days[i].builds, b)
	}
	return append(active, days...)
}

// sameDay reports whether two times of one place are on the same day.
func sameDay(a, b time.Time) bool { return a.Year() == b.Year() && a.YearDay() == b.YearDay() }

func dayName(m locales.Messages, lang string, at, now time.Time) string {
	switch {
	case sameDay(at, now):
		return m.Today()
	case sameDay(at, now.AddDate(0, 0, -1)):
		return m.Yesterday()
	case at.Year() == now.Year():
		return i18n.FormatDate(lang, at, i18n.DateOptions{Skeleton: "MMMd"})
	}
	return i18n.FormatDate(lang, at, i18n.DateOptions{Skeleton: "yMMMd"})
}

func (b *buildList) view(cx *core.Scope) base.NavPage {
	m := locales.For(cx)
	pull := core.NewSignal(cx, false)
	cx.Effect(func() {
		if !b.list.get().loading {
			pull.Set(false)
		}
	})
	// The days change at midnight, and not with every tick of the clock.
	today := core.NewMemoFunc(cx, b.h.clock.Get, sameDay)
	groups := core.NewMemoFunc(cx, func() []buildGroup {
		return groupsOf(m, cx.Env().Locale(), b.items(), today.Get(), b.filter.Get().grouped())
	}, nil)
	shown := page{title: m.Builds(), testID: "builds-page", leading: b.h.workspaceMenu(cx, "workspace"), loadingMore: func() bool { return b.more.get().loading }, more: func() {
		if b.more.now().err == nil {
			b.loadMore()
		}
	}}
	repos := core.NewMemoFunc(cx, func() []cloudapi.Repository { return b.h.repos.get().value }, func(a, b []cloudapi.Repository) bool {
		return slices.EqualFunc(a, b, func(x, y cloudapi.Repository) bool { return x.ID == y.ID && x.FullName == y.FullName })
	})
	// Whoever filters by a repository can always take the filter away.
	filters := func() bool { return len(repos.Get()) > 1 || b.filter.Get().repository != "" }
	starts := func() bool { return b.h.mayBuild && len(b.h.repos.get().value) > 0 }
	shown.trailing = []core.Node{
		core.Dynamic(func(cx *core.Scope) core.Node {
			if !filters() {
				return nil
			}
			return b.repositoryMenu(cx, repos.Get())
		}),
		core.Show{When: starts, Then: func(cx *core.Scope) core.Node {
			return ui.IconButton{Icon: lucide.Plus, Label: m.Start(), TestID: "new-build", Tint: func() core.Color { return core.ColorAccent }, OnPress: b.h.form.open}
		}},
	}
	shown.symbols = func() []core.HeaderSymbol {
		var out []core.HeaderSymbol
		if filters() {
			name := "line.3.horizontal.decrease.circle"
			if b.filter.Get().repository != "" {
				name += ".fill"
			}
			out = append(out, core.HeaderSymbol{Name: name, Label: m.RepositoryNamed(b.repositoryName())})
		}
		if starts() {
			out = append(out, core.HeaderSymbol{Name: "plus", Label: m.Start()})
		}
		return out
	}
	return shown.scrolling(cx, func() { pull.Set(true); mobile.PlayHaptic(cx, core.HapticSelection); b.reload(); b.h.loadSpace() }, pull.Get,
		core.Show{When: func() bool { return !b.noRepository() || len(b.items()) > 0 }, Then: func(*core.Scope) core.Node {
			return ui.Tabs[string]{Label: m.Filter(), TestID: "filter", Equal: true, Value: func() string { return b.filter.Get().show }, Options: []ui.Option[string]{
				{Value: showAll, Label: m.FilterAll(), TestID: "filter-all"}, {Value: showMine, Label: m.FilterMine(), TestID: "filter-mine"},
				{Value: showRunning, Label: m.FilterRunning(), TestID: "filter-running"}, {Value: showFailed, Label: m.FilterFailed(), TestID: "filter-failed"},
			}, OnChange: func(show string) { b.choose(filter{show: show, repository: b.filter.GetUntracked().repository}) }}
		}},
		core.Show{When: func() bool { return b.filter.Get().repository != "" }, Then: func(cx *core.Scope) core.Node {
			return group(cx, ui.FormRow{TitleFunc: b.repositoryName, Symbol: "line.3.horizontal.decrease.circle.fill", Icon: lucide.ListFilter, IconVariant: ui.FormRowIconPlain, IconColor: core.ColorAccent,
				Control: ui.Button{Text: m.ClearFilter(), Variant: ui.ButtonTinted, TestID: "clear-repository", OnPress: func() { b.pick("") }}})
		}},
		core.Show{When: func() bool { return b.h.space.get().value.Suspended != "" }, Then: func(*core.Scope) core.Node {
			return trouble("suspended", m.ErrorSuspended)
		}},
		b.h.stale(cx, b.list.stands, b.reload),
		core.Each(groups.Get, func(g buildGroup) string { return g.title }, func(cx *core.Scope, g func() buildGroup, _ func() int) core.Node {
			section := group(cx, core.Each(func() []cloudapi.Build { return g().builds }, func(v cloudapi.Build) string { return v.ID }, func(cx *core.Scope, build func() cloudapi.Build, _ func() int) core.Node { return b.row(cx, build) }))
			section.TitleFunc, section.TestID = func() string { return g().title }, "builds-group"
			return section
		}),
		core.Show{When: func() bool { return len(b.items()) == 0 }, Then: func(*core.Scope) core.Node { return core.Dynamic(b.empty) }},
		core.Show{When: func() bool { return b.more.get().err != nil && !b.more.get().loading }, Then: func(cx *core.Scope) core.Node {
			return group(cx, ui.FormRow{Title: m.LoadMore(), Variant: ui.FormRowAccent, TestID: "load-more", OnPress: b.loadMore})
		}},
	)
}

// noRepository reports whether the workspace is known to have nothing to build.
func (b *buildList) noRepository() bool {
	r := b.h.repos.get()
	return r.known && len(r.value) == 0
}

// repositoryName is the chosen repository's, or says that all show.
func (b *buildList) repositoryName() string {
	for _, r := range b.h.repos.get().value {
		if r.ID == b.filter.Get().repository {
			return repositoryName(r.FullName)
		}
	}
	return locales.For(b.h.cx).AllRepositories()
}

func (b *buildList) pick(repository string) {
	b.choose(filter{show: b.filter.GetUntracked().show, repository: repository})
}

func (b *buildList) repositoryMenu(cx *core.Scope, repos []cloudapi.Repository) core.Node {
	m := locales.For(cx)
	items := []core.Node{ui.MenuItem{Text: m.AllRepositories(), TestID: "repository-all", Checked: func() bool { return b.filter.Get().repository == "" }, OnSelect: func() { b.pick("") }}}
	for _, r := range repos {
		items = append(items, ui.MenuItem{Text: repositoryName(r.FullName), TestID: "repository-" + r.ID, Checked: func() bool { return b.filter.Get().repository == r.ID }, OnSelect: func() { b.pick(r.ID) }})
	}
	return ui.Menu{LabelFunc: func() string { return m.RepositoryNamed(b.repositoryName()) }, TestID: "repository", Children: items, MaxHeight: 420,
		Trigger: ui.Button{Icon: lucide.ListFilter, Label: m.Repository(), Variant: ui.ButtonGhost, Tint: func() core.Color {
			if b.filter.Get().repository != "" {
				return core.ColorAccent
			}
			return core.ColorText
		}}}
}

// empty is the list without rows: still loading, not loaded, or with nothing to list.
func (b *buildList) empty(cx *core.Scope) core.Node {
	m := locales.For(cx)
	l := b.list.get()
	// The filter stands above.
	room := pageRoom(cx, 48)
	switch {
	case !l.known && l.err != nil && !l.loading:
		return b.h.failure(cx, l.err, b.reload)
	case !l.known:
		return loading(cx, room)
	case b.filter.Get() != filter{show: showAll}:
		return message{symbol: "line.3.horizontal.decrease.circle", icon: lucide.ListFilter, title: m.NothingFiltered(), testID: "empty-filter", room: room,
			action: ui.Button{Text: m.ShowAll(), Variant: ui.ButtonTinted, TestID: "show-all", OnPress: func() { b.choose(filter{show: showAll}) }}}
	}
	if b.noRepository() {
		return b.h.noRepositories(cx)
	}
	e := message{symbol: "hammer", icon: lucide.Hammer, title: m.NoBuilds(), testID: "no-builds", room: room}
	if b.h.mayBuild {
		e.action = ui.Button{Text: m.StartFirst(), Variant: ui.ButtonTinted, TestID: "start-first", OnPress: b.h.form.open}
	}
	return e
}

func (s *shell) noRepositories(cx *core.Scope) core.Node {
	m := locales.For(cx)
	room := pageRoom(cx, 48)
	e := message{symbol: "folder.badge.plus", icon: lucide.FolderPlus, title: m.NoRepository(), body: m.NoRepositoryBody(), testID: "no-repository", room: room}
	if !s.s.demo {
		e.action = ui.Button{Text: m.OpenWeb(), Variant: ui.ButtonTinted, TestID: "open-web", OnPress: func() { s.browse("/builds") }}
	}
	return e
}

// when is the time at the end of a row: how long a build runs or waits, and when it was created once it ended. Without the titles of the days it says the day of an older one.
func (b *buildList) when(cx *core.Scope, v cloudapi.Build) string {
	now := b.h.clock.Get()
	switch at := v.CreatedAt.In(now.Location()); {
	case !v.Status.Ended():
		return lasted(b.h.second.Get().Sub(underWaySince(v)))
	case at.After(now) || sameDay(at, now):
		return since(cx, now, at)
	case !b.filter.Get().grouped():
		return dayName(locales.For(cx), cx.Env().Locale(), at, now)
	default:
		return i18n.FormatDate(cx.Env().Locale(), at, i18n.DateOptions{Time: i18n.ShortStyle})
	}
}

// underWaySince is when an unfinished build started, or began to wait.
func underWaySince(b cloudapi.Build) time.Time {
	if b.StartedAt != nil {
		return *b.StartedAt
	}
	return b.CreatedAt
}

func (b *buildList) row(cx *core.Scope, build func() cloudapi.Build) core.Node {
	m := locales.For(cx)
	id, repository := core.Untracked(cx, build).ID, core.Untracked(cx, build).Repository
	name := func() string {
		return repositoryName(build().Repository) + " #" + strconv.FormatInt(build().Number, 10)
	}
	row := stateRow(func() statusLook { return lookOf(m, build().Status) })
	row.TestID, row.OnPress = "build-row", func() { b.h.stack.Push(route{Page: pageBuild, ID: id}) }
	row.TitleFunc, row.Value, row.ValueStyle.FontVariant = name, func() string { return b.when(cx, build()) }, core.FontTabularNums
	// The branch is last and gives way when it is long.
	row.DetailMaxLines = 2
	if core.Untracked(cx, cx.Env().FontScale) > 1.3 {
		row.DetailMaxLines = 5
	}
	row.DetailFunc = func() string {
		v := build()
		return facts(lookOf(m, v.Status).word, targetName(v.Target), v.Ref)
	}
	row.LabelFunc = func() string {
		v := build()
		return m.BuildLabel(name(), targetName(v.Target), v.Ref, lookOf(m, v.Status).word, since(cx, b.h.clock.Get(), v.CreatedAt), v.CreatedBy)
	}
	if !onIOS(cx) {
		// NSGo's own rows are as small as a desktop's.
		row.TitleStyle, row.DetailStyle = core.Style{FontSize: 16, LineHeight: 21}, rowSub
	}
	// The menu belongs to the row, so another one takes a new row.
	only := core.NewMemo(cx, func() string { return b.onlyRepository(repository) })
	return core.Dynamic(func(*core.Scope) core.Node {
		row := row
		row.Menu = []core.Node{ui.MenuItem{Text: m.Log(), Icon: lucide.ScrollText, Symbol: "text.alignleft", OnSelect: func() {
			b.h.stack.SetRoutes(route{}, route{Page: pageBuild, ID: id}, route{Page: pageLog, ID: id})
		}}}
		if !b.h.s.demo {
			row.Menu = append(row.Menu, ui.MenuItem{Text: m.ShareLink(), Icon: lucide.Share, Symbol: "square.and.arrow.up", OnSelect: func() { b.h.share(id) }})
		}
		if chosen := only.Get(); chosen != "" {
			row.Menu = append(row.Menu, ui.MenuItem{Text: m.OnlyRepository(repositoryName(repository)), Icon: lucide.ListFilter, Symbol: "line.3.horizontal.decrease.circle", OnSelect: func() { b.pick(chosen) }})
		}
		return row
	})
}

// onlyRepository is the id of a repository that the list can be narrowed to, or empty where that changes nothing.
func (b *buildList) onlyRepository(name string) string {
	repos := b.h.repos.get().value
	if len(repos) > 1 && b.filter.Get().repository == "" {
		for _, r := range repos {
			if r.FullName == name {
				return r.ID
			}
		}
	}
	return ""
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
