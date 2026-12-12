package githubclient

import (
	"context"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/jwtsign"
	"github.com/nsgo-dev/nsgo-labic/internal/pemkey"
)

// ParsePrivateKey reads a PEM-encoded RSA private key from a GitHub App.
func ParsePrivateKey(pemBytes []byte) (*rsa.PrivateKey, error) {
	return pemkey.Parse(pemBytes)
}

func (c *HTTPClient) appJWT(now time.Time) (string, error) {
	if c.key == nil || c.appID == 0 {
		return "", errors.New("github: app id and private key are required")
	}
	return jwtsign.SignRS256(c.key, map[string]any{
		"iat": now.Add(-60 * time.Second).Unix(),
		"exp": now.Add(9 * time.Minute).Unix(),
		"iss": strconv.FormatInt(c.appID, 10),
	})
}

func (c *HTTPClient) InstallationToken(ctx context.Context, installationID int64) (string, error) {
	jwt, err := c.appJWT(time.Now())
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		fmt.Sprintf("%s/app/installations/%d/access_tokens", c.apiBase, installationID), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Authorization", "Bearer "+jwt)
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")

	resp, err := c.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		return "", fmt.Errorf("github installation token: %s", resp.Status)
	}
	var payload struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&payload); err != nil {
		return "", err
	}
	if payload.Token == "" {
		return "", errors.New("github installation token: empty token")
	}
	return payload.Token, nil
}

// RegistrationToken mints a repository-scoped token that registers one runner.
// The token is short-lived and never stored.
func (c *HTTPClient) RegistrationToken(ctx context.Context, installationID int64, owner, repo string) (string, error) {
	installationToken, err := c.InstallationToken(ctx, installationID)
	if err != nil {
		return "", err
	}
	endpoint := fmt.Sprintf("%s/repos/%s/%s/actions/runners/registration-token",
		c.apiBase, url.PathEscape(owner), url.PathEscape(repo))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Authorization", "Bearer "+installationToken)
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")

	resp, err := c.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		return "", fmt.Errorf("github registration token: %s", resp.Status)
	}
	var payload struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&payload); err != nil {
		return "", err
	}
	if payload.Token == "" {
		return "", errors.New("github registration token: empty token")
	}
	return payload.Token, nil
}
