package main

import (
	"context"
	"time"

	"github.com/nsgo-dev/nsgo/base"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/icons/lucide"
	"github.com/nsgo-dev/nsgo/ui"

	"github.com/nsgo-dev/nsgo-labic/app/locales"
	"github.com/nsgo-dev/nsgo-labic/cloudapi"
)

func destination(target string) string {
	if target == "ios" {
		return "App Store"
	}
	return "Google Play"
}

func publishing(b cloudapi.Build) bool {
	if b.Status != cloudapi.BuildSucceeded {
		return false
	}
	switch b.Publication {
	case "submitted", "uploaded", "unknown":
		return b.Review != "released" && b.Review != "superseded"
	case "pending", "submitting", "upload_pending", "uploading":
		return true
	}
	return false
}

func releaseLook(m locales.Messages, b cloudapi.Build) statusLook {
	if b.Status != cloudapi.BuildSucceeded {
		return lookOf(m, b.Status)
	}
	switch b.Review {
	case "waiting_for_review":
		return statusLook{"clock.fill", lucide.Clock, core.ColorTextMuted, m.StoreWaiting()}
	case "in_review":
		return statusLook{"arrow.triangle.2.circlepath", lucide.RefreshCw, core.ColorAccent, m.StoreChecking()}
	case "rejected":
		return statusLook{"xmark.circle.fill", lucide.CircleX, core.ColorDanger, m.StoreDeclined()}
	case "action_required":
		return statusLook{"exclamationmark.circle.fill", lucide.CircleQuestionMark, core.ColorWarning, m.StoreAction()}
	case "awaiting_release":
		return statusLook{"pause.circle.fill", lucide.Pause, core.ColorWarning, m.StoreHold()}
	case "releasing":
		return statusLook{"arrow.up.circle.fill", lucide.RefreshCw, core.ColorAccent, m.StoreRollingOut()}
	case "released":
		return statusLook{"checkmark.circle.fill", lucide.CircleCheck, core.ColorSuccess, m.StoreLive()}
	case "superseded":
		return statusLook{"archivebox.fill", lucide.Package, core.ColorTextMuted, m.StoreOlder()}
	}
	switch b.Publication {
	case "upload_pending":
		return statusLook{"clock.fill", lucide.Clock, core.ColorTextMuted, m.ReleaseUploadPending()}
	case "uploading":
		return statusLook{"arrow.up.circle.fill", lucide.RefreshCw, core.ColorAccent, m.ReleaseUploading()}
	case "uploaded":
		return statusLook{"checkmark.circle.fill", lucide.CircleCheck, core.ColorSuccess, m.ReleaseUploaded()}
	case "pending":
		return statusLook{"clock.fill", lucide.Clock, core.ColorTextMuted, m.ReleasePending()}
	case "submitting":
		return statusLook{"arrow.up.circle.fill", lucide.RefreshCw, core.ColorAccent, m.ReleaseSubmitting()}
	case "submitted":
		return statusLook{"paperplane.fill", lucide.Send, core.ColorAccent, m.ReleaseSubmitted()}
	case "unknown":
		return statusLook{"questionmark.circle.fill", lucide.CircleQuestionMark, core.ColorWarning, m.ReleaseUnknown()}
	case "stopped":
		return statusLook{"pause.circle.fill", lucide.Pause, core.ColorTextMuted, m.ReleaseStopped()}
	case "duplicate":
		return statusLook{"doc.on.doc.fill", lucide.Copy, core.ColorTextMuted, m.ReleaseDuplicate()}
	default:
		return statusLook{"xmark.circle.fill", lucide.CircleX, core.ColorDanger, m.ReleaseFailed()}
	}
}

func (s *shell) releasesTab(cx *core.Scope) core.Node {
	return base.NewNav(cx, route{}).Stack(core.Style{FlexGrow: 1}, func(cx *core.Scope, _ route, _ func() int) base.NavPage {
		m := locales.For(cx)
		list := newRemote[cloudapi.Page[cloudapi.Build]](cx, s.a, s.s)
		refresh := func() {
			list.load(func(ctx context.Context) (cloudapi.Page[cloudapi.Build], error) {
				return s.s.client.Builds(ctx, s.workspace.ID, cloudapi.BuildFilter{Releases: true, Limit: 100})
			}, nil)
		}
		active := func() bool { return s.a.tab.Get() == tabReleases && s.online() }
		cx.Effect(func() {
			if active() {
				s.loadSpace()
				s.loadRepos()
				if s.mayBuild {
					s.loadTargets()
				}
				refresh()
			}
		})
		every(cx, 15*time.Second, func() bool { return active() && !list.get().loading }, refresh)
		content := func(cx *core.Scope) core.Node {
			return core.Dynamic(func(cx *core.Scope) core.Node {
				var children core.Group
				var rows []core.Node
				var previous cloudapi.Build
				flush := func() {
					if len(rows) == 0 {
						return
					}
					section := group(cx, rows...)
					section.Title = facts(previous.Repository, previous.Ref)
					children = append(children, section)
					rows = nil
				}
				for _, b := range list.get().value.Items {
					// Older servers can ignore the releases filter.
					if b.Publication == "" {
						continue
					}
					if b.Repository != previous.Repository || b.Ref != previous.Ref || b.CommitSHA != previous.CommitSHA {
						flush()
					}
					previous = b
					look := releaseLook(m, b)
					row := stateRow(func() statusLook { return look })
					row.Title, row.Detail, row.TestID = destination(b.Target), look.word, "release-"+b.ID
					row.DetailMaxLines = 3
					row.OnPress = func() { s.open(b.ID) }
					rows = append(rows, row)
				}
				flush()
				enabled := s.space.get().value.StorePublishing
				if len(children) == 0 {
					setup := m.ReleaseSetup()
					if s.space.get().known && !enabled {
						setup = m.PublishingUnavailable()
					}
					empty := group(cx, ui.FormRow{Icon: lucide.Package, Symbol: "shippingbox", Title: m.ReleaseEmpty(), Detail: setup, DetailMaxLines: 4, TestID: "release-empty"})
					children = append(children, empty)
				}
				if s.mayBuild && len(s.repos.get().value) > 0 {
					var actions []core.Node
					for _, target := range s.targets.get().value {
						if !target.Store || (target.ID != "ios" && target.ID != "android_arm64") {
							continue
						}
						symbol, format := "iphone", "IPA"
						if target.ID == "android_arm64" {
							symbol, format = "shippingbox", "AAB"
						}
						actions = append(actions, ui.FormRow{Icon: lucide.Package, Symbol: symbol, IconVariant: ui.FormRowIconPlain, Title: destination(target.ID), TestID: "package-" + target.ID, Value: func() string { return format }, OnPress: func() { s.form.openDraft("", target.ID) }})
					}
					if len(actions) > 0 {
						packages := group(cx, actions...)
						packages.Title = m.BuildOnly()
						children = append(children, packages)
					}
				}
				if enabled && !s.s.demo {
					children = append(children, group(cx, ui.FormRow{Title: m.ConnectStores(), Icon: lucide.Compass, Symbol: "safari", TestID: "connect-stores", Accessory: ui.FormRowAccessoryExternal, OnPress: func() { s.browse("/releases") }}))
				}
				return children
			})
		}
		return page{title: m.Releases(), testID: "releases-page", leading: s.workspaceMenu(cx, "releases-workspace")}.scrolling(cx, refresh, func() bool { return list.get().loading && list.get().known }, s.guarded(cx, list.stands, refresh, content))
	})
}
