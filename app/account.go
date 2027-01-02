package main

import (
	"context"
	"encoding/json"
	"log"
	"strings"

	"github.com/nsgo-dev/nsgo/base"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/icons/lucide"
	"github.com/nsgo-dev/nsgo/ui"

	"github.com/nsgo-dev/nsgo-labic/app/locales"
	"github.com/nsgo-dev/nsgo-labic/cloudapi"
)

// deletion is the end of an account. It belongs to the settings tab, so it goes on when its page closes.
type deletion struct {
	owner
	s      *shell
	busy   *core.Signal[bool]
	failed *core.Signal[error]
}

func newDeletion(cx *core.Scope, s *shell) *deletion {
	return &deletion{owner: ownerOf(cx), s: s, busy: core.NewSignal(cx, false), failed: core.NewSignal[error](cx, nil)}
}

// page says what goes and what stays before it deletes anything.
func (d *deletion) page(cx *core.Scope, back func()) base.NavPage {
	m := locales.For(cx)
	fact := func(symbol string, icon func() *core.SVG, title, detail string) core.Node {
		return ui.FormRow{Icon: icon, Symbol: symbol, IconColor: core.ColorTextMuted, IconVariant: ui.FormRowIconPlain, Title: title, Detail: detail}
	}
	facts := group(cx,
		fact("shippingbox.fill", lucide.Package, m.DeletePersonal(), m.DeletePersonalBody()),
		fact("person.2.fill", lucide.Users, m.DeleteTeams(), m.DeleteTeamsBody()),
		fact("creditcard.fill", lucide.CreditCard, m.DeleteCredits(), m.DeleteCreditsBody()),
	)
	facts.Footer = m.DeleteForever()
	var export core.Node
	if !d.s.s.demo {
		export = group(cx, ui.FormRow{Icon: lucide.Compass, Symbol: "safari", IconVariant: ui.FormRowIconPlain, Title: m.DeleteExport(), TestID: "delete-export", Accessory: ui.FormRowAccessoryExternal, OnPress: func() { d.s.browse("/workspace") }})
	}
	return page{title: m.DeleteAccount(), testID: "delete-page", back: back}.scrolling(cx, nil, nil,
		core.Show{When: func() bool { return d.failed.Get() != nil }, Then: func(*core.Scope) core.Node {
			return trouble("delete-problem", func() string {
				if err := d.failed.Get(); err != nil {
					return describe(m, err)
				}
				return ""
			})
		}},
		facts,
		export,
		group(cx, ui.FormRow{Title: m.DeleteAccount(), Variant: ui.FormRowDanger, TestID: "delete-account", OnPress: d.confirm,
			Control:  core.Show{When: d.busy.Get, Then: func(*core.Scope) core.Node { return busySign("") }},
			Disabled: func() bool { return d.busy.Get() || !d.s.online() }}),
	)
}

func (d *deletion) confirm() {
	m := locales.For(d.s.a.cx)
	d.s.a.cx.ShowAlert(core.AlertConfig{Title: m.DeleteTitle(d.s.s.User.Login), Message: m.DeleteForever(), Actions: []core.AlertAction{
		{Label: m.Cancel(), Role: core.AlertCancel}, {Label: m.Delete(), Role: core.AlertDestructive},
	}}, func(choice int) {
		if choice == 1 {
			d.run()
		}
	})
}

func (d *deletion) run() {
	s := d.s.s
	if d.busy.GetUntracked() {
		return
	}
	d.busy.Set(true)
	d.failed.Set(nil)
	s.deleting = true
	run(d.owner, func(ctx context.Context) (struct{}, error) { return struct{}{}, s.client.DeleteMe(ctx) }, func(_ struct{}, err error) {
		if err == nil {
			d.s.a.deleted(s)
			return
		}
		if d.s.a.heard(s, err) {
			return
		}
		// While the outcome is unknown, a session that the server ended means that the account is gone.
		s.deleting = cloudapi.Unknown(err)
		d.busy.Set(false)
		d.failed.Set(err)
	})
}

// deleted ends the session of an account that is no more.
func (a *app) deleted(s *session) {
	if a.session.GetUntracked() != s {
		return
	}
	a.clear()
	a.cx.ShowAlert(core.AlertConfig{Title: locales.For(a.cx).Deleted()}, nil)
}

// soleOwnerOf are the workspaces in the details of CodeLastOwner.
func soleOwnerOf(refused *cloudapi.Error) string {
	var owned []cloudapi.WorkspaceRef
	if err := json.Unmarshal(refused.Details, &owned); err != nil {
		log.Print("read the workspaces without another owner: ", err)
	}
	names := make([]string, len(owned))
	for i, w := range owned {
		names[i] = w.Name
	}
	return strings.Join(names, ", ")
}
