// Package buildrunner runs one hosted build on a disposable machine and defines
// the protocol it speaks with the control plane.
package buildrunner

import "github.com/nsgo-dev/nsgo-labic/internal/signing"

// Paths of the runner API. Claim takes the launch token and the others take the
// session token that claim returns, all as bearer tokens.
const (
	ClaimPath    = "/api/v1/builds/claim"
	LogsPath     = "/api/v1/builds/logs"
	ArtifactPath = "/api/v1/builds/artifacts"
	FinishPath   = "/api/v1/builds/finish"
)

const (
	// MaxLogLines and MaxLogBytes bound one log request.
	MaxLogLines = 200
	MaxLogBytes = 256 << 10
	// MaxArtifactBytes and MaxArtifacts bound what one build may upload.
	MaxArtifactBytes = 1 << 30
	MaxArtifacts     = 50
	// SHA256Header carries the hex digest of an uploaded package.
	SHA256Header = "X-Content-Sha256"
)

// Spec is everything the runner needs for its build.
type Spec struct {
	BuildID      int64    `json:"build_id"`
	SessionToken string   `json:"session_token"`
	GitHubAPI    string   `json:"github_api"`
	Repository   string   `json:"repository"`
	CommitSHA    string   `json:"commit_sha"`
	SourceToken  string   `json:"source_token"`
	AppDir       string   `json:"app_dir"`
	Target       string   `json:"target"`
	Channel      string   `json:"channel"`
	MaxMinutes   int64    `json:"max_minutes"`
	Secrets      []Secret `json:"secrets"`
	// Signing holds the credentials that this target needs.
	Signing []signing.Credential `json:"signing"`
	// Notes are written to the start of the log.
	Notes []string `json:"notes"`
}

// Secret kinds. An env secret is set for the build; a file secret is written to
// its path in the repository.
const (
	SecretEnv  = "env"
	SecretFile = "file"
)

type Secret struct {
	Kind  string `json:"kind"`
	Name  string `json:"name"`
	Value []byte `json:"value"`
}

type Logs struct {
	Lines []string `json:"lines"`
}

type Finish struct {
	Succeeded bool   `json:"succeeded"`
	Reason    string `json:"reason"`
}
