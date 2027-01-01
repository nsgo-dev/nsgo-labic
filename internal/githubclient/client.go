// Package githubclient talks to GitHub on behalf of a signed-in user. It uses
// the GitHub App user authorization flow, so repository access follows the
// repositories the user selected during installation.
package githubclient

import (
	"bytes"
	"context"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type User struct {
	ID        int64  `json:"id"`
	Login     string `json:"login"`
	Name      string `json:"name"`
	AvatarURL string `json:"avatar_url"`
	// CreatedAt is zero when GitHub does not tell.
	CreatedAt time.Time `json:"created_at"`
}

type Repo struct {
	ID       int64  `json:"id"`
	FullName string `json:"full_name"`
	Private  bool   `json:"private"`
	// DefaultBranch is the branch that GitHub shows first.
	DefaultBranch string `json:"default_branch"`
	// Permissions is what the user of the token may do. GitHub lists only repositories that they can read.
	Permissions struct {
		Admin bool `json:"admin"`
		Push  bool `json:"push"`
	} `json:"permissions"`
}

func (r Repo) Access() Access {
	switch {
	case r.Permissions.Admin:
		return Admin
	case r.Permissions.Push:
		return Write
	}
	return Read
}

type Installation struct {
	ID           int64 `json:"id"`
	AccountLogin string
	// All is set when the installation covers every repository of the account, those to come included, and not a selection.
	All bool
}

// Token is a user's authorization of the App. Refresh is empty and ExpiresAt is
// zero when the App's settings turn expiry off.
type Token struct {
	Access    string    `json:"access"`
	Refresh   string    `json:"refresh,omitempty"`
	ExpiresAt time.Time `json:"expires_at,omitzero"`
}

// ErrUnauthorized reports a token that GitHub no longer accepts.
var ErrUnauthorized = errors.New("github: token is not accepted")

type Client interface {
	AuthorizeURL(state string) string
	InstallURL(state string) string
	ExchangeCode(ctx context.Context, code string) (Token, error)
	// RefreshToken returns a new token. A refresh token works once, and
	// ErrUnauthorized means that the user has to authorize the App again.
	RefreshToken(ctx context.Context, refresh string) (Token, error)
	// RevokeAuthorization ends the user's authorization of the App with all of its tokens. An authorization that has ended counts as revoked.
	RevokeAuthorization(ctx context.Context, accessToken string) error
	User(ctx context.Context, accessToken string) (User, error)
	LookupUser(ctx context.Context, accessToken, login string) (User, error)
	Installations(ctx context.Context, accessToken string) ([]Installation, error)
	InstallationRepositories(ctx context.Context, accessToken string, installationID int64) ([]Repo, error)
	RegistrationToken(ctx context.Context, installationID int64, owner, repo string) (string, error)
	// RemoveRunner and RemoveRunnerID return ErrRunnerBusy while the runner runs a job. A runner that is already gone counts as removed.
	RemoveRunner(ctx context.Context, installationID int64, owner, repo, runnerName string) error
	RemoveRunnerID(ctx context.Context, installationID int64, owner, repo string, runnerID int64) error
	// JITRunner registers a runner that runs one job. The runner never asks for a token: its configuration is all it needs.
	JITRunner(ctx context.Context, installationID int64, owner, repo, name string, labels []string) (JITRunner, error)
	// RunnerPackage returns the runner program that GitHub offers for an operating system (linux or windows) and architecture (x64 or arm64).
	RunnerPackage(ctx context.Context, installationID int64, owner, repo, os, arch string) (RunnerPackage, error)
	// RunnerStatus and WorkflowJob return ErrGone when GitHub no longer has the runner or the job.
	RunnerStatus(ctx context.Context, installationID int64, owner, repo string, runnerID int64) (RunnerStatus, error)
	WorkflowJob(ctx context.Context, installationID int64, owner, repo string, jobID int64) (WorkflowJob, error)
	// WebhookDeliveries returns the deliveries of the App's webhook since a time, the newest first, from at most this many pages of a hundred.
	WebhookDeliveries(ctx context.Context, since time.Time, pages int) ([]WebhookDelivery, error)
	// RedeliverWebhook asks GitHub to send a delivery again, which it does after its answer. ErrGone means that it cannot send this one.
	RedeliverWebhook(ctx context.Context, id int64) error
	SourceToken(ctx context.Context, installationID int64, repositoryIDs ...int64) (string, error)
	// ResolveRef finds the commit of the branch or tag with that name. An empty kind looks for both, returns ErrAmbiguousRef when both exist, and takes the name as a commit when neither does.
	ResolveRef(ctx context.Context, installationID, repositoryID int64, fullName, kind, name string) (Ref, error)
	// HasFile reports whether a commit holds a file, by its path from the top of the repository.
	HasFile(ctx context.Context, installationID, repositoryID int64, fullName, commit, file string) (bool, error)
	// FirstFile returns the first of the files that a commit holds, or an empty name without one.
	FirstFile(ctx context.Context, installationID, repositoryID int64, fullName, commit string, files []string) (name string, content []byte, err error)
	// Access and SetCommitStatus return ErrRefused when another try is useless.
	Access(ctx context.Context, installationID, repositoryID int64, fullName string, user User) (Access, error)
	SetCommitStatus(ctx context.Context, installationID, repositoryID int64, fullName, sha string, status CommitStatus) error
}

type HTTPClient struct {
	appID        int64
	key          *rsa.PrivateKey
	clientID     string
	clientSecret string
	appSlug      string
	apiBase      string
	oauthBase    string
	webBase      string
	http         *http.Client
}

func New(appID int64, clientID, clientSecret, appSlug, apiBase, oauthBase string, key *rsa.PrivateKey, hc *http.Client) *HTTPClient {
	if hc == nil {
		hc = http.DefaultClient
	}
	return &HTTPClient{
		appID:        appID,
		key:          key,
		clientID:     clientID,
		clientSecret: clientSecret,
		appSlug:      appSlug,
		apiBase:      strings.TrimRight(apiBase, "/"),
		oauthBase:    strings.TrimRight(oauthBase, "/"),
		webBase:      strings.TrimSuffix(strings.TrimRight(oauthBase, "/"), "/login/oauth"),
		http:         hc,
	}
}

func (c *HTTPClient) AuthorizeURL(state string) string {
	query := url.Values{"client_id": {c.clientID}, "state": {state}}
	return c.oauthBase + "/authorize?" + query.Encode()
}

func (c *HTTPClient) InstallURL(state string) string {
	query := url.Values{"state": {state}}
	return c.webBase + "/apps/" + url.PathEscape(c.appSlug) + "/installations/new?" + query.Encode()
}

func (c *HTTPClient) ExchangeCode(ctx context.Context, code string) (Token, error) {
	return c.requestToken(ctx, url.Values{"code": {code}})
}

func (c *HTTPClient) RefreshToken(ctx context.Context, refresh string) (Token, error) {
	return c.requestToken(ctx, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}})
}

func (c *HTTPClient) requestToken(ctx context.Context, form url.Values) (Token, error) {
	form.Set("client_id", c.clientID)
	form.Set("client_secret", c.clientSecret)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.oauthBase+"/access_token",
		strings.NewReader(form.Encode()))
	if err != nil {
		return Token{}, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	asked := time.Now()
	resp, err := c.http.Do(req)
	if err != nil {
		return Token{}, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return Token{}, err
	}
	if resp.StatusCode != http.StatusOK {
		return Token{}, fmt.Errorf("github token: %s", resp.Status)
	}
	var payload struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int64  `json:"expires_in"`
		Error        string `json:"error"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return Token{}, fmt.Errorf("github token: %w", err)
	}
	if payload.Error == "bad_refresh_token" {
		return Token{}, ErrUnauthorized
	}
	if payload.Error != "" {
		return Token{}, fmt.Errorf("github token: %s", payload.Error)
	}
	if payload.AccessToken == "" {
		return Token{}, errors.New("github token: empty token")
	}
	token := Token{Access: payload.AccessToken, Refresh: payload.RefreshToken}
	if payload.ExpiresIn > 0 {
		token.ExpiresAt = asked.Add(time.Duration(payload.ExpiresIn) * time.Second).UTC()
	}
	return token, nil
}

func (c *HTTPClient) RevokeAuthorization(ctx context.Context, accessToken string) error {
	body, err := json.Marshal(map[string]string{"access_token": accessToken})
	if err != nil {
		return err
	}
	path := "/applications/" + url.PathEscape(c.clientID) + "/grant"
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, c.apiBase+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.SetBasicAuth(c.clientID, c.clientSecret)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	switch resp.StatusCode {
	// GitHub answers with 404 or 422 for a token that it does not know any more.
	case http.StatusNoContent, http.StatusNotFound, http.StatusUnprocessableEntity:
		return nil
	}
	return &statusError{path: path, status: resp.Status, code: resp.StatusCode}
}

func (c *HTTPClient) User(ctx context.Context, accessToken string) (User, error) {
	var user User
	err := c.get(ctx, accessToken, "/user", &user)
	return user, err
}

func (c *HTTPClient) Installations(ctx context.Context, accessToken string) ([]Installation, error) {
	const perPage, maxPages = 100, 50
	out := []Installation{}
	for page := 1; page <= maxPages; page++ {
		var payload struct {
			Installations []struct {
				ID      int64 `json:"id"`
				Account struct {
					Login string `json:"login"`
				} `json:"account"`
				RepositorySelection string `json:"repository_selection"`
			} `json:"installations"`
		}
		if err := c.get(ctx, accessToken, fmt.Sprintf("/user/installations?per_page=%d&page=%d", perPage, page), &payload); err != nil {
			return nil, err
		}
		for _, item := range payload.Installations {
			out = append(out, Installation{ID: item.ID, AccountLogin: item.Account.Login, All: item.RepositorySelection == "all"})
		}
		if len(payload.Installations) < perPage {
			break
		}
	}
	return out, nil
}

func (c *HTTPClient) InstallationRepositories(ctx context.Context, accessToken string, installationID int64) ([]Repo, error) {
	const perPage, maxPages = 100, 50
	out := []Repo{}
	for page := 1; page <= maxPages; page++ {
		var payload struct {
			Repositories []Repo `json:"repositories"`
		}
		path := fmt.Sprintf("/user/installations/%d/repositories?per_page=%d&page=%d", installationID, perPage, page)
		if err := c.get(ctx, accessToken, path, &payload); err != nil {
			return nil, err
		}
		out = append(out, payload.Repositories...)
		if len(payload.Repositories) < perPage {
			break
		}
	}
	return out, nil
}

// ErrUserNotFound reports a login that no GitHub account has.
var ErrUserNotFound = errors.New("github: user not found")

// LookupUser returns the account that has a login now. It works without a token, at a lower rate limit.
func (c *HTTPClient) LookupUser(ctx context.Context, accessToken, login string) (User, error) {
	var user User
	err := c.get(ctx, accessToken, "/users/"+url.PathEscape(login), &user)
	var status *statusError
	if errors.As(err, &status) && status.code == http.StatusNotFound {
		return User{}, ErrUserNotFound
	}
	if err == nil && user.ID == 0 {
		err = errors.New("github: account has no id")
	}
	return user, err
}

type statusError struct {
	path   string
	status string
	code   int
}

func (e *statusError) Error() string { return "github " + e.path + ": " + e.status }

func (e *statusError) Is(target error) bool {
	return target == ErrUnauthorized && e.code == http.StatusUnauthorized
}

func (c *HTTPClient) get(ctx context.Context, accessToken, path string, into any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.apiBase+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	if accessToken != "" {
		req.Header.Set("Authorization", "Bearer "+accessToken)
	}
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")

	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		return &statusError{path: path, status: resp.Status, code: resp.StatusCode}
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(into)
}
