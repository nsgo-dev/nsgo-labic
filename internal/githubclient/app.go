package githubclient

import (
	"context"
	"encoding/json"
	"time"
)

// App is what GitHub knows about the App of the private key.
type App struct {
	Slug     string `json:"slug"`
	ClientID string `json:"client_id"`
	// Permissions maps names such as contents to read, write or admin.
	Permissions map[string]string `json:"permissions"`
	Events      []string          `json:"events"`
}

// AppWebhook is where GitHub sends the App's events.
type AppWebhook struct {
	URL string `json:"url"`
	// InsecureSSL is 1 when GitHub does not check the certificate. GitHub documents it as a string or a number.
	InsecureSSL json.Number `json:"insecure_ssl"`
}

// App reads the App's own settings.
func (c *HTTPClient) App(ctx context.Context) (App, error) {
	var app App
	err := c.getAsApp(ctx, "/app", &app)
	return app, err
}

// AppWebhook reads the webhook settings of the App.
func (c *HTTPClient) AppWebhook(ctx context.Context) (AppWebhook, error) {
	var hook AppWebhook
	err := c.getAsApp(ctx, "/app/hook/config", &hook)
	return hook, err
}

func (c *HTTPClient) getAsApp(ctx context.Context, path string, into any) error {
	jwt, err := c.appJWT(time.Now())
	if err != nil {
		return err
	}
	return c.get(ctx, jwt, path, into)
}
