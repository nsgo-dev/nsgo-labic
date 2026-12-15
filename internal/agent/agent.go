// Package agent runs a host agent that enrolls once, reports inventory and
// metrics, keeps a WebSocket stream open and manages Actions runner slots.
package agent

import "context"

// Runner drives one GitHub Actions runner for a pool.
type Runner interface {
	Configure(ctx context.Context, repositoryURL, registrationToken, labels string) error
	Run(ctx context.Context) error
}
