package buildrunner

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
)

// relay is how git, git-lfs and the go command reach repositories on GitHub. They speak to it on the loopback interface, and it adds the token on the way to GitHub. None of them ever has the token, so no address, setting or file of a repository can lead it anywhere else, and none of them can leave it behind.
type relay struct {
	// base is the address of the relay, with a slash at the end. Its path is secret, because other users of the computer can connect to it too.
	base string
	// github is the address that stands behind base, and token opens the repositories in covered there. Their names are in lowercase.
	github  *url.URL
	token   string
	covered map[string]bool
	server  *http.Server

	// mu guards covered and failed, which is why the last request failed.
	mu     sync.Mutex
	failed error
}

func (r *relay) covers(name string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.covered[strings.ToLower(name)]
}

// relayPath is what the relay forwards: the reading half of Git's protocol, and the request for the addresses of files in Git LFS.
var relayPath = regexp.MustCompile(`^([A-Za-z0-9_-]+/[A-Za-z0-9._-]+?)(?:\.git)?/(info/refs|git-upload-pack|info/lfs/objects/batch)$`)

// relayHeaders of a request go on to GitHub. An authorization that git found elsewhere does not.
var relayHeaders = []string{"Accept", "Accept-Encoding", "Content-Encoding", "Content-Type", "Git-Protocol", "User-Agent"}

func newRelay(hc *http.Client, spec Spec) (*relay, error) {
	github, err := url.Parse(strings.TrimRight(cmp.Or(spec.GitHub, "https://github.com"), "/"))
	if err != nil {
		return nil, err
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listen for git: %w", err)
	}
	prefix := "/" + rand.Text() + "/"
	r := &relay{base: "http://" + listener.Addr().String() + prefix, github: github, token: spec.SourceToken, covered: map[string]bool{}}
	for _, name := range append([]string{spec.Repository}, spec.Repositories...) {
		r.covered[strings.ToLower(name)] = true
	}
	r.server = &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.StripPrefix(prefix, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if !forwarded(req) {
			http.NotFound(w, req)
			return
		}
		ctx, through, stop := watch(req.Context())
		defer stop()
		(&httputil.ReverseProxy{
			Transport: hc.Transport,
			Rewrite:   r.rewrite,
			ModifyResponse: func(resp *http.Response) error {
				resp.Body = &reported{Reader: through(resp.Body), Closer: resp.Body, fail: func(err error) { r.broke(ctx, err) }}
				return r.check(relayPath.FindStringSubmatch(req.URL.EscapedPath())[1], resp)
			},
			ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
				r.broke(ctx, err)
				w.WriteHeader(http.StatusBadGateway)
			},
		}).ServeHTTP(w, req.WithContext(ctx))
	}))}
	go r.server.Serve(listener)
	return r, nil
}

func (r *relay) close() { r.server.Close() }

// forwarded reports whether a request only reads, and names a repository in a way that nothing between here and GitHub can take for another one.
func forwarded(req *http.Request) bool {
	match := relayPath.FindStringSubmatch(req.URL.EscapedPath())
	if match == nil || strings.HasSuffix(match[1], "/.") || strings.HasSuffix(match[1], "/..") {
		return false
	}
	if match[2] == "info/refs" {
		return req.Method == http.MethodGet && req.URL.RawQuery == "service=git-upload-pack"
	}
	return req.Method == http.MethodPost && req.URL.RawQuery == ""
}

func (r *relay) rewrite(p *httputil.ProxyRequest) {
	match := relayPath.FindStringSubmatch(p.In.URL.EscapedPath())
	p.Out.URL.Scheme, p.Out.URL.Host, p.Out.Host = r.github.Scheme, r.github.Host, r.github.Host
	p.Out.URL.Path, p.Out.URL.RawPath = r.github.Path+"/"+match[1]+".git/"+match[2], ""
	header := http.Header{}
	for _, name := range relayHeaders {
		if values := p.In.Header.Values(name); len(values) > 0 {
			header[http.CanonicalHeaderKey(name)] = values
		}
	}
	p.Out.Header = header
	if r.covers(match[1]) {
		p.Out.SetBasicAuth("x-access-token", r.token)
	}
}

// check remembers a refusal of the repository name, because git and the go command only show parts of it.
func (r *relay) check(name string, resp *http.Response) error {
	resp.Header.Del("WWW-Authenticate")
	resp.Header.Del("Set-Cookie")
	switch {
	case resp.StatusCode/100 == 2:
		return nil
	case resp.StatusCode/100 == 3:
		// GitHub sends the requests for a repository with a new name there. The next request goes through the relay again.
		target, err := resp.Location()
		if err != nil || target.Scheme != r.github.Scheme || target.Host != r.github.Host {
			return permanentError{errors.New("GitHub leads to another server")}
		}
		resp.Header.Set("Location", r.base+strings.TrimPrefix(target.RequestURI(), r.github.Path+"/"))
		if match := relayPath.FindStringSubmatch(strings.TrimPrefix(target.EscapedPath(), r.github.Path+"/")); match != nil && r.covers(name) {
			r.mu.Lock()
			r.covered[strings.ToLower(match[1])] = true
			r.mu.Unlock()
		}
		return nil
	}
	switch covered := r.covers(name); {
	case !covered && (resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusNotFound):
		r.fail(permanentError{fmt.Errorf("%s does not exist, or is private and not open to builds of this repository. An admin who can read it on GitHub can allow it on the Workspace page, under Private code from other repositories", name)})
		// Without this, git would ask for a password.
		resp.StatusCode, resp.Status = http.StatusNotFound, "404 Not Found"
	default:
		r.fail(fmt.Errorf("read %s: %w", name, answered("GitHub", resp)))
		resp.Body.Close()
		resp.Body = http.NoBody
		resp.ContentLength = 0
		resp.Header.Del("Content-Length")
	}
	return nil
}

// reported tells why a transfer broke off.
type reported struct {
	io.Reader
	io.Closer
	fail func(error)
}

func (b *reported) Read(p []byte) (int, error) {
	n, err := b.Reader.Read(p)
	if err != nil && err != io.EOF {
		b.fail(err)
	}
	return n, err
}

// broke remembers why a request got no whole answer. That git stopped listening is no reason.
func (r *relay) broke(ctx context.Context, err error) {
	if err = reason(ctx, err); err == errStalled || !errors.Is(err, context.Canceled) {
		r.fail(fmt.Errorf("read from GitHub: %w", err))
	}
}

func (r *relay) fail(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.failed = err
}

// failure returns why the last request failed, and forgets it.
func (r *relay) failure() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	err := r.failed
	r.failed = nil
	return err
}

// env makes git, and everything that runs git, use the relay and nothing else that could hold or ask for a credential. It is for the time before the token is revoked only.
func (r *relay) env() []string {
	config := [][2]string{
		{"core.hooksPath", os.DevNull},
		// An empty name removes the helpers that were set before it.
		{"credential.helper", ""},
		{"gc.auto", "0"},
		{"maintenance.auto", "false"},
		// A transfer from another server that does not move ends too. The relay watches its own for a minute.
		{"http.lowSpeedLimit", "1"},
		{"http.lowSpeedTime", "120"},
		// Every other address is reached over TLS, so the only plain address is that of the relay.
		{"url.https://.insteadOf", "http://"},
	}
	for _, address := range []string{"https://github.com/", "http://github.com/", "git://github.com/", "ssh://git@github.com/", "git@github.com:"} {
		config = append(config, [2]string{"url." + r.base + ".insteadOf", address})
	}
	env := []string{
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_TERMINAL_PROMPT=0", "GIT_ALLOW_PROTOCOL=http:https",
		fmt.Sprintf("GIT_CONFIG_COUNT=%d", len(config)),
	}
	for i, setting := range config {
		env = append(env, fmt.Sprintf("GIT_CONFIG_KEY_%d=%s", i, setting[0]), fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", i, setting[1]))
	}
	return env
}
