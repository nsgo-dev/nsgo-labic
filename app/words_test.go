package main

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nsgo-dev/nsgo-labic/app/locales"
	"github.com/nsgo-dev/nsgo-labic/cloudapi"
)

// speak runs fn with the app's words of a language.
func speak(t *testing.T, language string, fn func(*core.Scope, locales.Messages)) {
	t.Helper()
	nsgotest.Start(t, func(cx *core.Scope) core.Node {
		fn(cx, locales.For(cx))
		return core.View{}
	}, nsgotest.Locale(language))
}

func TestDescribe(t *testing.T) {
	codes := []cloudapi.Code{
		cloudapi.CodeUnauthenticated, cloudapi.CodeForbiddenRole, cloudapi.CodeForbiddenScope, cloudapi.CodeNotFound, cloudapi.CodeInvalidField, cloudapi.CodeWorkspaceSuspended,
		cloudapi.CodePlanRequired, cloudapi.CodeApplePlanRequired, cloudapi.CodePrivatePlanRequired, cloudapi.CodeCreditsExhausted, cloudapi.CodeBuildsExhausted, cloudapi.CodeAccountTooNew,
		cloudapi.CodePackagesExhausted, cloudapi.CodeFreeBuildsPaused, cloudapi.CodeTermsRequired,
		cloudapi.CodeTargetUnavailable, cloudapi.CodeNSGoOutdated, cloudapi.CodeRefNotFound, cloudapi.CodeRefAmbiguous, cloudapi.CodeGitHubUnconfirmed, cloudapi.CodeAlreadyEnded, cloudapi.CodeApprovalMismatch, cloudapi.CodeIdempotencyConflict,
		cloudapi.CodeSigningRequired, cloudapi.CodeRateLimited, cloudapi.CodeClientOutdated, cloudapi.CodeInternal, "of_a_newer_server",
	}
	for _, language := range []string{"en", "zh-Hans", "ja"} {
		speak(t, language, func(_ *core.Scope, m locales.Messages) {
			for _, code := range codes {
				text := describe(m, &cloudapi.Error{Code: code, Status: 409, Message: "Upgrade for $49"})
				if text == "" || strings.Contains(text, "$49") || strings.Contains(text, string(code)) {
					t.Errorf("%s: %q is described as %q", language, code, text)
				}
				if known := code != cloudapi.CodeInternal && code != "of_a_newer_server"; known && text == m.ErrorServer() {
					t.Errorf("%s: %q has no words of its own", language, code)
				}
			}
		})
	}
	speak(t, "en", func(_ *core.Scope, m locales.Messages) {
		for want, err := range map[string]error{
			"Try again in 2 minutes":       &cloudapi.Error{Code: cloudapi.CodeRateLimited, RetryAfter: 90 * time.Second},
			"Try again in 1 minute.":       &cloudapi.Error{Code: cloudapi.CodeRateLimited},
			"(req-1)":                      &cloudapi.Error{Code: cloudapi.CodeInternal, RequestID: "req-1"},
			"took too long":                context.DeadlineExceeded,
			"cannot be reached":            errors.New("no route to host"),
			"No NSGo Cloud server answers": &cloudapi.Error{Status: 502},
		} {
			if got := describe(m, err); !strings.Contains(got, want) {
				t.Errorf("%v is described as %q, want %q", err, got, want)
			}
		}
	})
}

func TestStatusWords(t *testing.T) {
	speak(t, "en", func(_ *core.Scope, m locales.Messages) {
		for _, s := range []cloudapi.BuildStatus{cloudapi.BuildAwaitingApproval, cloudapi.BuildQueued, cloudapi.BuildLaunching, cloudapi.BuildRunning, cloudapi.BuildSucceeded, cloudapi.BuildFailed, cloudapi.BuildCancelled, cloudapi.BuildError, "paused"} {
			if look := lookOf(m, s); look.word == "" || look.icon() == nil || s != "paused" && look.word == string(s) {
				t.Errorf("%q shows as %+v", s, look.word)
			}
		}
	})
}

func TestTimes(t *testing.T) {
	speak(t, "en", func(cx *core.Scope, _ locales.Messages) {
		for d, want := range map[time.Duration]string{
			-20 * time.Second: "now", -119 * time.Second: "1 min. ago", -119 * time.Minute: "1 hr. ago", -36 * time.Hour: "yesterday", -72 * time.Hour: "3 days ago", 6 * 24 * time.Hour: "in 6 days",
		} {
			if got := ago(cx, today, today.Add(d)); got != want {
				t.Errorf("%v is %q, want %q", d, got, want)
			}
		}
		// The server's clock may be ahead of the device's.
		for d, want := range map[time.Duration]string{3 * time.Minute: "now", -119 * time.Second: "1 min. ago"} {
			if got := since(cx, today, today.Add(d)); got != want {
				t.Errorf("since %v is %q, want %q", d, got, want)
			}
		}
	})
	for d, want := range map[time.Duration]string{-time.Second: "0:00", 5 * time.Second: "0:05", 245 * time.Second: "4:05", time.Hour + 62*time.Second: "1:01:02"} {
		if got := lasted(d); got != want {
			t.Errorf("%v lasted %q, want %q", d, got, want)
		}
	}
}

func TestLogLines(t *testing.T) {
	if got := plainLine("\x1b[1;31merror:\x1b[0m broke\r\n"); got != "error: broke" {
		t.Errorf("got %q", got)
	}
	for line, want := range map[string]bool{"main.go:3: error: x": true, "ERROR no space": true, "--- FAIL: TestX": true, "panic: nil": true, "0 errors": false, "compile errors/list": false} {
		if isError(line) != want {
			t.Errorf("%q: %v", line, !want)
		}
	}
}

// TestAppID holds the scheme that brings a sign-in back to the one the server knows and to the app's id.
func TestAppID(t *testing.T) {
	project, err := os.ReadFile("nsgo.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(project), "\nid: "+appID+"\n") || !strings.Contains(string(project), "url_schemes: ["+appID+"]") || cloudapi.AppRedirect != appID+":/auth" {
		t.Errorf("nsgo.yaml, cloudapi.AppRedirect %q and %q differ", cloudapi.AppRedirect, appID)
	}
}

func TestFacts(t *testing.T) {
	if got := facts("Failed", "Linux x64", "main"); got != "Failed\u00a0· Linux x64\u00a0· main" {
		t.Errorf("a line may break before a dot: %q", got)
	}
}
