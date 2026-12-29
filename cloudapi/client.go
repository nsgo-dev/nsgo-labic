package cloudapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

const (
	// ClientHeader names the client and its version, such as "ios/1.2.0".
	ClientHeader = "NSGo-Cloud-Client"
	// IdempotencyHeader carries the key that makes a repeated change happen once.
	IdempotencyHeader = "Idempotency-Key"

	attempts = 3
	// longestWait is how long a call waits for a rate limit to pass instead of returning the refusal.
	longestWait  = 5 * time.Second
	maxBodyBytes = 8 << 20
)

// Options configure a Client.
type Options struct {
	Token string
	// Name goes into ClientHeader.
	Name string
	// Transport is http.DefaultTransport when nil.
	Transport http.RoundTripper
	// Timeout limits each attempt, 15 seconds when zero. Waiting for log lines adds to it.
	Timeout time.Duration
}

// Client calls the API of one server. Its methods may run at the same time.
//
// Reads, and changes with an idempotency key, are repeated after a lost connection, a gateway error or a short rate limit. Other changes are sent once.
type Client struct {
	server  string
	token   string
	name    string
	timeout time.Duration
	http    *http.Client
	sleep   func(context.Context, time.Duration) error
}

// New returns a client for an address that ParseServer returned.
func New(server string, o Options) *Client {
	if o.Timeout == 0 {
		o.Timeout = 15 * time.Second
	}
	return &Client{
		server: server, token: o.Token, name: o.Name, timeout: o.Timeout, sleep: sleep,
		http: &http.Client{
			Transport: o.Transport,
			// The API never redirects, and following one could send the token elsewhere.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

// Server returns the address the client calls.
func (c *Client) Server() string { return c.server }

type call struct {
	method string
	path   string
	query  url.Values
	body   any
	key    string
	// wait is how long the server may hold the request on purpose.
	wait time.Duration
	// once turns repeats off, for a caller that repeats by itself.
	once bool
}

func (r call) repeatable() bool { return !r.once && (r.method == http.MethodGet || r.key != "") }

// path joins and escapes the segments of a route.
func path(segments ...string) string {
	var b bytes.Buffer
	for _, segment := range segments {
		b.WriteString("/" + url.PathEscape(segment))
	}
	return b.String()
}

func send[T any](ctx context.Context, c *Client, r call) (T, error) {
	var body []byte
	if r.body != nil {
		var err error
		if body, err = json.Marshal(r.body); err != nil {
			return *new(T), err
		}
	}
	var unknown error
	for attempt := 1; ; attempt++ {
		out, err := try[T](ctx, c, r, body)
		if err == nil {
			return out, nil
		}
		if Unknown(err) {
			unknown = err
		} else if unknown != nil && !KeySettled(err) {
			// This refusal says nothing about the attempt before it, which may have made the change.
			return out, unknown
		}
		wait, again := retryAfter(err, attempt)
		if !again || !r.repeatable() || attempt == attempts || ctx.Err() != nil {
			return out, err
		}
		if c.sleep(ctx, wait) != nil {
			return out, err
		}
	}
}

// retryAfter says whether repeating a call may help, and when.
func retryAfter(err error, attempt int) (time.Duration, bool) {
	backoff := 250 * time.Millisecond << (2 * (attempt - 1))
	backoff += rand.N(backoff / 2)
	var refused *Error
	if !errors.As(err, &refused) {
		return backoff, true
	}
	switch refused.Status {
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		// A refusal of the API itself, such as github_unconfirmed, does not pass by itself.
		return max(backoff, refused.RetryAfter), (refused.Code == "" || refused.Code == CodeInternal) && refused.RetryAfter <= longestWait
	case http.StatusTooManyRequests:
		return max(backoff, refused.RetryAfter), refused.RetryAfter <= longestWait
	}
	return 0, false
}

func try[T any](ctx context.Context, c *Client, r call, body []byte) (T, error) {
	var out T
	ctx, cancel := context.WithTimeout(ctx, c.timeout+r.wait)
	defer cancel()
	address := c.server + BasePath + r.path
	if len(r.query) > 0 {
		address += "?" + r.query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, r.method, address, bytes.NewReader(body))
	if err != nil {
		return out, err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.name != "" {
		req.Header.Set(ClientHeader, c.name)
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	if r.key != "" {
		req.Header.Set(IdempotencyHeader, r.key)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return out, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes+1))
	if err != nil {
		return out, err
	}
	if len(data) > maxBodyBytes {
		return out, fmt.Errorf("cloudapi: the answer to %s %s is too large", r.method, r.path)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return out, refusal(resp, data)
	}
	if _, empty := any(out).(struct{}); empty {
		return out, nil
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return *new(T), fmt.Errorf("cloudapi: read the answer to %s %s: %w", r.method, r.path, err)
	}
	return out, nil
}

// refusal reads an error answer. One without the API's JSON comes from something in between and keeps an empty code.
func refusal(resp *http.Response, data []byte) *Error {
	var body ErrorBody
	if json.Unmarshal(data, &body) != nil || body.Error == nil {
		body.Error = &Error{}
	}
	body.Error.Status = resp.StatusCode
	if seconds, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && seconds > 0 {
		body.Error.RetryAfter = time.Duration(seconds) * time.Second
	}
	return body.Error
}

func sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// All goes through a list from its newest item, loading one page after another:
//
//	for build, err := range cloudapi.All(ctx, func(ctx context.Context, before string) (cloudapi.Page[cloudapi.Build], error) {
//		return client.Builds(ctx, workspace, cloudapi.BuildFilter{Before: before})
//	}) { ... }
//
// It ends after the first error.
func All[T any](ctx context.Context, load func(ctx context.Context, before string) (Page[T], error)) iter.Seq2[T, error] {
	return func(yield func(T, error) bool) {
		before := ""
		for {
			page, err := load(ctx, before)
			if err != nil {
				yield(*new(T), err)
				return
			}
			for _, item := range page.Items {
				if !yield(item, nil) {
					return
				}
			}
			if page.Next == "" || page.Next == before {
				return
			}
			before = page.Next
		}
	}
}
