package buildrunner

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
)

const (
	// claimTime is how long the runner asks for its build, and callTime how long it repeats any other request. The control plane is away for less when it restarts.
	claimTime = 5 * time.Minute
	callTime  = 10 * time.Minute
	// maxWait is the longest pause between two tries. It is far below the silence after which a build counts as lost.
	maxWait = 30 * time.Second
	// answerTime ends one try of a small request.
	answerTime = time.Minute
	// stallTime ends a transfer that does not move.
	stallTime = time.Minute
)

// controlPlane names the service in errors, which customers read.
const controlPlane = "NSGo Cloud"

var errStalled = errors.New("the connection did not move for a minute")

// newHTTPClient has no limit for a whole request, because packages take long. Its limits find a server that does not answer.
func newHTTPClient() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DialContext = (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	transport.TLSHandshakeTimeout = 10 * time.Second
	transport.ResponseHeaderTimeout = 2 * time.Minute
	return &http.Client{Transport: transport}
}

type statusError struct {
	code int
	text string
}

func (e *statusError) Error() string { return e.text }

// answered makes an error of an answer that is not a success. service names who gave it.
func answered(service string, resp *http.Response) error {
	message, _ := io.ReadAll(io.LimitReader(resp.Body, 1000))
	text := strings.TrimSpace(string(message))
	var refused cloudapi.ErrorBody
	if json.Unmarshal(message, &refused) == nil && refused.Error != nil {
		text = refused.Error.Message
	}
	return &statusError{code: resp.StatusCode, text: strings.TrimSuffix(service+" answered "+resp.Status+": "+text, ": ")}
}

// storageAnswered makes an error of a bucket's refusal. Only its code gets into the log, because S3 also quotes the signed request with the name of the bucket.
func storageAnswered(service string, resp *http.Response) error {
	var refused struct{ Code string }
	_ = xml.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&refused)
	code := resp.StatusCode
	// S3 gives up on an idle connection with 400.
	if refused.Code == "RequestTimeout" {
		code = http.StatusRequestTimeout
	}
	return &statusError{code: code, text: strings.TrimSuffix(service+" answered "+resp.Status+": "+refused.Code, ": ")}
}

func isGone(err error) bool {
	var status *statusError
	return errors.As(err, &status) && status.code == http.StatusUnauthorized
}

// permanentError is an error of a request that would fail in the same way again, although no server refused it.
type permanentError struct{ error }

func (e permanentError) Unwrap() error { return e.error }

// temporary reports whether the same request may work later: the network failed,
// or the other side had a fault.
func temporary(err error) bool {
	var status *statusError
	if errors.As(err, &status) {
		return status.code >= 500 || status.code == http.StatusTooManyRequests || status.code == http.StatusRequestTimeout
	}
	return err != nil && !errors.As(err, new(permanentError))
}

// retry repeats a request after temporary errors until the period is over. The pauses grow up to maxWait.
func retry(ctx context.Context, period time.Duration, request func() error) error {
	end := time.Now().Add(period)
	for wait := time.Second; ; wait = min(2*wait, maxWait) {
		err := request()
		if !temporary(err) || time.Now().Add(wait).After(end) {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(wait):
		}
	}
}

// watch cancels a request when its transfer does not move. The caller sends or reads the body through the function it returns, and stops the watch at the end.
func watch(ctx context.Context) (moving context.Context, through func(io.Reader) io.Reader, stop func()) {
	moving, cancel := context.WithCancelCause(ctx)
	timer := time.AfterFunc(stallTime, func() { cancel(errStalled) })
	return moving, func(r io.Reader) io.Reader { return &watched{r, timer} }, func() {
		timer.Stop()
		cancel(nil)
	}
}

type watched struct {
	io.Reader
	timer *time.Timer
}

func (w *watched) Read(p []byte) (int, error) {
	n, err := w.Reader.Read(p)
	if err != nil {
		w.timer.Stop()
	} else {
		w.timer.Reset(stallTime)
	}
	return n, err
}

// reason returns why a watched request failed, without its address: errors get into the log of the build, and an address can hold a token or name the bucket.
func reason(ctx context.Context, err error) error {
	if errors.Is(context.Cause(ctx), errStalled) {
		return errStalled
	}
	if request, ok := errors.AsType[*url.Error](err); ok {
		return request.Err
	}
	return err
}

func (r *Runner) address(path string) string { return strings.TrimRight(r.URL, "/") + path }

// post sends one message to the control plane.
func (r *Runner) post(ctx context.Context, path, token string, payload, into any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, answerTime)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.address(path), bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := r.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return answered(controlPlane, resp)
	}
	if into == nil {
		return nil
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(into)
}

// put sends a file of a known size.
func (r *Runner) put(ctx context.Context, service, address string, header map[string]string, file io.Reader, size int64) error {
	ctx, through, stop := watch(ctx)
	defer stop()
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, address, io.NopCloser(through(file)))
	if err != nil {
		return err
	}
	req.ContentLength = size
	if size == 0 {
		req.Body = http.NoBody
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	for name, value := range header {
		req.Header.Set(name, value)
	}
	resp, err := r.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("%s: %w", service, reason(ctx, err))
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 == 2 {
		return nil
	}
	if service == controlPlane {
		return answered(service, resp)
	}
	return storageAnswered(service, resp)
}
