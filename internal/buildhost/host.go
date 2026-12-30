package buildhost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Driver makes disposable machines.
type Driver interface {
	// Run creates the machine, runs its build and tries to destroy it before it
	// returns, also when ctx ends early.
	Run(ctx context.Context, m Machine) error
	// Destroy removes a machine. One that does not exist is not an error.
	Destroy(ctx context.Context, id string) error
	// Clean destroys machines that an earlier process left behind.
	Clean(ctx context.Context) error
}

// machineOverhead is the time a machine gets on top of its build, to boot, to be
// destroyed and to wait for a control plane that restarts.
const machineOverhead = 30 * time.Minute

// machinePrefix starts the name of every machine. Clean removes only these.
const machinePrefix = "labic-build-"

var machineIDPattern = regexp.MustCompile(`^` + machinePrefix + `[0-9]+-[A-Za-z0-9]+$`)

// ErrRevoked reports that the control plane no longer accepts the host.
var ErrRevoked = errors.New("buildhost: the host token is not valid")

type Host struct {
	URL      string
	Token    string
	Version  string
	Slots    int
	Interval time.Duration
	Driver   Driver
	HTTP     *http.Client
}

// destroy repeats until the machine is gone, because it holds a customer's code.
// After ctx ends it tries once more; the next start removes what is left.
func (h *Host) destroy(ctx context.Context, id string) {
	for wait := time.Second; ; wait = min(2*wait, time.Minute) {
		attempt, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTime)
		err := h.Driver.Destroy(attempt, id)
		cancel()
		if err == nil {
			return
		}
		slog.Error("destroy machine failed", "machine", id, "error", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// Serve runs machines until ctx ends or the host is revoked. It returns after
// it stopped every machine.
func (h *Host) Serve(ctx context.Context) error {
	if err := h.Driver.Clean(ctx); err != nil {
		return fmt.Errorf("remove old machines: %w", err)
	}
	ctx, quit := context.WithCancel(ctx)
	machines := map[string]context.CancelFunc{}
	done := make(chan string)
	ended := []string{}
	finish := func(id string) {
		delete(machines, id)
		ended = append(ended, id)
	}
	defer func() {
		quit()
		for len(machines) > 0 {
			finish(<-done)
		}
	}()
	ticker := time.NewTicker(h.Interval)
	defer ticker.Stop()
	for {
		running := []string{}
		for id := range machines {
			running = append(running, id)
		}
		resp, err := h.sync(ctx, SyncRequest{Version: h.Version, Slots: h.Slots, Running: running, Ended: ended})
		switch {
		case errors.Is(err, ErrRevoked):
			return err
		case err != nil:
			// Machines keep running: a build reports to the control plane itself.
			if ctx.Err() == nil {
				slog.Warn("sync with the control plane failed", "error", err)
			}
		default:
			ended = ended[:0]
			for _, id := range resp.Stop {
				if stop := machines[id]; stop != nil {
					slog.Info("stopping machine", "machine", id)
					stop()
				}
			}
			for _, m := range resp.Launch {
				if !machineIDPattern.MatchString(m.ID) || machines[m.ID] != nil {
					slog.Error("ignored a machine with an invalid name", "machine", m.ID)
					continue
				}
				machineCtx, stop := context.WithTimeout(ctx, time.Duration(m.MaxMinutes)*time.Minute+machineOverhead)
				machines[m.ID] = stop
				go func() {
					defer func() { done <- m.ID }()
					defer stop()
					slog.Info("starting machine", "machine", m.ID)
					err := h.Driver.Run(machineCtx, m)
					// The machine counts as running until it is gone.
					h.destroy(ctx, m.ID)
					if err != nil {
						slog.Error("machine failed", "machine", m.ID, "error", err)
						return
					}
					slog.Info("machine ended", "machine", m.ID)
				}()
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case id := <-done:
			finish(id)
		case <-ticker.C:
		}
	}
}

func (h *Host) sync(ctx context.Context, req SyncRequest) (SyncResponse, error) {
	req.Ended = slices.Clone(req.Ended)
	body, err := json.Marshal(req)
	if err != nil {
		return SyncResponse{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	post, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(h.URL, "/")+SyncPath, bytes.NewReader(body))
	if err != nil {
		return SyncResponse{}, err
	}
	post.Header.Set("Authorization", "Bearer "+h.Token)
	post.Header.Set("Content-Type", "application/json")
	resp, err := h.HTTP.Do(post)
	if err != nil {
		return SyncResponse{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		return SyncResponse{}, ErrRevoked
	}
	if resp.StatusCode != http.StatusOK {
		return SyncResponse{}, fmt.Errorf("the control plane answered %s", resp.Status)
	}
	var out SyncResponse
	err = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out)
	return out, err
}
