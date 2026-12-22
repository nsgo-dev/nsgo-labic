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
	"strings"
	"time"
)

// ErrRefNotFound reports a ref that does not name a commit in the repository.
var ErrRefNotFound = errors.New("github: ref not found")

// SourceToken mints a token that can only read the contents of one repository.
func (c *HTTPClient) SourceToken(ctx context.Context, installationID, repositoryID int64) (string, error) {
	jwt, err := c.appJWT(time.Now())
	if err != nil {
		return "", err
	}
	body, err := json.Marshal(map[string]any{
		"repository_ids": []int64{repositoryID},
		"permissions":    map[string]string{"contents": "read"},
	})
	if err != nil {
		return "", err
	}
	resp, err := c.send(ctx, http.MethodPost, fmt.Sprintf("/app/installations/%d/access_tokens", installationID), jwt, "application/vnd.github+json", body)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		return "", fmt.Errorf("github source token: %s", resp.Status)
	}
	var payload struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&payload); err != nil {
		return "", err
	}
	if payload.Token == "" {
		return "", errors.New("github source token: empty token")
	}
	return payload.Token, nil
}

// ResolveCommit returns the commit id of a branch, tag or commit. It uses and
// then revokes a token of its own.
func (c *HTTPClient) ResolveCommit(ctx context.Context, installationID, repositoryID int64, fullName, ref string) (string, error) {
	token, err := c.SourceToken(ctx, installationID, repositoryID)
	if err != nil {
		return "", err
	}
	defer func() {
		revoke, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if resp, err := c.send(revoke, http.MethodDelete, "/installation/token", token, "application/vnd.github+json", nil); err == nil {
			resp.Body.Close()
		}
	}()
	owner, repo, _ := strings.Cut(fullName, "/")
	path := "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo) + "/commits/" + url.PathEscape(ref)
	resp, err := c.send(ctx, http.MethodGet, path, token, "application/vnd.github.sha", nil)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusUnprocessableEntity {
		return "", ErrRefNotFound
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("github resolve commit: %s", resp.Status)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 128))
	if err != nil {
		return "", err
	}
	sha := strings.TrimSpace(string(raw))
	if len(sha) < 40 || strings.Trim(sha, "0123456789abcdef") != "" {
		return "", errors.New("github resolve commit: unexpected response")
	}
	return sha, nil
}

func (c *HTTPClient) send(ctx context.Context, method, path, token, accept string, body []byte) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.apiBase+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	return c.http.Do(req)
}
