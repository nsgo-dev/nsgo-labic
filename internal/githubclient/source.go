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
	return c.repositoryToken(ctx, installationID, repositoryID, "contents", "read")
}

// repositoryToken mints a token with one permission on one repository.
func (c *HTTPClient) repositoryToken(ctx context.Context, installationID, repositoryID int64, permission, level string) (string, error) {
	jwt, err := c.appJWT(time.Now())
	if err != nil {
		return "", err
	}
	body, err := json.Marshal(map[string]any{
		"repository_ids": []int64{repositoryID},
		"permissions":    map[string]string{permission: level},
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
		return "", fmt.Errorf("github %s token: %s", permission, resp.Status)
	}
	var payload struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&payload); err != nil {
		return "", err
	}
	if payload.Token == "" {
		return "", errors.New("github token: empty token")
	}
	return payload.Token, nil
}

// withToken runs work with a token of its own and revokes the token after it.
func (c *HTTPClient) withToken(ctx context.Context, installationID, repositoryID int64, permission, level string, work func(token string) error) error {
	token, err := c.repositoryToken(ctx, installationID, repositoryID, permission, level)
	if err != nil {
		return err
	}
	defer func() {
		revoke, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if resp, err := c.send(revoke, http.MethodDelete, "/installation/token", token, "application/vnd.github+json", nil); err == nil {
			resp.Body.Close()
		}
	}()
	return work(token)
}

func repoPath(fullName string) string {
	owner, repo, _ := strings.Cut(fullName, "/")
	return "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo)
}

// CanRead reports whether a user can read the repository now. It uses the
// installation's authorization, so it works while the user is away.
func (c *HTTPClient) CanRead(ctx context.Context, installationID, repositoryID int64, fullName string, user User) (bool, error) {
	allowed := false
	err := c.withToken(ctx, installationID, repositoryID, "metadata", "read", func(token string) error {
		resp, err := c.send(ctx, http.MethodGet, repoPath(fullName)+"/collaborators/"+url.PathEscape(user.Login)+"/permission", token, "application/vnd.github+json", nil)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode == http.StatusNotFound {
			return nil
		}
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("github permission: %s", resp.Status)
		}
		var payload struct {
			Permission string `json:"permission"`
			User       struct {
				ID int64 `json:"id"`
			} `json:"user"`
		}
		if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&payload); err != nil {
			return err
		}
		// Another person can take a login that was given up.
		allowed = payload.User.ID == user.ID && payload.Permission != "" && payload.Permission != "none"
		return nil
	})
	return allowed, err
}

// CommitStatus is a check result shown next to a commit.
type CommitStatus struct {
	// State is pending, success, failure or error.
	State       string `json:"state"`
	TargetURL   string `json:"target_url"`
	Description string `json:"description"`
	Context     string `json:"context"`
}

// SetCommitStatus needs the App permission Commit statuses: write.
func (c *HTTPClient) SetCommitStatus(ctx context.Context, installationID, repositoryID int64, fullName, sha string, status CommitStatus) error {
	body, err := json.Marshal(status)
	if err != nil {
		return err
	}
	return c.withToken(ctx, installationID, repositoryID, "statuses", "write", func(token string) error {
		resp, err := c.send(ctx, http.MethodPost, repoPath(fullName)+"/statuses/"+url.PathEscape(sha), token, "application/vnd.github+json", body)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusCreated {
			return fmt.Errorf("github commit status: %s", resp.Status)
		}
		return nil
	})
}

// ResolveCommit returns the commit id of a branch, tag or commit.
func (c *HTTPClient) ResolveCommit(ctx context.Context, installationID, repositoryID int64, fullName, ref string) (string, error) {
	sha := ""
	err := c.withToken(ctx, installationID, repositoryID, "contents", "read", func(token string) (err error) {
		sha, err = c.resolveCommit(ctx, token, fullName, ref)
		return err
	})
	return sha, err
}

func (c *HTTPClient) resolveCommit(ctx context.Context, token, fullName, ref string) (string, error) {
	resp, err := c.send(ctx, http.MethodGet, repoPath(fullName)+"/commits/"+url.PathEscape(ref), token, "application/vnd.github.sha", nil)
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

func (c *HTTPClient) IsBranchOrTag(ctx context.Context, installationID, repositoryID int64, fullName, ref string) (bool, error) {
	parts := strings.Split(ref, "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}
	found := false
	err := c.withToken(ctx, installationID, repositoryID, "contents", "read", func(token string) error {
		for _, kind := range []string{"heads", "tags"} {
			resp, err := c.send(ctx, http.MethodGet, repoPath(fullName)+"/git/ref/"+kind+"/"+strings.Join(parts, "/"), token, "application/vnd.github+json", nil)
			if err != nil {
				return err
			}
			resp.Body.Close()
			switch resp.StatusCode {
			case http.StatusOK:
				found = true
				return nil
			case http.StatusNotFound:
			default:
				return fmt.Errorf("github look up ref: %s", resp.Status)
			}
		}
		return nil
	})
	return found, err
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
