package cloudapi

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// serve returns a client of a handler. The client does not really sleep between attempts and records how long it would have.
func serve(t *testing.T, h http.HandlerFunc) (*Client, *[]time.Duration) {
	t.Helper()
	server := httptest.NewServer(h)
	// On a kept connection http.Transport repeats a lost keyed request by itself, which would hide the client's own repeats.
	server.Config.SetKeepAlivesEnabled(false)
	t.Cleanup(server.Close)
	c := New(server.URL, Options{Token: "secret", Name: "ios/1.2.0", Timeout: 5 * time.Second})
	slept := &[]time.Duration{}
	c.sleep = func(ctx context.Context, d time.Duration) error {
		*slept = append(*slept, d)
		return ctx.Err()
	}
	return c, slept
}

func TestRequests(t *testing.T) {
	var got, key string
	c, _ := serve(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got, key = strings.TrimSpace(r.Method+" "+strings.TrimPrefix(r.URL.RequestURI(), BasePath)+" "+string(body)), r.Header.Get(IdempotencyHeader)
		if r.Header.Get("Authorization") != "Bearer secret" || r.Header.Get(ClientHeader) != "ios/1.2.0" {
			t.Errorf("%s: headers %v", got, r.Header)
		}
		_, _ = io.WriteString(w, `{}`)
	})
	ctx := t.Context()
	drop := func(_ any, err error) error { return err }
	for want, call := range map[string]func() error{
		`GET /meta`: func() error { return drop(c.Meta(ctx)) },
		`POST /auth/token {"code":"c","verifier":"v","client":"app","redirect_uri":"r"}`: func() error {
			return drop(c.ExchangeCode(ctx, TokenRequest{Code: "c", Verifier: "v", Client: ClientApp, RedirectURI: "r"}))
		},
		`POST /auth/pair {"code":"c","client":"app","device":"d"}`: func() error {
			return drop(c.Pair(ctx, PairRequest{Code: "c", Client: ClientApp, Device: "d"}))
		},
		`GET /me`:                          func() error { return drop(c.Me(ctx)) },
		`DELETE /me`:                       func() error { return c.DeleteMe(ctx) },
		`GET /me/tokens`:                   func() error { return drop(c.Tokens(ctx)) },
		`DELETE /me/tokens/current`:        func() error { return c.RevokeToken(ctx, CurrentToken) },
		`DELETE /me/devices/d%2F1`:         func() error { return c.DeleteDevice(ctx, "d/1") },
		`POST /invitations/5/accept`:       func() error { return drop(c.AcceptInvitation(ctx, "5")) },
		`POST /invitations/5/decline`:      func() error { return c.DeclineInvitation(ctx, "5") },
		`GET /workspaces/1`:                func() error { return drop(c.Workspace(ctx, "1")) },
		`GET /workspaces/1/targets`:        func() error { return drop(c.Targets(ctx, "1")) },
		`GET /workspaces/1/members`:        func() error { return drop(c.Members(ctx, "1")) },
		`DELETE /workspaces/1/members/2`:   func() error { return c.RemoveMember(ctx, "1", "2") },
		`GET /workspaces/1/hosts`:          func() error { return drop(c.Hosts(ctx, "1")) },
		`GET /workspaces/1/repositories`:   func() error { return drop(c.Repositories(ctx, "1")) },
		`GET /workspaces/1/audit?before=9`: func() error { return drop(c.Audit(ctx, "1", "9")) },
		`PUT /me/devices/d {"platform":"ios","environment":"production","push_token":"p","language":"en","events":["ended"]}`: func() error {
			return c.PutDevice(ctx, "d", Device{Platform: "ios", Environment: "production", PushToken: "p", Language: "en", Events: []string{"ended"}})
		},
		`GET /workspaces/1/builds?before=7&limit=5&mine=true&repository=3&status=queued&status=running&target=web`: func() error {
			return drop(c.Builds(ctx, "1", BuildFilter{Status: []BuildStatus{BuildQueued, BuildRunning}, RepositoryID: "3", Target: "web", Mine: true, Before: "7", Limit: 5}))
		},
		`POST /workspaces/1/builds {"repository_id":"3","ref":"main","target":"ios"} key`: func() error {
			return drop(c.StartBuild(ctx, "1", StartBuild{RepositoryID: "3", Ref: "main", Target: "ios"}, "key"))
		},
		`POST /workspaces/1/builds/batch {"repository_id":"3","ref":"v1","targets":["ios","web"]} key`: func() error {
			return drop(c.StartBuilds(ctx, "1", StartBuilds{RepositoryID: "3", Ref: "v1", Targets: []string{"ios", "web"}}, "key"))
		},
		`GET /builds/4`:         func() error { return drop(c.Build(ctx, "4")) },
		`POST /builds/4/cancel`: func() error { return drop(c.CancelBuild(ctx, "4")) },
		`POST /builds/4/retry {"same_commit":true} key`: func() error {
			return drop(c.RetryBuild(ctx, "4", RetryBuild{SameCommit: true}, "key"))
		},
		`POST /builds/4/approve {"commit_sha":"a","target":"ios","channel":"store"} key`: func() error {
			return drop(c.ApproveBuild(ctx, "4", Approval{CommitSHA: "a", Target: "ios", Channel: ChannelStore}, "key"))
		},
		`POST /builds/4/reject {"commit_sha":"a","target":"ios","channel":"","reason":"no"} key`: func() error {
			return drop(c.RejectBuild(ctx, "4", Approval{CommitSHA: "a", Target: "ios", Reason: "no"}, "key"))
		},
		`GET /builds/4/logs?after=8&wait=20`: func() error {
			return drop(c.Logs(ctx, "4", LogQuery{After: "8", Wait: time.Minute}))
		},
		`POST /builds/4/packages/6/link {"purpose":"install"}`: func() error {
			return drop(c.PackageLink(ctx, "4", "6", LinkInstall))
		},
		`PATCH /workspaces/1/members/2 {"role":"viewer"}`: func() error { return drop(c.SetMemberRole(ctx, "1", "2", RoleViewer)) },
		`POST /workspaces/1/invitations {"login":"bob","role":"admin"}`: func() error {
			return drop(c.Invite(ctx, "1", Invite{Login: "bob", Role: RoleAdmin}))
		},
		`PATCH /workspaces/1/signing {"paused":true}`:            func() error { return drop(c.SetSigning(ctx, "1", Signing{Paused: true})) },
		`GET /operator/health`:                                   func() error { return drop(c.OperatorHealth(ctx)) },
		`GET /operator/queue`:                                    func() error { return drop(c.OperatorQueue(ctx)) },
		`GET /operator/hosts`:                                    func() error { return drop(c.OperatorHosts(ctx)) },
		`GET /operator/activity`:                                 func() error { return drop(c.OperatorActivity(ctx)) },
		`POST /operator/workspaces/1/suspend {"reason":"abuse"}`: func() error { return c.SuspendWorkspace(ctx, "1", "abuse") },
		`POST /operator/workspaces/1/resume {"reason":"fixed"}`:  func() error { return c.ResumeWorkspace(ctx, "1", "fixed") },
		`PUT /operator/launches {"stopped":true,"reason":"cost"}`: func() error {
			return c.SetLaunches(ctx, Launches{Stopped: true, Reason: "cost"})
		},
	} {
		if err := call(); err != nil || strings.TrimSpace(got+" "+key) != want {
			t.Errorf("got  %s %s\nwant %s: %v", got, key, want, err)
		}
	}
}

func TestRepeats(t *testing.T) {
	gateway := func(w http.ResponseWriter) { http.Error(w, "<html>bad gateway</html>", http.StatusBadGateway) }
	drop := func(w http.ResponseWriter) {
		conn, _, _ := w.(http.Hijacker).Hijack()
		_ = conn.Close()
	}
	limited := func(seconds int) func(http.ResponseWriter) {
		return func(w http.ResponseWriter) {
			w.Header().Set("Retry-After", strconv.Itoa(seconds))
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"error":{"code":"rate_limited","message":"slow down","request_id":"r"}}`)
		}
	}
	coded := func(w http.ResponseWriter) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = io.WriteString(w, `{"error":{"code":"github_unconfirmed","message":"","request_id":"r"}}`)
	}
	read := func(c *Client) error { _, err := c.Build(t.Context(), "4"); return err }
	keyed := func(c *Client) error {
		_, err := c.RetryBuild(t.Context(), "4", RetryBuild{}, "key")
		return err
	}
	unkeyed := func(c *Client) error { _, err := c.CancelBuild(t.Context(), "4"); return err }
	for name, test := range map[string]struct {
		answer func(http.ResponseWriter)
		call   func(*Client) error
		calls  int32
	}{
		"read after a gateway error":        {gateway, read, 3},
		"read after a lost connection":      {drop, read, 3},
		"read after a short limit":          {limited(2), read, 3},
		"read after a long limit":           {limited(60), read, 1},
		"read refused by GitHub":            {coded, read, 1},
		"keyed change after a gateway":      {gateway, keyed, 3},
		"keyed change after a lost answer":  {drop, keyed, 3},
		"change without a key, gateway":     {gateway, unkeyed, 1},
		"change without a key, lost answer": {drop, unkeyed, 1},
	} {
		t.Run(name, func(t *testing.T) {
			var calls atomic.Int32
			c, slept := serve(t, func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) < attempts {
					test.answer(w)
					return
				}
				_, _ = io.WriteString(w, `{"id":"4"}`)
			})
			err := test.call(c)
			if calls.Load() != test.calls || (err == nil) != (test.calls == attempts) || len(*slept) != int(test.calls)-1 {
				t.Errorf("%d calls, slept %v, %v", calls.Load(), *slept, err)
			}
			if name == "read after a short limit" && (*slept)[0] < 2*time.Second {
				t.Errorf("Retry-After was ignored: %v", *slept)
			}
			var refused *Error
			if name == "read after a long limit" && (!errors.As(err, &refused) || refused.Code != CodeRateLimited || refused.RetryAfter != time.Minute) {
				t.Errorf("a long limit: %v", err)
			}
		})
	}
}

func TestBadAnswers(t *testing.T) {
	var status int
	var body string
	c, _ := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if status == http.StatusFound {
			w.Header().Set("Location", "/elsewhere")
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	})
	for name, test := range map[string]struct {
		status      int
		body        string
		code        Code
		unreachable bool
		unknown     bool
	}{
		"redirect":         {http.StatusFound, "", "", true, false},
		"public network":   {http.StatusOK, "<html>Sign in to the Wi-Fi</html>", "", true, true},
		"too large":        {http.StatusOK, `"` + strings.Repeat("x", maxBodyBytes) + `"`, "", true, true},
		"proxy page":       {http.StatusForbidden, "<html>blocked</html>", "", true, false},
		"server fault":     {http.StatusInternalServerError, `{"error":{"code":"internal","message":"m","request_id":"r"}}`, CodeInternal, false, true},
		"refusal":          {http.StatusForbidden, `{"error":{"code":"forbidden_role","message":"m","request_id":"r"}}`, CodeForbiddenRole, false, false},
		"other JSON error": {http.StatusForbidden, `{"error":"no"}`, "", true, false},
	} {
		status, body = test.status, test.body
		_, err := c.CancelBuild(t.Context(), "4")
		if err == nil || CodeOf(err) != test.code || Unreachable(err) != test.unreachable || Unknown(err) != test.unknown {
			t.Errorf("%s: %v (code %q, unreachable %v, unknown %v)", name, err, CodeOf(err), Unreachable(err), Unknown(err))
		}
		if err != nil && strings.Contains(err.Error(), "secret") {
			t.Errorf("%s: the error holds the token", name)
		}
	}
}

func TestTimeout(t *testing.T) {
	release := make(chan struct{})
	c, _ := serve(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	defer close(release)
	c.timeout = 20 * time.Millisecond
	if _, err := c.CancelBuild(t.Context(), "4"); !errors.Is(err, context.DeadlineExceeded) || !Unreachable(err) || !Unknown(err) {
		t.Errorf("a server that hangs: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := c.Me(ctx); !errors.Is(err, context.Canceled) || Unreachable(err) {
		t.Errorf("a cancelled call: %v", err)
	}
}

func TestFollowLogsReconnects(t *testing.T) {
	answers := []string{
		`{"lines":[{"id":"1","text":"a"}],"status":"running","next":"1","done":false}`,
		"",
		"",
		`{"lines":[{"id":"2","text":"b"}],"status":"running","next":"2","done":false}`,
		`{"lines":[],"status":"running","next":"2","done":false}`,
		`{"lines":[],"status":"succeeded","next":"2","done":true}`,
	}
	var cursors, waits []string
	c, slept := serve(t, func(w http.ResponseWriter, r *http.Request) {
		cursors, waits = append(cursors, r.URL.Query().Get("after")), append(waits, r.URL.Query().Get("wait"))
		answer := answers[len(cursors)-1]
		if answer == "" {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = io.WriteString(w, answer)
	})
	var text bytes.Buffer
	lost := 0
	err := c.FollowLogs(t.Context(), "4", "0", func(p LogPage) {
		for _, line := range p.Lines {
			text.WriteString(line.Text)
		}
	}, func(error) { lost++ })
	if err != nil || text.String() != "ab" || lost != 2 || !reflect.DeepEqual(cursors, []string{"0", "1", "1", "1", "2", "2"}) {
		t.Errorf("followed %q, lost %d, cursors %v: %v", text.String(), lost, cursors, err)
	}
	// After a loss the server is asked for an answer at once, which says that the connection is back.
	if long := strconv.Itoa(int(LongestLogWait / time.Second)); !reflect.DeepEqual(waits, []string{long, long, "", "", long, long}) {
		t.Errorf("asked the server to wait %q", waits)
	}
	if len(*slept) != 3 || (*slept)[0] != time.Second || (*slept)[1] != 2*time.Second || (*slept)[2] <= 0 {
		t.Errorf("waits between attempts: %v", *slept)
	}
}

func TestFollowLogsEnds(t *testing.T) {
	c, _ := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"error":{"code":"not_found","message":"","request_id":"r"}}`)
	})
	if err := c.FollowLogs(t.Context(), "4", "0", func(LogPage) {}, nil); CodeOf(err) != CodeNotFound {
		t.Errorf("a deleted build: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	c, _ = serve(t, func(w http.ResponseWriter, r *http.Request) { cancel() })
	if err := c.FollowLogs(ctx, "4", "0", func(LogPage) {}, nil); !errors.Is(err, context.Canceled) {
		t.Errorf("a closed page: %v", err)
	}
}

// TestUnknownOutlastsARefusal loses the answer to a change and then meets something that refuses before the API looks at the key. Whether the change was made is still not known.
func TestUnknownOutlastsARefusal(t *testing.T) {
	for name, test := range map[string]struct {
		status  int
		body    string
		unknown bool
	}{
		"rate limit":         {http.StatusTooManyRequests, `{"error":{"code":"rate_limited","message":"","request_id":"r"}}`, true},
		"proxy page":         {http.StatusForbidden, "<html>blocked</html>", true},
		"refused by the API": {http.StatusPaymentRequired, `{"error":{"code":"credits_exhausted","message":"","request_id":"r"}}`, false},
	} {
		var calls atomic.Int32
		c, _ := serve(t, func(w http.ResponseWriter, r *http.Request) {
			if calls.Add(1) == 1 {
				conn, _, _ := w.(http.Hijacker).Hijack()
				_ = conn.Close()
				return
			}
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(test.status)
			_, _ = io.WriteString(w, test.body)
		})
		_, err := c.StartBuild(t.Context(), "1", StartBuild{}, "key")
		if err == nil || calls.Load() != 2 || Unknown(err) != test.unknown || KeySettled(err) == test.unknown {
			t.Errorf("%s: %d calls, unknown %v, key settled %v: %v", name, calls.Load(), Unknown(err), KeySettled(err), err)
		}
	}
	if limited := (&Error{Status: http.StatusTooManyRequests, Code: CodeRateLimited}); KeySettled(limited) || Unknown(limited) || !KeySettled(nil) {
		t.Error("a rate limit alone changes nothing and leaves the key in use")
	}
}

func TestServes(t *testing.T) {
	m := Meta{MinimumClients: map[string]string{"ios": "1.2.0"}}
	for client, want := range map[string]bool{"ios/1.2": true, "ios/1.2.0": true, "ios/1.10.0": true, "ios/1.1.9": false, "ios/1": false, "ios/": false, "android/0.1": true, "": true} {
		if m.Serves(client) != want {
			t.Errorf("serves %q: %v", client, !want)
		}
	}
}
