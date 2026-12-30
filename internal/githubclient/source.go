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

// ErrAmbiguousRef reports a name that a branch and a tag share.
var ErrAmbiguousRef = errors.New("github: a branch and a tag have that name")

const (
	Branch = "branch"
	Tag    = "tag"
)

// Ref is a commit and the kind of the ref that named it: Branch, Tag, or empty when neither has the name. GitHub also finds the commits of forks and pull requests by id in the parent repository, but only people who can push make a branch or tag.
type Ref struct {
	Kind      string
	CommitSHA string
}

// SourceToken mints a token that can only read the contents of one repository. ErrGone means that the installation has no such repository.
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
		err := fmt.Errorf("github %s token: %s", permission, resp.Status)
		// The installation is gone, or it has no access to the repository any more.
		if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusUnprocessableEntity {
			err = fmt.Errorf("%w: %w", ErrGone, err)
		}
		return "", err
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

func (c *HTTPClient) ResolveRef(ctx context.Context, installationID, repositoryID int64, fullName, kind, name string) (Ref, error) {
	kinds := []string{Branch, Tag}
	if kind != "" {
		kinds = []string{kind}
	}
	ref := Ref{}
	err := c.withToken(ctx, installationID, repositoryID, "contents", "read", func(token string) error {
		for _, kind := range kinds {
			sha, err := c.lookupRef(ctx, token, fullName, kind, name)
			if errors.Is(err, ErrRefNotFound) {
				continue
			}
			if err != nil {
				return err
			}
			if ref.Kind != "" {
				return ErrAmbiguousRef
			}
			ref = Ref{Kind: kind, CommitSHA: sha}
		}
		if ref.Kind != "" {
			return nil
		}
		if kind != "" {
			return ErrRefNotFound
		}
		var err error
		ref.CommitSHA, err = c.resolveCommit(ctx, token, fullName, name)
		return err
	})
	if err != nil {
		return Ref{}, err
	}
	return ref, nil
}

// lookupRef returns the commit of the branch or tag with exactly that name.
func (c *HTTPClient) lookupRef(ctx context.Context, token, fullName, kind, name string) (string, error) {
	namespace := "heads/"
	if kind == Tag {
		namespace = "tags/"
	}
	type object struct {
		Type string `json:"type"`
		SHA  string `json:"sha"`
	}
	var payload struct {
		Ref    string `json:"ref"`
		Object object `json:"object"`
	}
	if err := c.gitObject(ctx, token, repoPath(fullName)+"/git/ref/"+namespace+escapeSegments(name), &payload); err != nil {
		return "", err
	}
	if payload.Ref != "refs/"+namespace+name {
		return "", ErrRefNotFound
	}
	// An annotated tag is an object of its own, which can name another one.
	target := payload.Object
	for range 5 {
		if target.Type != "tag" {
			break
		}
		var tag struct {
			Object object `json:"object"`
		}
		if err := c.gitObject(ctx, token, repoPath(fullName)+"/git/tags/"+url.PathEscape(target.SHA), &tag); err != nil {
			return "", err
		}
		target = tag.Object
	}
	if target.Type != "commit" {
		return "", ErrRefNotFound
	}
	if !validSHA(target.SHA) {
		return "", errors.New("github look up ref: unexpected response")
	}
	return target.SHA, nil
}

func (c *HTTPClient) gitObject(ctx context.Context, token, path string, into any) error {
	resp, err := c.send(ctx, http.MethodGet, path, token, "application/vnd.github+json", nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(into)
	case http.StatusNotFound:
		return ErrRefNotFound
	}
	return fmt.Errorf("github look up ref: %s", resp.Status)
}

func validSHA(sha string) bool {
	return len(sha) >= 40 && strings.Trim(sha, "0123456789abcdef") == ""
}

// resolveCommit returns the commit id of anything that GitHub takes for one.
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
	if !validSHA(sha) {
		return "", errors.New("github resolve commit: unexpected response")
	}
	return sha, nil
}

// escapeSegments keeps the slashes of a path and escapes the rest.
func escapeSegments(path string) string {
	parts := strings.Split(path, "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}
	return strings.Join(parts, "/")
}

func (c *HTTPClient) HasFile(ctx context.Context, installationID, repositoryID int64, fullName, commit, file string) (bool, error) {
	found := false
	err := c.withToken(ctx, installationID, repositoryID, "contents", "read", func(token string) error {
		resp, err := c.send(ctx, http.MethodGet, repoPath(fullName)+"/contents/"+escapeSegments(file)+"?ref="+url.QueryEscape(commit), token, "application/vnd.github.raw+json", nil)
		if err != nil {
			return err
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNotFound {
			return fmt.Errorf("github look up file: %s", resp.Status)
		}
		found = resp.StatusCode == http.StatusOK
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
