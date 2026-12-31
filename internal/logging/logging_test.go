package logging

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"testing"
)

func TestCleanRemovesSecrets(t *testing.T) {
	const secret = "s3cr3tVALUE"
	signed := "https://bucket.example/packages/1/app.dmg?X-Amz-Credential=AKIAEXAMPLE&X-Amz-Signature=" + secret
	for _, text := range []string{
		signed,
		"Get \"" + signed + "\": dial tcp: lookup bucket.example: no such host",
		(&url.Error{Op: "Put", URL: signed, Err: errors.New("EOF")}).Error(),
		fmt.Errorf("store package: %w", &url.Error{Op: "Get", URL: "/builds/1/packages/2?token=" + secret, Err: errors.New("EOF")}).Error(),
		"GET /auth/callback?code=" + secret + "&state=x HTTP/1.1",
		"?code=" + secret,
		"GET /download?" + secret + " HTTP/1.1",
		"open https://cloud.example/pair#code=" + secret,
		"dial https://user:" + secret + "@proxy.example:3128/",
		"postgres://labic:" + secret + "@db/labic?sslmode=disable",
		"Authorization: Bearer " + secret,
		"authorization: token " + secret,
		"Cookie: labic_session=" + secret + "; other=1",
		"Set-Cookie: labic_session=" + secret,
		"the header was bearer " + secret + "xyz",
		"token ghs_" + secret + " expired",
		"key sk_live_" + secret,
		"key AKIA" + secret,
		"jwt eyJhbGciOi.eyJpc3MiOi." + secret,
		"-----BEGIN PRIVATE KEY-----\n" + secret + "\n-----END PRIVATE KEY-----",
		"-----BEGIN RSA PRIVATE KEY-----\n" + secret,
		`<Error><Code>SignatureDoesNotMatch</Code><StringToSign>` + secret + `</StringToSign></Error>`,
		`oauth2: 400 {"error":"invalid","refresh_token":"` + secret + `"}`,
		`answer "{\"access_token\":\"` + secret + `\"}"`,
		"grant_type=x&client_secret=" + secret + "&code=1",
		"password=" + secret,
	} {
		if got := Clean(text); strings.Contains(got, secret) {
			t.Errorf("%q becomes %q", text, got)
		}
	}
}

func TestCleanKeepsTheRest(t *testing.T) {
	for _, text := range []string{
		"build 7 ended: exit status 1",
		"Get \"https://api.github.com/repos/acme/one/commits/main\": context deadline exceeded",
		"connect to 10.0.0.1:5432 failed: connection refused",
		"no space left on device (/var/lib/labic/packages/1/2)",
		"POST /workspaces/{w}/builds",
		"What now? Nothing.",
		"issue nsgo-dev/nsgo#12",
		"2 tokens were deleted",
	} {
		if got := Clean(text); got != text {
			t.Errorf("%q becomes %q", text, got)
		}
	}
	if got := Clean("Get \"https://bucket.example/app.dmg?sig=1\": EOF"); got != "Get \"https://bucket.example/app.dmg?[removed]\": EOF" {
		t.Errorf("the address of a failed download becomes %q", got)
	}
}

type account struct {
	Name     string
	Password string
}

func TestHandlerCleansEveryKindOfValue(t *testing.T) {
	const secret = "s3cr3tVALUE"
	for _, format := range []string{JSON, Text} {
		var out bytes.Buffer
		log := slog.New(NewHandler(&out, format)).With("url", "https://x.example/?key="+secret)
		log.Error("get https://x.example/a?sig="+secret,
			"error", fmt.Errorf("upload: %w", &url.Error{Op: "Put", URL: "https://x.example/b?sig=" + secret, Err: errors.New("EOF")}),
			"session_token", secret,
			"value", account{"a", secret}, "pointer", &account{"b", secret},
			slog.Group("request", "cookie", secret, "body", []byte(`{"password":"`+secret+`"}`)),
		)
		if strings.Contains(out.String(), secret) {
			t.Errorf("%s: %s", format, out.String())
		}
		if !strings.Contains(out.String(), "EOF") || !strings.Contains(out.String(), "https://x.example/b?[removed]") {
			t.Errorf("%s: the error is gone: %s", format, out.String())
		}
	}
}

func TestHandlerAddsIDs(t *testing.T) {
	var out bytes.Buffer
	log := slog.New(NewHandler(&out, JSON))
	last := func() map[string]any {
		t.Helper()
		defer out.Reset()
		if n := strings.Count(out.String(), `"build"`); n > 1 {
			t.Errorf("%d builds in one line", n)
		}
		entry := map[string]any{}
		if err := json.Unmarshal(out.Bytes(), &entry); err != nil {
			t.Fatalf("%v: %s", err, out.String())
		}
		return entry
	}
	want := func(what string, request, build any) {
		t.Helper()
		if entry := last(); entry["request"] != request || entry["build"] != build {
			t.Errorf("%s: request %v and build %v, want %v and %v", what, entry["request"], entry["build"], request, build)
		}
	}
	ctx := WithRequest(t.Context(), "r1")
	log.InfoContext(ctx, "x")
	want("a request", "r1", nil)
	NoteBuild(ctx, 7)
	log.InfoContext(ctx, "x")
	want("a request about a build", "r1", 7.0)
	log.InfoContext(ctx, "x", "build", 8)
	want("a line with its own build", "r1", 8.0)
	log.InfoContext(WithBuild(ctx, 9), "x")
	want("work for a build in a request", "r1", 9.0)
	log.InfoContext(ctx, "x")
	want("the request after that work", "r1", 7.0)
	log.InfoContext(WithBuild(t.Context(), 9), "x")
	want("work for a build", nil, 9.0)
	log.Info("x")
	want("other work", nil, nil)
	NoteBuild(t.Context(), 1)
}
