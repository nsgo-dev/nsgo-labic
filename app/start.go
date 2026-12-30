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
	h      *shell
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

func (s *shell) startTab(cx *core.Scope) core.Node {
	f := &startForm{owner: ownerOf(cx), h: s, choice: core.NewSignal(cx, cloudapi.StartBuild{}), busy: core.NewSignal(cx, false),
		failed: core.NewSignalFunc[error](cx, nil, func(_, _ error) bool { return false })}
	if text := core.Untracked(cx, func() string { text, _ := cx.Storage().GetItem(f.memory()); return text }); text != "" {
		var last cloudapi.StartBuild
		if json.Unmarshal([]byte(text), &last) == nil {
			f.choice.Set(last)
		}
	}
	s.loadTargets()
	s.whenOnline(cx, s.loadTargets)
	cx.Effect(f.settle)
	stack := base.NewNav(cx, route{})
	return stack.Stack(core.Style{FlexGrow: 1}, func(cx *core.Scope, _ route, _ func() int) base.NavPage { return f.view(cx) })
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
		// The workspace's own machines build what NSGo Cloud has none for.
		if c.Pool = ""; !slices.Contains(target.Pools, cloudapi.PoolPlatform) {
			c.Pool = cloudapi.PoolSelf
		}
	}
	f.choice.Set(c)
}

func (f *startForm) change(edit func(*cloudapi.StartBuild)) {
	c := f.choice.GetUntracked()
	edit(&c)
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
	return page{title: m.Start(), testID: "start-page"}.scrolling(cx, nil, nil, f.h.guarded(cx, stands, reload, 5, func(cx *core.Scope) core.Node {
		return core.Show{When: func() bool { return len(f.h.repos.get().value) > 0 }, Then: f.fields, Else: func(*core.Scope) core.Node {
			e := message{icon: lucide.GitBranch, title: m.NoRepository(), body: m.NoRepositoryBody(), testID: "start-no-repository"}
			if !f.h.s.demo {
				e.action = ui.Button{Text: m.OpenWeb(), Icon: lucide.ExternalLink, Variant: ui.ButtonSecondary, OnPress: func() { f.h.browse("/builds") }}
			}
			return e
		}}
	}))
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
	wide := core.Style{Width: core.Pct(100)}
	return core.Group{
		field(m.Repository(), ui.Select[string]{Label: m.Repository(), TestID: "start-repository", Searchable: len(core.Untracked(cx, f.h.repos.get).value) > 8, SearchPlaceholder: m.Find(), Empty: m.NothingFound(), Style: wide, Disabled: f.busy.Get,
			Invalid: invalid("repository_id", cloudapi.CodeGitHubUnconfirmed), Value: func() string { return f.choice.Get().RepositoryID }, OnChange: func(id string) { f.change(func(c *cloudapi.StartBuild) { c.RepositoryID = id }) },
			OptionsFunc: func() []ui.Option[string] {
				return options(f.h.repos.get().value, func(r cloudapi.Repository) (string, string) { return r.ID, r.FullName })
			}}),
		field(m.Ref(), ui.Input{Label: m.Ref(), TestID: "start-ref", Placeholder: "main", Style: wide, Disabled: f.busy.Get, Invalid: invalid("ref", cloudapi.CodeRefNotFound), AutoCapitalize: core.AutoCapitalizeNone, NoAutoCorrect: true,
			ReturnKeyType: core.ReturnKeyDone, MaxLength: 250, Value: func() string { return f.choice.Get().Ref }, OnChange: func(text string) { f.change(func(c *cloudapi.StartBuild) { c.Ref = text }) }}),
		field(m.Target(), ui.Select[string]{Label: m.Target(), TestID: "start-target", Style: wide, Disabled: f.busy.Get, Invalid: invalid("target", cloudapi.CodeTargetUnavailable),
			Value: func() string { return f.choice.Get().Target }, OnChange: func(id string) { f.change(func(c *cloudapi.StartBuild) { c.Target = id }) },
			OptionsFunc: func() []ui.Option[string] {
				return options(f.h.targets.get().value, func(t cloudapi.Target) (string, string) { return t.ID, targetName(t.ID) })
			}}),
		core.Show{When: func() bool { return target().Store }, Then: func(*core.Scope) core.Node {
			return field(m.PackagesFor(), ui.Tabs[string]{Label: m.PackagesFor(), TestID: "start-channel", Equal: true, Value: func() string { return f.choice.Get().Channel }, OnChange: func(channel string) { f.change(func(c *cloudapi.StartBuild) { c.Channel = channel }) },
				Options: []ui.Option[string]{{Value: "", Label: m.ForDevices(), TestID: "start-direct"}, {Value: cloudapi.ChannelStore, Label: m.ForStore(), TestID: "start-store"}}})
		}},
		field(m.AppFolder(), ui.Input{Label: m.AppFolder(), TestID: "start-folder", Placeholder: m.AppFolderRoot(), Style: wide, Disabled: f.busy.Get, Invalid: invalid("app_dir"), AutoCapitalize: core.AutoCapitalizeNone, NoAutoCorrect: true,
			ReturnKeyType: core.ReturnKeyDone, MaxLength: 200, Value: func() string { return f.choice.Get().AppDir }, OnChange: func(text string) { f.change(func(c *cloudapi.StartBuild) { c.AppDir = text }) }}),
		core.Show{When: func() bool { return f.h.space.get().value.Suspended != "" }, Then: func(*core.Scope) core.Node {
			return notice{icon: lucide.CircleAlert, color: core.ColorDanger, testID: "start-suspended", text: m.ErrorSuspended}
		}},
		core.Show{When: func() bool { return f.failed.Get() != nil }, Then: func(*core.Scope) core.Node {
			return notice{icon: lucide.CircleAlert, color: core.ColorDanger, testID: "start-problem", text: func() string {
				err := f.failed.Get()
				if err == nil {
					return ""
				}
				if cloudapi.Unknown(err) {
					return describe(m, err) + " " + m.SafeToRepeat()
				}
				return describe(m, err)
			}}
		}},
		ui.Button{Text: m.StartBuild(), Size: ui.SizeLarge, TestID: "start-build", Style: wide, Busy: f.busy.Get, OnPress: f.submit, Disabled: func() bool {
			c := f.choice.Get()
			return !f.h.online() || f.h.space.get().value.Suspended != "" || c.RepositoryID == "" || c.Target == "" || strings.TrimSpace(c.Ref) == ""
		}},
	}
}

// field is a control under its name.
func field(name string, control core.Node) core.Node {
	return core.View{Style: core.Style{Gap: 6}, Children: []core.Node{core.Text{Content: name, Style: core.Style{FontSize: 13, LineHeight: 18, FontWeight: ui.Medium, Color: core.ColorTextMuted}}, control}}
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
			return
		}
		mobile.PlayHaptic(f.cx, core.HapticSuccess)
		if text, err := json.Marshal(c); err == nil && !f.h.s.demo {
			keep(f.cx, f.memory(), string(text))
		}
		f.h.builds.reload()
		f.h.loadSpace()
		f.h.open(d.ID)
	})
}
