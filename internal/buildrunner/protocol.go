// Package buildrunner runs one hosted build on a disposable machine and defines
// the protocol it speaks with the control plane.
package buildrunner

import "github.com/nsgo-dev/nsgo-labic/internal/signing"

// Protocol is the version of the runner API. The control plane refuses a runner with another one, so an incompatible change needs a new number.
const Protocol = 2

// Paths of the runner API. Claim and start take the launch token, and the others the session token, all as bearer tokens. Every request can be repeated when its answer is lost.
const (
	// ClaimPath takes a Claim and answers a Spec.
	ClaimPath = "/api/v1/builds/claim"
	// StartPath takes the same Claim after the runner has the Spec. It ends the use of the launch token and starts the clock, and the runner runs nothing of the customer before its answer.
	StartPath = "/api/v1/builds/start"
	LogsPath  = "/api/v1/builds/logs"
	// UploadPath takes an Upload and answers a Grant, and CommitPath takes a Commit after the file was sent.
	UploadPath = "/api/v1/builds/uploads"
	CommitPath = "/api/v1/builds/uploads/commit"
	// ArtifactPath takes the content of an announced package, whose name is in the query, when the Grant has no address.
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
)

// Claim asks for a build. The runner makes up the session token, so that it can ask again and nobody else can.
type Claim struct {
	Protocol     int    `json:"protocol"`
	SessionToken string `json:"session_token"`
}

// Spec is everything the runner needs for its build.
type Spec struct {
	Protocol  int    `json:"protocol"`
	BuildID   int64  `json:"build_id"`
	GitHubAPI string `json:"github_api"`
	// GitHub is where Git reads repositories. An empty one means https://github.com.
	GitHub     string `json:"github"`
	Repository string `json:"repository"`
	// Repositories are more names that the source token opens.
	Repositories []string `json:"repositories"`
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
	SecretEnv  = signing.Variable
	SecretFile = signing.File
)

type Secret struct {
	Kind  string `json:"kind"`
	Name  string `json:"name"`
	Value []byte `json:"value"`
}

type Logs struct {
	Lines []string `json:"lines"`
}

// Upload announces a package. SHA256 is in lowercase hex.
type Upload struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
	// Signer is the certificate that signed the package, or nil when the runner finds none.
	Signer *Signer `json:"signer,omitempty"`
}

// Signer names a certificate. SHA256 is the fingerprint in lowercase hex.
type Signer struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
}

// Grant says where the content of a package goes.
type Grant struct {
	// Stored is set when the control plane has the package already.
	Stored bool `json:"stored"`
	// URL takes the content in a PUT request with exactly these headers. Without a URL, the content goes to ArtifactPath.
	URL     string            `json:"url,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
}

type Commit struct {
	Name string `json:"name"`
}

type Finish struct {
	Succeeded bool   `json:"succeeded"`
	Reason    string `json:"reason"`
	// SentBytes is what the machine has sent since its start, or zero when it cannot tell.
	SentBytes int64 `json:"sent_bytes,omitempty"`
}
