package main

import (
	"github.com/nsgo-dev/nsgo/base"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/i18n"
	"github.com/nsgo-dev/nsgo/mobile"
	"github.com/nsgo-dev/nsgo/ui"

	"github.com/nsgo-dev/nsgo-labic/app/locales"
)

// usageTab says what the workspace used this month. It names no prices and links to no purchase, which store rules reserve for the stores.
func (s *shell) usageTab(cx *core.Scope) core.Node {
	stack := base.NewNav(cx, route{})
	return stack.Stack(core.Style{FlexGrow: 1}, func(cx *core.Scope, _ route, _ func() int) base.NavPage {
		m := locales.For(cx)
		pull := core.NewSignal(cx, false)
		cx.Effect(func() {
			if !s.space.get().loading {
				pull.Set(false)
			}
		})
		// A build that ends gives back what was reserved for it.
		every(cx, listEvery, func() bool {
			return s.online() && s.a.tab.Get() == tabUsage && s.space.get().value.Usage.Reserved > 0
		}, s.loadSpace)
		return page{title: m.Usage(), testID: "usage-page", leading: s.workspaceMenu(cx, "usage-workspace")}.scrolling(cx, func() { pull.Set(true); mobile.PlayHaptic(cx, core.HapticSelection); s.loadSpace() }, pull.Get,
			s.guarded(cx, s.space.stands, s.loadSpace, s.usage))
	})
}

func (s *shell) usage(cx *core.Scope) core.Node {
	m := locales.For(cx)
	number := func(n int64) string { return i18n.FormatInteger(cx.Env().Locale(), float64(n)) }
	return core.Group{
		core.Show{When: func() bool { return s.space.get().value.Suspended != "" }, Then: func(*core.Scope) core.Node {
			return trouble("usage-suspended", m.ErrorSuspended)
		}},
		s.amount(cx, "credits", m.Credits(), func() (int64, int64, *int64) {
			u := s.space.get().value.Usage
			return u.Credits, u.Reserved, u.IncludedCredits
		}),
		s.amount(cx, "builds", m.Builds(), func() (int64, int64, *int64) {
			u := s.space.get().value.Usage
			return u.Builds, 0, u.IncludedBuilds
		}),
		group(cx,
			ui.FormRow{Title: m.Plan(), TestID: "plan", Value: func() string { return s.space.get().value.Plan.Name }},
			core.Show{When: func() bool { return s.space.get().value.Usage.Balance != 0 }, Then: func(cx *core.Scope) core.Node {
				return ui.FormRow{Title: m.CreditsExtra(), TestID: "balance", Value: func() string { return number(s.space.get().value.Usage.Balance) }}
			}},
			ui.FormRow{Title: m.ResetsOn(), TestID: "resets", Value: func() string { return m.Day(s.space.get().value.Usage.ResetsAt.Local()) }},
		),
	}
}

// amount is how much of a monthly allowance is used. Without one it shows the number alone.
func (s *shell) amount(cx *core.Scope, id, title string, of func() (used, reserved int64, included *int64)) core.Node {
	m := locales.For(cx)
	number := func(n int64) string { return i18n.FormatInteger(cx.Env().Locale(), float64(n)) }
	limited := func() bool { _, _, included := of(); return included != nil }
	share := func() float64 {
		used, reserved, included := of()
		if included == nil || *included <= 0 {
			return 0
		}
		return min(float64(used+reserved)/float64(*included), 1)
	}
	nearly := core.NewMemo(cx, func() bool { return share() >= 0.9 })
	section := group(cx,
		ui.FormRow{Title: m.Used(), TestID: "used-" + id, Value: func() string {
			used, _, included := of()
			if included == nil {
				return number(used)
			}
			return number(used) + " / " + number(*included)
		}},
		core.Show{When: limited, Then: func(cx *core.Scope) core.Node {
			margin := ui.FormRowMargin(cx)
			return core.View{StyleFunc: func() core.Style { return core.Style{Padding: core.Symmetric(16, margin())} }, Children: []core.Node{core.Show{When: nearly.Get, Then: func(*core.Scope) core.Node {
				// Only the meter has the system's bar in another color. The rows around it say its numbers.
				return core.View{TestID: "nearly-" + id, Children: []core.Node{ui.Meter{Value: share, Variant: ui.MeterWarn}}}
			}, Else: func(*core.Scope) core.Node {
				return ui.Progress{Label: title, TestID: "share-" + id, Value: func() float32 { return float32(100 * share()) }}
			}}}}
		}},
		core.Show{When: func() bool { _, reserved, _ := of(); return limited() && reserved > 0 }, Then: func(*core.Scope) core.Node {
			return ui.FormRow{Title: m.Reserved(), TestID: "reserved", Value: func() string { _, reserved, _ := of(); return number(reserved) }}
		}},
		core.Show{When: limited, Then: func(*core.Scope) core.Node {
			return ui.FormRow{Title: m.Left(), TestID: "left-" + id, Value: func() string {
				used, reserved, included := of()
				if included == nil {
					return ""
				}
				return number(max(*included-used-reserved, 0))
			}}
		}},
	)
	section.Title, section.TestID = title, "usage-"+id
	return section
}
