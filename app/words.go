package main

import (
	"context"
	"errors"
	"math"
	"regexp"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/i18n"
	"github.com/nsgo-dev/nsgo/icons/lucide"
	"github.com/nsgo-dev/nsgo/ui"

	"github.com/nsgo-dev/nsgo-labic/app/locales"
	"github.com/nsgo-dev/nsgo-labic/cloudapi"
)

// describe says in the app's own words why the server did not do something. What the server writes is meant for the web and logs, and a store app must not repeat its words about plans.
func describe(m locales.Messages, err error) string {
	var refused *cloudapi.Error
	if errors.As(err, &refused) {
		switch refused.Code {
		case cloudapi.CodeUnauthenticated:
			return m.ErrorSignedOut()
		case cloudapi.CodeForbiddenRole, cloudapi.CodeForbiddenScope:
			return m.ErrorForbidden()
		case cloudapi.CodeNotFound:
			return m.ErrorNotFound()
		case cloudapi.CodeInvalidField:
			return m.ErrorInvalid()
		case cloudapi.CodeWorkspaceSuspended:
			return m.ErrorSuspended()
		case cloudapi.CodePlanRequired, cloudapi.CodeApplePlanRequired, cloudapi.CodePrivatePlanRequired, cloudapi.CodePackagesExhausted:
			return m.ErrorNotIncluded()
		case cloudapi.CodeCreditsExhausted:
			return m.ErrorNoCredits()
		case cloudapi.CodeBuildsExhausted:
			return m.ErrorNoBuilds()
		case cloudapi.CodeTermsRequired:
			return m.ErrorTerms()
		case cloudapi.CodeAccountTooNew:
			return m.ErrorTooNew()
		case cloudapi.CodeTargetUnavailable, cloudapi.CodeFreeBuildsPaused:
			return m.ErrorTarget()
		case cloudapi.CodeNSGoOutdated:
			return m.ErrorOldNSGo()
		case cloudapi.CodeRefNotFound:
			return m.ErrorRef()
		case cloudapi.CodeSigningRequired:
			return m.ErrorSigning()
		case cloudapi.CodeRefAmbiguous:
			return m.ErrorRefAmbiguous()
		case cloudapi.CodeGitHubUnconfirmed:
			return m.ErrorGitHub()
		case cloudapi.CodeAlreadyEnded:
			return m.ErrorAlreadyEnded()
		case cloudapi.CodeApprovalMismatch, cloudapi.CodeIdempotencyConflict:
			return m.ErrorChanged()
		case cloudapi.CodeLastOwner:
			return m.ErrorLastOwner(soleOwnerOf(refused))
		case cloudapi.CodeSubscriptionActive:
			return m.ErrorSubscription()
		case cloudapi.CodeAccountInUse:
			return m.ErrorAccountInUse()
		case cloudapi.CodeRateLimited:
			return m.ErrorRateLimited(max(int(math.Ceil(refused.RetryAfter.Minutes())), 1))
		case cloudapi.CodeClientOutdated:
			return m.ErrorOutdated()
		case "":
			return m.ErrorNotAServer()
		}
		if refused.RequestID != "" {
			return m.ErrorServerRequest(refused.RequestID)
		}
		return m.ErrorServer()
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return m.ErrorTimeout()
	}
	return m.ErrorUnreachable()
}

// statusLook is how a build's state shows.
type statusLook struct {
	// symbol and icon are the same sign, on Apple's platforms and elsewhere.
	symbol string
	icon   func() *core.SVG
	color  core.Color
	word   string
}

func lookOf(m locales.Messages, s cloudapi.BuildStatus) statusLook {
	switch s {
	case cloudapi.BuildAwaitingApproval:
		return statusLook{"hand.raised.circle.fill", lucide.Hand, core.ColorWarning, m.StatusAwaitingApproval()}
	case cloudapi.BuildQueued:
		return statusLook{"ellipsis.circle.fill", lucide.CircleEllipsis, core.ColorTextMuted, m.StatusQueued()}
	case cloudapi.BuildLaunching:
		return statusLook{"arrow.triangle.2.circlepath.circle.fill", lucide.RefreshCw, core.ColorAccent, m.StatusLaunching()}
	case cloudapi.BuildRunning:
		return statusLook{"arrow.triangle.2.circlepath.circle.fill", lucide.RefreshCw, core.ColorAccent, m.StatusRunning()}
	case cloudapi.BuildSucceeded:
		return statusLook{"checkmark.circle.fill", lucide.CircleCheck, core.ColorSuccess, m.StatusSucceeded()}
	case cloudapi.BuildFailed:
		return statusLook{"xmark.circle.fill", lucide.CircleX, core.ColorDanger, m.StatusFailed()}
	case cloudapi.BuildCancelled:
		return statusLook{"minus.circle.fill", lucide.CircleMinus, core.ColorTextMuted, m.StatusCancelled()}
	case cloudapi.BuildError:
		return statusLook{"exclamationmark.triangle.fill", lucide.TriangleAlert, core.ColorDanger, m.StatusError()}
	}
	// A state of a newer server.
	return statusLook{"questionmark.circle.fill", lucide.CircleQuestionMark, core.ColorTextMuted, string(s)}
}

// repositoryName is the part of a full name after its owner, which the workspace already says.
func repositoryName(full string) string {
	if _, name, ok := strings.Cut(full, "/"); ok {
		return name
	}
	return full
}

func shortCommit(sha string) string { return sha[:min(len(sha), 7)] }

// ago is how far t is from now, in the app's language, such as "5 min. ago" or "in 3 days".
func ago(cx *core.Scope, now, t time.Time) string {
	lang, d := cx.Env().Locale(), t.Sub(now)
	value, unit := d.Minutes(), i18n.Minutes
	switch far := d.Abs(); {
	case far < time.Minute:
		value, unit = 0, i18n.Seconds
	case far >= 24*time.Hour:
		value, unit = d.Hours()/24, i18n.Days
	case far >= time.Hour:
		value, unit = d.Hours(), i18n.Hours
	}
	// Whole units, so 119 minutes are one hour.
	value = math.Trunc(value)
	return i18n.FormatRelativeTime(lang, value, unit, i18n.RelativeOptions{Named: true, Width: i18n.ShortWidth})
}

// since is ago for what has happened, which is never ahead of now, though the server's clock may be ahead of the device's.
func since(cx *core.Scope, now, t time.Time) string {
	if t.After(now) {
		t = now
	}
	return ago(cx, now, t)
}

// facts joins short facts to a line with dots between them, which breaks after a dot, never before one.
func facts(facts ...string) string { return strings.Join(facts, "\u00a0· ") }

// lasted is a duration in minutes and seconds, such as "4:05".
func lasted(d time.Duration) string {
	d = max(d, 0).Truncate(time.Second)
	two := func(n int64) string { return string([]byte{byte('0' + n/10), byte('0' + n%10)}) }
	hours, minutes, seconds := int64(d/time.Hour), int64(d/time.Minute)%60, int64(d/time.Second)%60
	if hours > 0 {
		return i18n.FormatInteger("en", float64(hours)) + ":" + two(minutes) + ":" + two(seconds)
	}
	return i18n.FormatInteger("en", float64(minutes)) + ":" + two(seconds)
}

func fileSize(lang string, bytes int64) string {
	units, value, i := []string{"kilobyte", "megabyte", "gigabyte"}, float64(bytes)/1000, 0
	for value >= 1000 && i < len(units)-1 {
		value, i = value/1000, i+1
	}
	return i18n.FormatUnitWith(lang, value, units[i], i18n.ShortWidth, i18n.NumberOptions{MaxFraction: 1})
}

// escapes are the colors and cursor moves that tools write for terminals.
var escapes = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)

func plainLine(text string) string {
	return strings.TrimRight(escapes.ReplaceAllString(text, ""), "\r\n")
}

// isError reports whether a line of a log looks like what went wrong.
func isError(text string) bool {
	text = strings.ToLower(text)
	return strings.Contains(text, "error:") || strings.HasPrefix(text, "error") || strings.Contains(text, "--- fail") || strings.Contains(text, "panic:") || strings.Contains(text, "fatal:")
}

var (
	rowSub  = core.Style{FontSize: 15, LineHeight: 20, Color: core.ColorTextMuted}
	logType = core.Style{FontSize: 12, LineHeight: 17, FontFamily: ui.Mono}
)

// sentences joins two sentences. Chinese ones have no space between them.
func sentences(first, second string) string {
	if strings.HasSuffix(first, "。") {
		return first + second
	}
	return first + " " + second
}
