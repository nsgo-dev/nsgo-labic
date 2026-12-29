package main

import (
	"github.com/nsgo-dev/nsgo/base"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/i18n"
	"github.com/nsgo-dev/nsgo/icons/lucide"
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
		return page{title: m.Usage(), testID: "usage-page"}.scrolling(cx, func() { pull.Set(true); mobile.PlayHaptic(cx, core.HapticSelection); s.loadSpace() }, pull.Get,
			s.guarded(cx, s.space.stands, s.loadSpace, 4, s.usage))
	})
}

func (s *shell) usage(cx *core.Scope) core.Node {
	m := locales.For(cx)
	number := func(n int64) string { return i18n.FormatInteger(cx.Env().Locale(), float64(n)) }
	return core.Group{
		core.Show{When: func() bool { return s.space.get().value.Suspended != "" }, Then: func(*core.Scope) core.Node {
			return notice{icon: lucide.CircleAlert, color: core.ColorDanger, testID: "usage-suspended", text: m.ErrorSuspended}
		}},
		s.amount(cx, "credits", m.Credits(), func() (int64, int64, *int64) {
			u := s.space.get().value.Usage
			return u.Credits, u.Reserved, u.IncludedCredits
		}),
		s.amount(cx, "builds", m.Builds(), func() (int64, int64, *int64) {
			u := s.space.get().value.Usage
			return u.Builds, 0, u.IncludedBuilds
		}),
		ui.FormSection{Children: []core.Node{
			ui.FormRow{Title: m.Plan(), TestID: "plan", Value: func() string { return s.space.get().value.Plan.Name }},
			core.Show{When: func() bool { return s.space.get().value.Usage.Reserved > 0 }, Then: func(*core.Scope) core.Node {
				return ui.FormRow{Title: m.CreditsReserved(), TestID: "reserved", Value: func() string { return number(s.space.get().value.Usage.Reserved) }}
			}},
			core.Show{When: func() bool { return s.space.get().value.Usage.Balance != 0 }, Then: func(*core.Scope) core.Node {
				return ui.FormRow{Title: m.CreditsExtra(), TestID: "balance", Value: func() string { return number(s.space.get().value.Usage.Balance) }}
			}},
			ui.FormRow{Title: m.ResetsOn(), TestID: "resets", Value: func() string { return m.Day(s.space.get().value.Usage.ResetsAt.Local()) }},
		}},
	}
}

// amount is how much of a monthly allowance is used. Without one it shows the number alone.
func (s *shell) amount(cx *core.Scope, id, title string, of func() (used, reserved int64, included *int64)) core.Node {
	m := locales.For(cx)
	number := func(n int64) string { return i18n.FormatInteger(cx.Env().Locale(), float64(n)) }
	share := func() float64 {
		used, reserved, included := of()
		if included == nil || *included <= 0 {
			return 0
		}
		return min(float64(used+reserved)/float64(*included), 1)
	}
	return core.View{TestID: "usage-" + id, Style: core.Style{Gap: 8}, Children: []core.Node{
		core.Text{Content: title, Style: core.Style{FontSize: 13, LineHeight: 18, FontWeight: ui.Medium, Color: core.ColorTextMuted}},
		core.Text{TestID: "used-" + id, Style: core.Style{FontSize: 28, LineHeight: 34, FontWeight: ui.Semibold, FontVariant: core.FontTabularNums}, SpansFunc: func() []core.Span {
			used, _, included := of()
			if included == nil {
				return []core.Span{{Content: number(used)}}
			}
			return []core.Span{{Content: number(used)}, {Content: " / " + number(*included), Style: core.Style{FontSize: 17, FontWeight: ui.Regular, Color: core.ColorTextMuted}}}
		}},
		core.Show{When: func() bool { _, _, included := of(); return included != nil }, Then: func(*core.Scope) core.Node {
			return core.Dynamic(func(*core.Scope) core.Node {
				variant := ui.MeterAccent
				if share() >= 0.9 {
					variant = ui.MeterWarn
				}
				used, reserved, included := of()
				return core.Group{ui.Meter{Value: share, Variant: variant}, core.Text{Style: rowSub, TestID: "left-" + id, Content: m.Left(number(max(*included-used-reserved, 0)))}}
			})
		}},
	}}
}
