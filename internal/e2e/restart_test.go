//go:build e2e

package e2e

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/buildrunner"
	"github.com/nsgo-dev/nsgo-labic/internal/server"
)

// downtime is how long the control plane is away in each restart.
const downtime = 5 * time.Second

// front stands for the process of the control plane. It stops in the middle of one request of each kind and starts again with the same database.
type front struct {
	start func() (*server.Server, error)
	// ready lets the requests of build machines in, so that no restart meets the browser of the test.
	ready chan struct{}

	mu   sync.Mutex
	app  *server.Server
	down bool
	// before and after are the requests that are still to be lost, before and after the control plane has handled them.
	before, after []string
	err           error
}

func newFront(start func() (*server.Server, error), direct bool) (*front, error) {
	app, err := start()
	upload := buildrunner.ArtifactPath
	if direct {
		upload = buildrunner.CommitPath
	}
	return &front{
		start: start, app: app, ready: make(chan struct{}),
		before: []string{buildrunner.LogsPath, buildrunner.UploadPath},
		after:  []string{buildrunner.ClaimPath, buildrunner.StartPath, upload, buildrunner.FinishPath},
	}, err
}

func (f *front) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/api/v1/builds/") {
		<-f.ready
	}
	take := func(paths *[]string) bool {
		i := slices.Index(*paths, r.URL.Path)
		if i < 0 {
			return false
		}
		*paths = slices.Delete(*paths, i, i+1)
		return true
	}
	f.mu.Lock()
	if f.down {
		f.mu.Unlock()
		panic(http.ErrAbortHandler)
	}
	app, before := f.app, take(&f.before)
	after := !before && take(&f.after)
	f.mu.Unlock()
	if !before && !after {
		app.Handler().ServeHTTP(w, r)
		return
	}
	if after {
		app.Handler().ServeHTTP(httptest.NewRecorder(), r)
	}
	f.restart()
	panic(http.ErrAbortHandler)
}

func (f *front) restart() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.down = true
	old := f.app
	time.AfterFunc(downtime, func() {
		// A real process would be gone, and this one must not start a machine beside the next.
		old.WaitIdle(context.Background())
		app, err := f.start()
		f.mu.Lock()
		defer f.mu.Unlock()
		f.app, f.down, f.err = app, err != nil, err
	})
}

// running returns the process, or nil while it is away.
func (f *front) running(t *testing.T) *server.Server {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		t.Fatal(f.err)
	}
	if f.down {
		return nil
	}
	return f.app
}

// left returns the requests that no restart has met.
func (f *front) left() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append(slices.Clone(f.before), f.after...)
}
