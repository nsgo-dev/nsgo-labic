// Package githubclient talks to GitHub on behalf of a signed-in user. It uses
// the GitHub App user authorization flow, so repository access follows the
// repositories the user selected during installation.
package githubclient

import (
	"context"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

type User struct {
	ID        int64  `json:"id"`
	Login     string `json:"login"`
	Name      string `json:"name"`
	AvatarURL string `json:"avatar_url"`
}

type Repo struct {
	ID       int64  `json:"id"`
	FullName string `json:"full_name"`
	Private  bool   `json:"private"`
}

type Installation struct {
	ID           int64 `json:"id"`
	AccountLogin string
}

type Client interface {
	AuthorizeURL(state string) string
	InstallURL(state string) string
	ExchangeCode(ctx context.Context, code string) (string, error)
	User(ctx context.Context, accessToken string) (User, error)
	Installations(ctx context.Context, accessToken string) ([]Installation, error)
	InstallationRepositories(ctx context.Context, accessToken string, installationID int64) ([]Repo, error)
	RegistrationToken(ctx context.Context, installationID int64, owner, repo string) (string, error)
	RemoveRunner(ctx context.Context, installationID int64, owner, repo, runnerName string) error
	SourceToken(ctx context.Context, installationID, repositoryID int64) (string, error)
	ResolveCommit(ctx context.Context, installationID, repositoryID int64, fullName, ref string) (string, error)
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

func (c *HTTPClient) ExchangeCode(ctx context.Context, code string) (string, error) {
	form := url.Values{
		"client_id":     {c.clientID},
		"client_secret": {c.clientSecret},
		"code":          {code},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.oauthBase+"/access_token",
		strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := c.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("github token exchange: %s", resp.Status)
	}
	var payload struct {
		AccessToken      string `json:"access_token"`
		Error            string `json:"error"`
		ErrorDescription string `json:"error_description"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return "", fmt.Errorf("github token exchange: %w", err)
	}
	if payload.Error != "" {
		return "", fmt.Errorf("github token exchange: %s", payload.Error)
	}
	if payload.AccessToken == "" {
		return "", fmt.Errorf("github token exchange: empty token")
	}
	return payload.AccessToken, nil
}

func (c *HTTPClient) User(ctx context.Context, accessToken string) (User, error) {
	var user User
	err := c.get(ctx, accessToken, "/user", &user)
	return user, err
}

func (c *HTTPClient) Installations(ctx context.Context, accessToken string) ([]Installation, error) {
	var payload struct {
		Installations []struct {
			ID      int64 `json:"id"`
			Account struct {
				Login string `json:"login"`
			} `json:"account"`
		} `json:"installations"`
	}
	if err := c.get(ctx, accessToken, "/user/installations?per_page=100", &payload); err != nil {
		return nil, err
	}
	out := make([]Installation, 0, len(payload.Installations))
	for _, item := range payload.Installations {
		out = append(out, Installation{ID: item.ID, AccountLogin: item.Account.Login})
	}
	return out, nil
}

func (c *HTTPClient) InstallationRepositories(ctx context.Context, accessToken string, installationID int64) ([]Repo, error) {
	var payload struct {
		Repositories []Repo `json:"repositories"`
	}
	path := fmt.Sprintf("/user/installations/%d/repositories?per_page=100", installationID)
	if err := c.get(ctx, accessToken, path, &payload); err != nil {
		return nil, err
	}
	return payload.Repositories, nil
}

func (c *HTTPClient) get(ctx context.Context, accessToken, path string, into any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.apiBase+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")

	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		return fmt.Errorf("github %s: %s", path, resp.Status)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(into)
}
