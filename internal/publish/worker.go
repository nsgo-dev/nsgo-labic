package publish

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

// Job contains a single owner's authorization and a short-lived package link. Never log the response body.
type Job struct {
	ID                   int64
	App, Target, Version string
	UploadNumber         string
	Auth                 Authorization
	Package              cloudapi.PackageLink
}

type Request struct {
	Target, App string
	CanUpload   bool
	ID          int64
	State       string
}

type Worker struct {
	URL, Token, App, Target, Tool string
}

var publisherHTTP = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func (w Worker) Serve(ctx context.Context, once bool) error {
	u, err := url.Parse(w.URL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || w.App == "" || len(w.Token) < 32 || w.Tool == "" || w.Target != "ios" && w.Target != "android_arm64" {
		return errors.New("provide an HTTPS server, app, target, tool and dedicated publisher token")
	}
	for {
		if err := w.run(ctx); err != nil {
			if once {
				return err
			}
			if ctx.Err() == nil {
				slog.Error("publisher sync failed", "error", err)
			}
		}
		if once {
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(15 * time.Second):
		}
	}
}

func (w Worker) post(ctx context.Context, path string, req Request) (Job, error) {
	raw, err := json.Marshal(req)
	if err != nil {
		return Job{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(w.URL, "/")+"/publish/"+path, bytes.NewReader(raw))
	if err != nil {
		return Job{}, errors.New("invalid control plane address")
	}
	r.Header.Set("Authorization", "Bearer "+w.Token)
	r.Header.Set("Content-Type", "application/json")
	resp, err := publisherHTTP.Do(r)
	if err != nil {
		return Job{}, errors.New("could not reach the publisher endpoint")
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNoContent {
		return Job{}, nil
	}
	if path != "claim" || resp.StatusCode != http.StatusOK {
		return Job{}, fmt.Errorf("publisher %s returned HTTP %d", path, resp.StatusCode)
	}
	var job Job
	if json.NewDecoder(io.LimitReader(resp.Body, 256<<10)).Decode(&job) != nil || job.ID <= 0 || job.App != w.App || job.Target != w.Target {
		return Job{}, errors.New("invalid publisher assignment")
	}
	return job, nil
}

func (w Worker) run(ctx context.Context) error {
	req := Request{App: w.App, Target: w.Target, CanUpload: w.Target == "ios"}
	job, err := w.post(ctx, "claim", req)
	if err != nil || job.ID == 0 {
		return err
	}
	work, cancel := context.WithTimeout(ctx, 90*time.Minute)
	defer cancel()
	state, err := job.submit(work, w.Tool)
	req.ID, req.State = job.ID, state
	save, stop := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer stop()
	// Retry only the receipt. Replaying the store call after a transport failure could submit twice.
	var finishErr error
	for range 3 {
		if _, finishErr = w.post(save, "finish", req); finishErr == nil {
			break
		}
		select {
		case <-save.Done():
			return save.Err()
		case <-time.After(time.Second):
		}
	}
	slog.Info("store job finished", "build", job.ID, "state", state)
	return errors.Join(err, finishErr)
}

func (j Job) submit(ctx context.Context, tool string) (string, error) {
	ext := ".ipa"
	if j.Target == "android_arm64" {
		ext = ".aab"
	}
	key, err := NormalizeKey(j.Target, j.Auth.Key)
	if err != nil {
		return "failed", errors.New("invalid publishing key")
	}
	j.Auth.Key = key
	tr := store.BuildTrigger{Target: j.Target, StoreApp: j.App, Pattern: "v*"}
	art := store.BuildArtifact{Name: "app" + ext, Size: j.Package.Size, SHA256: j.Package.SHA256, ExpiresAt: j.Package.ExpiresAt}
	return submitAuthorized(ctx, tool, download(j.Package.URL), []store.BuildArtifact{art}, tr, "v"+j.Version, j.Auth, j.UploadNumber)
}

type download string

func (d download) Open(ctx context.Context, _ string) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, string(d), nil)
	if err != nil || req.URL.Scheme != "https" || req.URL.Hostname() == "" || req.URL.User != nil {
		return nil, errors.New("invalid package address")
	}
	resp, err := publisherHTTP.Do(req)
	if err != nil {
		return nil, errors.New("could not download package")
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, errors.New("package unavailable")
	}
	return resp.Body, nil
}
