// Package logging writes the control plane's log for machines that read it: as JSON or text, with the ids of the request and the build that a line is about, and without secrets.
package logging

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"regexp"
	"sync/atomic"
)

const (
	JSON = "json"
	Text = "text"
)

const removed = "[removed]"

// NewHandler returns the handler for a format, JSON or Text.
func NewHandler(w io.Writer, format string) slog.Handler {
	options := &slog.HandlerOptions{ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr { return clean(a) }}
	if format == JSON {
		return handler{slog.NewJSONHandler(w, options)}
	}
	return handler{slog.NewTextHandler(w, options)}
}

// handler adds the ids in the context to a line that does not have them.
type handler struct{ slog.Handler }

func (h handler) Handle(ctx context.Context, record slog.Record) error {
	if scope, ok := ctx.Value(scopeKey{}).(*scope); ok {
		has := func(key string) bool {
			found := false
			record.Attrs(func(a slog.Attr) bool { found = a.Key == key; return !found })
			return found
		}
		record = record.Clone()
		if scope.request != "" && !has("request") {
			record.AddAttrs(slog.String("request", scope.request))
		}
		if build := scope.build.Load(); build != 0 && !has("build") {
			record.AddAttrs(slog.Int64("build", build))
		}
	}
	return h.Handler.Handle(ctx, record)
}

func (h handler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return handler{h.Handler.WithAttrs(attrs)}
}
func (h handler) WithGroup(name string) slog.Handler { return handler{h.Handler.WithGroup(name)} }

type scopeKey struct{}

// scope is what the lines of one request or one piece of work have in common.
type scope struct {
	request string
	build   atomic.Int64
}

// WithRequest gives the lines of a request its id.
func WithRequest(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, scopeKey{}, &scope{request: id})
}

// WithBuild gives the lines of work for a build its id.
func WithBuild(ctx context.Context, id int64) context.Context {
	next := &scope{request: RequestID(ctx)}
	next.build.Store(id)
	return context.WithValue(ctx, scopeKey{}, next)
}

// NoteBuild names the build that a request turned out to be about. It does nothing outside a request.
func NoteBuild(ctx context.Context, id int64) {
	if scope, ok := ctx.Value(scopeKey{}).(*scope); ok {
		scope.build.Store(id)
	}
}

// RequestID returns the id of the request, or an empty text outside one.
func RequestID(ctx context.Context) string {
	if scope, ok := ctx.Value(scopeKey{}).(*scope); ok {
		return scope.request
	}
	return ""
}

func clean(a slog.Attr) slog.Attr {
	if secretName.MatchString(a.Key) {
		a.Value = slog.StringValue(removed)
		return a
	}
	switch a.Value.Kind() {
	case slog.KindString:
		a.Value = slog.StringValue(Clean(a.Value.String()))
	case slog.KindAny:
		switch value := a.Value.Any().(type) {
		case *slog.Source:
		case error:
			a.Value = slog.StringValue(Clean(value.Error()))
		default:
			// The handlers would write the fields of a value as they are.
			a.Value = slog.StringValue(Clean(fmt.Sprintf("%+v", value)))
		}
	}
	return a
}

// secretName matches the names of attributes whose value is never written.
var secretName = regexp.MustCompile(`(?i)token|secret|password|passwd|signature|credential|authorization|cookie|private_?key|api_?key|access_?key`)

// secrets are what a text can hold that must not reach the log, and what stays of it.
var secrets = []struct {
	find *regexp.Regexp
	keep string
}{
	{regexp.MustCompile(`-----BEGIN [A-Z ]+-----[^-]*(?:-----END [A-Z ]+-----)?`), removed},
	// The query of a URL or a path can sign a download or hold a code. So can what follows a #.
	{regexp.MustCompile(`(/[^\s"'<>\\?#]*)\?[^\s"'<>\\]+`), "$1?" + removed},
	{regexp.MustCompile(`\?[^\s"'<>\\=?]+=[^\s"'<>\\]*`), "?" + removed},
	{regexp.MustCompile(`(/[^\s"'<>\\?#]*)#[^\s"'<>\\=]*=[^\s"'<>\\]*`), "$1#" + removed},
	{regexp.MustCompile(`://[^\s/@"'<>]+@`), "://" + removed + "@"},
	{regexp.MustCompile(`(?i)\b((?:set-)?cookie|(?:proxy-)?authorization|x-amz-[a-z0-9-]+): *[^\r\n"]+`), "$1: " + removed},
	{regexp.MustCompile(`(?i)\b(bearer|basic) +[A-Za-z0-9._~+/=-]{8,}`), "$1 " + removed},
	{regexp.MustCompile(`\b(?:gh[a-z]_|github_pat_|[rsp]k_(?:live|test)_|whsec_|nsgocloud_|AKIA|ya29\.)[A-Za-z0-9._-]+`), removed},
	{regexp.MustCompile(`\beyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]*`), removed},
	// XML of the bucket, which repeats the request that it refuses.
	{regexp.MustCompile(`(?i)<([a-z]*(?:signature|accesskeyid|stringtosign|canonicalrequest|token)[a-z]*)>[^<]*`), "<$1>" + removed},
	{regexp.MustCompile(`(?i)(\\?"[a-z0-9_-]*(?:token|secret|password|signature|credential|cookie|private_?key|api_?key|access_?key)[a-z0-9_-]*\\?" *: *\\?")[^"\\]*`), "$1" + removed},
	{regexp.MustCompile(`(?i)\b([a-z0-9_-]*(?:token|secret|password|passwd|signature|credential|cookie|session|csrf|private_?key|api_?key|access_?key)[a-z0-9_-]*)([=:])[^\s"'&,;{}]+`), "$1$2" + removed},
}

// Clean removes query strings and secrets from a text and keeps the rest.
func Clean(text string) string {
	for _, secret := range secrets {
		text = secret.find.ReplaceAllString(text, secret.keep)
	}
	return text
}
