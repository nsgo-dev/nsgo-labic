package githubclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
)

var (
	// ErrRunnerBusy reports a runner that GitHub does not remove because it runs a job.
	ErrRunnerBusy = errors.New("the runner is running a job")
	// ErrGone reports a runner, a job or a repository that GitHub does not have.
	ErrGone = errors.New("github: not found")
)

// JITRunner is a new registration. Config holds the runner's credentials.
type JITRunner struct {
	ID     int64
	Config string
}

// RunnerPackage is an archive with the runner program.
type RunnerPackage struct {
	URL    string `json:"download_url"`
	SHA256 string `json:"sha256_checksum"`
}

type RunnerStatus struct {
	Online bool
	Busy   bool
}

// WorkflowJob is what GitHub knows about one job now.
type WorkflowJob struct {
	// Status is queued, in_progress or completed, or another word for a job that has not started.
	Status      string `json:"status"`
	Conclusion  string `json:"conclusion"`
	RunnerName  string `json:"runner_name"`
	StartedAt   string `json:"started_at"`
	CompletedAt string `json:"completed_at"`
}

// repoCall sends a request about a repository as the App's installation and decodes the answer.
func (c *HTTPClient) repoCall(ctx context.Context, installationID int64, method, owner, repo, path string, body, into any) error {
	token, err := c.InstallationToken(ctx, installationID)
	if err != nil {
		return err
	}
	_, err = c.callJSON(ctx, token, method, "/repos/"+url.PathEscape(owner)+"/"+url.PathEscape(repo)+path, body, into)
	return err
}

// callJSON decodes a successful answer and returns its headers.
func (c *HTTPClient) callJSON(ctx context.Context, token, method, path string, body, into any) (http.Header, error) {
	var payload io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		payload = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.apiBase+path, payload)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, ErrGone
	}
	if resp.StatusCode/100 != 2 {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		return nil, &statusError{path: path, status: resp.Status, code: resp.StatusCode}
	}
	return resp.Header, json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(into)
}

func (c *HTTPClient) JITRunner(ctx context.Context, installationID int64, owner, repo, name string, labels []string) (JITRunner, error) {
	// Runners of a repository are always in the group with the id 1.
	body := map[string]any{"name": name, "runner_group_id": 1, "labels": labels}
	var answer struct {
		Runner struct {
			ID int64 `json:"id"`
		} `json:"runner"`
		Config string `json:"encoded_jit_config"`
	}
	if err := c.repoCall(ctx, installationID, http.MethodPost, owner, repo, "/actions/runners/generate-jitconfig", body, &answer); err != nil {
		return JITRunner{}, err
	}
	if answer.Runner.ID == 0 || answer.Config == "" {
		return JITRunner{}, errors.New("github runner configuration: incomplete answer")
	}
	return JITRunner{ID: answer.Runner.ID, Config: answer.Config}, nil
}

func (c *HTTPClient) RunnerPackage(ctx context.Context, installationID int64, owner, repo, os, arch string) (RunnerPackage, error) {
	var offered []struct {
		OS           string `json:"os"`
		Architecture string `json:"architecture"`
		RunnerPackage
	}
	if err := c.repoCall(ctx, installationID, http.MethodGet, owner, repo, "/actions/runners/downloads", nil, &offered); err != nil {
		return RunnerPackage{}, err
	}
	if os == "windows" {
		os = "win"
	}
	for _, item := range offered {
		if item.OS == os && item.Architecture == arch {
			return item.RunnerPackage, nil
		}
	}
	return RunnerPackage{}, fmt.Errorf("github offers no runner for %s/%s", os, arch)
}

func (c *HTTPClient) RunnerStatus(ctx context.Context, installationID int64, owner, repo string, runnerID int64) (RunnerStatus, error) {
	var answer struct {
		Status string `json:"status"`
		Busy   bool   `json:"busy"`
	}
	err := c.repoCall(ctx, installationID, http.MethodGet, owner, repo, fmt.Sprintf("/actions/runners/%d", runnerID), nil, &answer)
	return RunnerStatus{Online: answer.Status == "online", Busy: answer.Busy}, err
}

func (c *HTTPClient) RemoveRunnerID(ctx context.Context, installationID int64, owner, repo string, runnerID int64) error {
	token, err := c.InstallationToken(ctx, installationID)
	if err != nil {
		return err
	}
	return c.deleteRunner(ctx, token, owner, repo, runnerID)
}

func (c *HTTPClient) WorkflowJob(ctx context.Context, installationID int64, owner, repo string, jobID int64) (WorkflowJob, error) {
	var job WorkflowJob
	err := c.repoCall(ctx, installationID, http.MethodGet, owner, repo, fmt.Sprintf("/actions/jobs/%d", jobID), nil, &job)
	return job, err
}
