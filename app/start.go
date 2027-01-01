package main

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/nsgo-dev/nsgo/base"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/icons/lucide"
	"github.com/nsgo-dev/nsgo/mobile"
	"github.com/nsgo-dev/nsgo/ui"

	"github.com/nsgo-dev/nsgo-labic/app/locales"
	"github.com/nsgo-dev/nsgo-labic/cloudapi"
)

// startForm asks for what to build. It remembers the last choices of the workspace.
type startForm struct {
	owner
	h     *shell
	stack *base.Nav[route]
	// choice is what the form says now.
	choice *core.Signal[cloudapi.StartBuild]
	busy   *core.Signal[bool]
	// failed is why the last build did not start.
	failed *core.Signal[error]
	// sent and key are the last request whose outcome is not known. Sending the same again cannot start a second build.
	sent cloudapi.StartBuild
	key  string
	// repository and branch are the last one that the form settled on, with its default branch.
	repository, branch string
}

// newStartForm is made once for a workspace, so a request outlives the sheet it started from.
func newStartForm(cx *core.Scope, s *shell) *startForm {
	f := &startForm{owner: ownerOf(cx), h: s, stack: base.NewNav(cx, route{}), choice: core.NewSignal(cx, cloudapi.StartBuild{}), busy: core.NewSignal(cx, false),
		failed: core.NewSignalFunc[error](cx, nil, func(_, _ error) bool { return false })}
	s.whenOnline(cx, func() {
		if s.starting.GetUntracked() {
			s.loadTargets()
		}
	})
	cx.Effect(f.settle)
	return f
}

// open shows the form with the last choices of the workspace, or with those of a build that may have started, which the next press asks for again.
func (f *startForm) open() {
	f.openFor(f.h.builds.filter.GetUntracked().repository)
}

func (f *startForm) openFor(repo string) {
	f.openDraft(repo, "")
}

func (f *startForm) openDraft(repo, storeTarget string) {
	if !f.busy.GetUntracked() && !cloudapi.Unknown(f.failed.GetUntracked()) {
		var last cloudapi.StartBuild
		if text := core.Untracked(f.cx, func() string { text, _ := f.cx.Storage().GetItem(f.memory()); return text }); text != "" && json.Unmarshal([]byte(text), &last) != nil {
			last = cloudapi.StartBuild{}
		}
		// A different repository has its own default branch and app directory.
		if repo != "" && repo != last.RepositoryID {
			last.RepositoryID, last.Ref, last.AppDir = repo, "", ""
		}
		if storeTarget != "" {
			last.Target, last.Channel, last.Pool = storeTarget, cloudapi.ChannelStore, ""
		}
		f.repository, f.branch = "", ""
		f.failed.Set(nil)
		f.choice.Set(last)
	}
	f.stack.SetRoutes(route{})
	f.h.loadTargets()
	f.h.starting.Set(true)
}

func (f *startForm) close() { f.h.starting.Set(false) }

// sheet is the form over the page where the user was. Closing it while a build starts does not stop the request, which the list then shows.
func (f *startForm) sheet(cx *core.Scope) core.Node {
	return base.Dialog{Open: f.h.starting.Get, OnOpenChange: func(open bool, _ base.Reason) { f.h.starting.Set(open) }, NoAutoFocus: true, Presentation: core.ModalPageSheet, Label: locales.For(cx).Start(), TestID: "start-sheet",
		PopupStyle: core.Style{FlexGrow: 1, AlignSelf: core.AlignStretch, Background: colorSheet}, Children: []core.Node{core.Func(func(cx *core.Scope) core.Node {
			onSheet.Provide(cx, true)
			return f.stack.Stack(core.Style{FlexGrow: 1}, func(cx *core.Scope, r route, _ func() int) base.NavPage {
				if r.Page == pageRepository {
					return f.repositories(cx)
				}
				return f.view(cx)
			})
		})}}
}

func (f *startForm) memory() string { return cachePrefix + "start/" + f.h.workspace.ID }

// settle keeps the choices among what the workspace offers now.
func (f *startForm) settle() {
	repos, targets, c := f.h.repos.get(), f.h.targets.get(), f.choice.Get()
	if repos.known && len(repos.value) > 0 {
		repository := repos.value[max(slices.IndexFunc(repos.value, func(r cloudapi.Repository) bool { return r.ID == c.RepositoryID }), 0)]
		c.RepositoryID = repository.ID
		// Only another repository changes the branch, and never one that the user typed: this runs for every letter.
		if branch := cmp.Or(repository.DefaultBranch, "main"); repository.ID != f.repository || branch != f.branch {
			if c.Ref == "" || c.Ref == f.branch {
				c.Ref = branch
			}
			f.repository, f.branch = repository.ID, branch
		}
	}
	if targets.known && len(targets.value) > 0 {
		target := targets.value[max(slices.IndexFunc(targets.value, func(t cloudapi.Target) bool { return t.ID == c.Target }), 0)]
		if c.Target = target.ID; !target.Store {
			c.Channel = ""
		}
		if !slices.Contains(target.Pools, cloudapi.PoolPlatform) {
			c.Pool = cloudapi.PoolSelf
		} else if !slices.Contains(target.Pools, cloudapi.PoolSelf) {
			c.Pool = ""
		}
	}
	f.choice.Set(c)
}

func (f *startForm) change(edit func(*cloudapi.StartBuild)) {
	c := f.choice.GetUntracked()
	previous := c.Target
	edit(&c)
	if previous != c.Target {
		c.Pool = ""
	}
	f.choice.Set(c)
	f.failed.Set(nil)
}

func (f *startForm) view(cx *core.Scope) base.NavPage {
	m := locales.For(cx)
	reload := func() { f.h.loadRepos(); f.h.loadTargets(); f.h.loadSpace() }
	// The form needs both lists, so the page stands as the worse of the two.
	stands := func() state {
		repos, targets := f.h.repos.stands(), f.h.targets.stands()
		if targets.known && (!repos.known || repos.err != nil) {
			return repos
		}
		return targets
	}
	p := page{title: m.Start(), testID: "start-page", inline: true,
		leading: []core.Node{ui.Button{Text: m.Cancel(), Variant: ui.ButtonTinted, TestID: "start-cancel", OnPress: f.close}}}
	return p.scrolling(cx, nil, nil, f.h.guarded(cx, stands, reload, func(cx *core.Scope) core.Node {
		return core.Show{When: func() bool { return len(f.h.repos.get().value) > 0 }, Then: f.fields, Else: func(cx *core.Scope) core.Node {
			e := message{symbol: "folder.badge.plus", icon: lucide.FolderPlus, title: m.NoRepository(), body: m.NoRepositoryBody(), testID: "start-no-repository", room: pageRoom(cx, 0)}
			if !f.h.s.demo {
				e.action = ui.Button{Text: m.OpenWeb(), Variant: ui.ButtonTinted, OnPress: func() { f.h.browse("/builds") }}
			}
			return e
		}}
	}))
}

// problem says why the last build did not start.
func (f *startForm) problem(m locales.Messages) string {
	err := f.failed.Get()
	switch {
	case err == nil:
		return ""
	case cloudapi.Unknown(err):
		return sentences(describe(m, err), m.SafeToRepeat())
	}
	return describe(m, err)
}

// last is the end of the form: what starts the build, and why it did not start.
func (f *startForm) last(cx *core.Scope) core.Node {
	m := locales.For(cx)
	suspended := func() bool { return f.h.space.get().value.Suspended != "" }
	return core.Group{
		core.Show{When: suspended, Then: func(*core.Scope) core.Node { return trouble("start-suspended", m.ErrorSuspended) }},
		core.Show{When: func() bool { return f.failed.Get() != nil }, Then: func(*core.Scope) core.Node {
			return trouble("start-problem", func() string { return f.problem(m) })
		}},
		group(cx, ui.FormRow{Title: m.StartBuild(), Variant: ui.FormRowAccent, TestID: "start-build", OnPress: f.submit, Control: core.Show{When: f.busy.Get, Then: func(*core.Scope) core.Node { return busySign("") }}, Disabled: func() bool {
			c := f.choice.Get()
			return f.busy.Get() || !f.h.online() || suspended() || c.RepositoryID == "" || c.Target == "" || len(f.h.targets.get().value) == 0 || strings.TrimSpace(c.Ref) == ""
		}}),
	}
}

func (f *startForm) fields(cx *core.Scope) core.Node {
	m := locales.For(cx)
	target := func() cloudapi.Target {
		for _, t := range f.h.targets.get().value {
			if t.ID == f.choice.Get().Target {
				return t
			}
		}
		return cloudapi.Target{}
	}
	// invalid reports whether the server refused a field.
	invalid := func(field string, codes ...cloudapi.Code) func() bool {
		return func() bool {
			err := f.failed.Get()
			refused, ok := err.(*cloudapi.Error)
			return ok && (refused.Field == field || slices.Contains(codes, refused.Code))
		}
	}
	// The fields' text looks like the menu's value above them, and the folder's placeholder is what counts while it is empty.
	quiet := core.Style{Color: core.ColorTextMuted, PlaceholderColor: core.ColorTextMuted}
	return core.Group{
		group(cx,
			core.Show{When: func() bool { return len(f.h.repos.get().value) <= menuRows }, Then: func(cx *core.Scope) core.Node {
				return ui.FormRow{Title: m.Repository(), Control: ui.Select[string]{Label: m.Repository(), TestID: "start-repository", Style: core.Style{MaxWidth: core.Pt(230)}, Disabled: f.busy.Get,
					Invalid: invalid("repository_id", cloudapi.CodeGitHubUnconfirmed), Value: func() string { return f.choice.Get().RepositoryID }, OnChange: f.pick,
					OptionsFunc: func() []ui.Option[string] {
						return options(f.h.repos.get().value, func(r cloudapi.Repository) (string, string) { return r.ID, r.FullName })
					}}}
			}, Else: func(cx *core.Scope) core.Node {
				name := func() string {
					for _, r := range f.h.repos.get().value {
						if r.ID == f.choice.Get().RepositoryID {
							return r.FullName
						}
					}
					return ""
				}
				return ui.FormRow{Title: m.Repository(), TestID: "start-repository", Disabled: f.busy.Get, OnPress: func() { f.stack.Push(route{Page: pageRepository}) }, Value: name, LabelFunc: func() string { return m.RepositoryNamed(name()) }}
			}},
			ui.FormField{Title: m.Ref(), Input: base.Input{TestID: "start-ref", Placeholder: "main", Style: quiet, Disabled: f.busy.Get, Invalid: invalid("ref", cloudapi.CodeRefNotFound), AutoCapitalize: core.AutoCapitalizeNone, NoAutoCorrect: true,
				ReturnKeyType: core.ReturnKeyDone, MaxLength: 250, Value: func() string { return f.choice.Get().Ref }, OnChange: func(text string) { f.change(func(c *cloudapi.StartBuild) { c.Ref = text }) }}},
			ui.FormField{Title: m.AppFolder(), Input: base.Input{TestID: "start-folder", Placeholder: m.AppFolderRoot(), Style: quiet, Disabled: f.busy.Get, Invalid: invalid("app_dir"), AutoCapitalize: core.AutoCapitalizeNone, NoAutoCorrect: true,
				ReturnKeyType: core.ReturnKeyDone, MaxLength: 200, Value: func() string { return f.choice.Get().AppDir }, OnChange: func(text string) { f.change(func(c *cloudapi.StartBuild) { c.AppDir = text }) }}},
		),
		core.Show{When: func() bool { return len(f.h.targets.get().value) > 0 }, Then: func(cx *core.Scope) core.Node {
			return f.targets(cx)
		}, Else: f.noMachine},
		core.Show{When: func() bool { return slices.Contains(target().Pools, cloudapi.PoolSelf) }, Then: func(cx *core.Scope) core.Node {
			return group(cx, core.Show{When: func() bool { return slices.Contains(target().Pools, cloudapi.PoolPlatform) }, Then: func(*core.Scope) core.Node {
				return ui.FormRow{Title: m.RunsOn(), Control: ui.Select[cloudapi.Pool]{Label: m.RunsOn(), TestID: "start-pool", Disabled: f.busy.Get,
					Value: func() cloudapi.Pool { return f.choice.Get().Pool }, OnChange: func(pool cloudapi.Pool) { f.change(func(c *cloudapi.StartBuild) { c.Pool = pool }) },
					Options: []ui.Option[cloudapi.Pool]{{Value: "", Label: "NSGo Cloud"}, {Value: cloudapi.PoolSelf, Label: m.YourHosts()}}}}
			}, Else: func(*core.Scope) core.Node {
				return ui.FormRow{Title: m.RunsOn(), Value: m.YourHosts}
			}})
		}},
		core.Show{When: func() bool { return target().Store }, Then: func(cx *core.Scope) core.Node {
			channel := func(c *cloudapi.StartBuild) *string { return &c.Channel }
			section := group(cx, f.option("start-direct", m.ForDevices(), channel, ""), f.option("start-store", m.ForStore(), channel, cloudapi.ChannelStore))
			section.Title, section.TestID = m.PackagesFor(), "start-channel"
			return section
		}},
		f.last(cx),
	}
}

// Keep a short list visible. A long list uses the system picker so the package and the submit action stay in reach.
func (f *startForm) targets(cx *core.Scope) core.Node {
	m := locales.For(cx)
	return core.Show{When: func() bool { return len(f.h.targets.get().value) > 4 }, Then: func(cx *core.Scope) core.Node {
		return group(cx, ui.FormRow{Title: m.Target(), Control: ui.Select[string]{Label: m.Target(), TestID: "start-platform", Disabled: f.busy.Get,
			Value:    func() string { return f.choice.Get().Target },
			OnChange: func(id string) { f.change(func(c *cloudapi.StartBuild) { c.Target = id }) },
			OptionsFunc: func() []ui.Option[string] {
				var choices []ui.Option[string]
				for _, target := range f.h.targets.get().value {
					choices = append(choices, ui.Option[string]{Value: target.ID, Label: targetName(target.ID), TestID: "target-" + target.ID})
				}
				return choices
			}}})
	}, Else: f.targetRows}
}

func (f *startForm) targetRows(cx *core.Scope) core.Node {
	m := locales.For(cx)
	ids := core.NewMemoFunc(cx, func() []string {
		all := f.h.targets.get().value
		out := make([]string, len(all))
		for i, t := range all {
			out[i] = t.ID
		}
		return out
	}, slices.Equal[[]string])
	section := group(cx, core.Each(ids.Get, func(id string) string { return id }, func(cx *core.Scope, of func() string, _ func() int) core.Node {
		id := core.Untracked(cx, of)
		row := f.option("target-"+id, targetName(id), func(c *cloudapi.StartBuild) *string { return &c.Target }, id)
		row.Symbol, row.Icon = platformOf(id)
		row.IconVariant, row.IconColor = ui.FormRowIconPlain, core.ColorText
		return row
	}))
	section.Title, section.TestID = m.Target(), "start-target"
	return section
}

// option is a row that chooses value for a field of the form.
func (f *startForm) option(testID, title string, field func(*cloudapi.StartBuild) *string, value string) ui.FormRow {
	return ui.FormRow{Title: title, TestID: testID, Role: core.RoleRadio, Accessory: ui.FormRowAccessoryCheck, Disabled: f.busy.Get,
		Checked: func() bool { c := f.choice.Get(); return *field(&c) == value },
		OnPress: func() { f.change(func(c *cloudapi.StartBuild) { *field(c) = value }) }}
}

// noMachine stands in the place of the targets while nothing can build.
func (f *startForm) noMachine(cx *core.Scope) core.Node {
	m := locales.For(cx)
	rows := []core.Node{ui.FormRow{Icon: lucide.MonitorX, Symbol: "desktopcomputer.trianglebadge.exclamationmark", IconColor: core.ColorWarning, IconVariant: ui.FormRowIconPlain, Title: m.NoMachine(), Detail: m.NoMachineBody()}}
	if !f.h.s.demo {
		rows = append(rows, ui.FormRow{Title: m.OpenWeb(), Accessory: ui.FormRowAccessoryExternal, TestID: "start-open-web", OnPress: func() { f.h.browse("/") }})
	}
	section := group(cx, rows...)
	section.Title, section.TestID = m.Target(), "start-no-targets"
	return section
}

// menuRows is how many repositories a menu lists. More have a page with a search field.
const menuRows = 8

func (f *startForm) pick(id string) { f.change(func(c *cloudapi.StartBuild) { c.RepositoryID = id }) }

// repositories is the page that chooses among many.
func (f *startForm) repositories(cx *core.Scope) base.NavPage {
	m := locales.For(cx)
	back := func() { f.stack.Pop(1) }
	query := core.NewSignal(cx, "")
	return page{title: m.Repository(), testID: "repository-page", back: back, search: &core.HeaderSearch{Placeholder: m.Find(), TextFunc: query.Get, OnChange: query.Set, TestID: "repository-search"}}.scrolling(cx, nil, nil,
		core.Dynamic(func(cx *core.Scope) core.Node {
			var rows []core.Node
			for _, r := range f.h.repos.get().value {
				if !strings.Contains(strings.ToLower(r.FullName), strings.ToLower(strings.TrimSpace(query.Get()))) {
					continue
				}
				chosen := func() bool { return f.choice.Get().RepositoryID == r.ID }
				row := ui.FormRow{Title: r.FullName, TestID: "repository-" + r.ID, Role: core.RoleRadio, Accessory: ui.FormRowAccessoryCheck, Checked: chosen, OnPress: func() { f.pick(r.ID); back() }}
				if r.Private {
					row.Control = glyph("lock.fill", lucide.Lock, 13, core.ColorTextMuted)
				}
				rows = append(rows, row)
			}
			if len(rows) == 0 {
				return message{symbol: "magnifyingglass", icon: lucide.Search, title: m.NothingFound(), testID: "repository-none", room: pageRoom(cx, 0)}
			}
			return group(cx, rows...)
		}))
}

func options[T any](all []T, of func(T) (value, label string)) []ui.Option[string] {
	out := make([]ui.Option[string], len(all))
	for i, v := range all {
		out[i].Value, out[i].Label = of(v)
	}
	return out
}

func (f *startForm) submit() {
	if f.busy.GetUntracked() {
		return
	}
	c := f.choice.GetUntracked()
	c.Ref, c.AppDir = strings.TrimSpace(c.Ref), strings.Trim(strings.TrimSpace(c.AppDir), "/")
	if f.key == "" || c != f.sent {
		f.sent, f.key = c, cloudapi.NewIdempotencyKey()
	}
	key := f.key
	f.busy.Set(true)
	f.failed.Set(nil)
	run(f.owner, func(ctx context.Context) (cloudapi.BuildDetail, error) {
		return f.h.s.client.StartBuild(ctx, f.h.workspace.ID, c, key)
	}, func(d cloudapi.BuildDetail, err error) {
		f.busy.Set(false)
		if f.h.a.heard(f.h.s, err) {
			return
		}
		if cloudapi.KeySettled(err) {
			f.key = ""
		}
		if err != nil {
			f.failed.Set(err)
			mobile.PlayHaptic(f.cx, core.HapticError)
			if !f.h.starting.GetUntracked() {
				// Whoever closed the sheet meanwhile would wait for a build that never comes.
				m := locales.For(f.cx)
				f.cx.ShowAlert(core.AlertConfig{Title: m.Start(), Message: core.Untracked(f.cx, func() string { return f.problem(m) })}, nil)
			}
			return
		}
		mobile.PlayHaptic(f.cx, core.HapticSuccess)
		if text, err := json.Marshal(c); err == nil && !f.h.s.demo {
			keep(f.cx, f.memory(), string(text))
		}
		f.h.builds.reload()
		f.h.loadSpace()
		// Whoever closed the sheet meanwhile stays where they are.
		if f.h.starting.GetUntracked() {
			f.close()
			f.h.open(d.ID)
		}
	})
}
