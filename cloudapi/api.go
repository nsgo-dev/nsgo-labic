// Package cloudapi is the contract of the NSGo Cloud API: the types that cross the wire, the error codes and a client. The server, the phone app and command line tools share it, so it uses the standard library only.
//
// IDs are strings, times are RFC 3339 in UTC, and a limit that a plan does not apply is null.
package cloudapi

import (
	"slices"
	"strconv"
	"strings"
	"time"
)

// BasePath is where the API starts on a server. Additive changes stay below it.
const BasePath = "/api/cloud/v1"

// Role is what a member may do in a workspace.
type Role string

const (
	RoleOwner     Role = "owner"
	RoleAdmin     Role = "admin"
	RoleDeveloper Role = "developer"
	RoleViewer    Role = "viewer"
)

// Scope is what a token may do. The effective right is the smaller of the member's role and the token's scopes.
type Scope string

const (
	ScopeRead    Scope = "read"
	ScopeBuild   Scope = "build"
	ScopeApprove Scope = "approve"
	ScopeManage  Scope = "manage"
	ScopeAccount Scope = "account"
	// ScopeOperator is requested separately and lasts 12 hours.
	ScopeOperator Scope = "operator"
)

// AppScopes are what the phone app asks for, and CLIScopes what a command line tool asks for by default.
var (
	AppScopes = []Scope{ScopeRead, ScopeBuild, ScopeApprove, ScopeManage, ScopeAccount}
	CLIScopes = []Scope{ScopeRead, ScopeBuild}
)

// BuildStatus is the state of one build.
type BuildStatus string

const (
	// BuildAwaitingApproval comes before BuildQueued for builds that would sign, in repositories that ask for an approval.
	BuildAwaitingApproval BuildStatus = "awaiting_approval"
	BuildQueued           BuildStatus = "queued"
	BuildLaunching        BuildStatus = "launching"
	BuildRunning          BuildStatus = "running"
	BuildSucceeded        BuildStatus = "succeeded"
	BuildFailed           BuildStatus = "failed"
	BuildCancelled        BuildStatus = "cancelled"
	// BuildError is a fault of the platform, which costs no credits.
	BuildError BuildStatus = "error"
)

// Ended reports whether the build is over.
func (s BuildStatus) Ended() bool {
	return slices.Contains([]BuildStatus{BuildSucceeded, BuildFailed, BuildCancelled, BuildError}, s)
}

// ChannelStore asks for packages meant for an app store. The empty channel asks for packages people install directly.
const ChannelStore = "store"

// SigningPolicy says what happens to a build that cannot be signed. The empty policy requires signed packages for an app store and no others.
type SigningPolicy string

const (
	// SigningRequired refuses the build with CodeSigningRequired, and SigningOptional builds without a signature.
	SigningRequired SigningPolicy = "required"
	SigningOptional SigningPolicy = "optional"
)

// SigningState is how a build signs its packages. It is empty until a machine asks for the build, and new states may come.
type SigningState string

const (
	SigningSigned SigningState = "signed"
	// SigningNotNeeded is for packages without signatures, and for those that their store signs.
	SigningNotNeeded SigningState = "not_needed"
	// SigningMissing means that the repository does not have all the credentials for the target, and SigningExpired that one of them has expired.
	SigningMissing SigningState = "missing"
	SigningExpired SigningState = "expired"
	// SigningRefNotAllowed means that builds of the branch, tag or commit may not sign.
	SigningRefNotAllowed SigningState = "ref_not_allowed"
	SigningPlanRequired  SigningState = "plan_required"
)

// Pool says whose machines run a build.
type Pool string

const (
	PoolPlatform Pool = "platform"
	PoolSelf     Pool = "self"
)

// Page is one part of a list, newest first. Next is the cursor of the following part, empty at the end.
type Page[T any] struct {
	Items []T    `json:"items"`
	Next  string `json:"next"`
}

// FeatureBatch is in Meta.Features when the server starts builds of several targets with one request.
const FeatureBatch = "build_batch"

// Meta says what a server offers. It needs no token.
type Meta struct {
	ServerVersion string `json:"server_version"`
	// MinimumClients holds the oldest version served by platform, such as "ios": "1.2.0".
	MinimumClients map[string]string `json:"minimum_clients"`
	Features       []string          `json:"features"`
	// CreditRates holds the credits one minute costs by operating system.
	CreditRates map[string]int64 `json:"credit_rates"`
}

// Serves reports whether the server still serves a client, named as in ClientHeader. One without a minimum version is served.
func (m Meta) Serves(client string) bool {
	platform, version, _ := strings.Cut(client, "/")
	oldest := m.MinimumClients[platform]
	return oldest == "" || slices.Compare(versionNumbers(version), versionNumbers(oldest)) >= 0
}

// versionNumbers leaves out zeros at the end, so 1.2 and 1.2.0 are the same version.
func versionNumbers(version string) []int {
	var out []int
	for part := range strings.SplitSeq(version, ".") {
		n, _ := strconv.Atoi(part)
		out = append(out, n)
	}
	for len(out) > 0 && out[len(out)-1] == 0 {
		out = out[:len(out)-1]
	}
	return out
}

// TokenRequest exchanges an authorization code for a token.
type TokenRequest struct {
	Code        string `json:"code"`
	Verifier    string `json:"verifier"`
	Client      string `json:"client"`
	RedirectURI string `json:"redirect_uri"`
}

// PairRequest exchanges a pairing code for a token.
type PairRequest struct {
	Code   string `json:"code"`
	Client string `json:"client"`
	// Device names the token in the user's list of devices.
	Device string `json:"device"`
}

// Token is a signed-in session.
type Token struct {
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expires_at"`
	Scopes    []Scope   `json:"scopes"`
	User      User      `json:"user"`
}

type User struct {
	ID    string `json:"id"`
	Login string `json:"login"`
}

// Me is the signed-in user.
type Me struct {
	User        User           `json:"user"`
	Workspaces  []WorkspaceRef `json:"workspaces"`
	Invitations []Invitation   `json:"invitations"`
	Operator    bool           `json:"operator"`
	// PushPlatforms are the platforms whose devices the server sends messages to.
	PushPlatforms []string `json:"push_platforms"`
}

// WorkspaceRef names a workspace and the user's role in it.
type WorkspaceRef struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Personal bool   `json:"personal"`
	Role     Role   `json:"role"`
}

type Invitation struct {
	ID        string    `json:"id"`
	Workspace string    `json:"workspace"`
	Login     string    `json:"login"`
	Role      Role      `json:"role"`
	InvitedBy string    `json:"invited_by"`
	ExpiresAt time.Time `json:"expires_at"`
}

// TokenInfo describes a token without its value.
type TokenInfo struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Client     string     `json:"client"`
	Scopes     []Scope    `json:"scopes"`
	LastUsedAt *time.Time `json:"last_used_at"`
	// Current marks the token that made the request.
	Current bool `json:"current"`
}

// The events that a device can hear about.
const (
	// EventBuildEnded is the end of a build of the person's own, unless someone cancelled it.
	EventBuildEnded = "build_ended"
	// EventApprovalNeeded is a build that waits for an approval which the person may give.
	EventApprovalNeeded = "approval_needed"
)

// BuildNotice is the ID of every notification about a build. A newer one takes the place of the older one.
func BuildNotice(id string) string { return buildNotice + id }

// BuildOfNotice returns the build that a notification with this ID is about.
func BuildOfNotice(id string) (build string, ok bool) { return strings.CutPrefix(id, buildNotice) }

const buildNotice = "build:"

// Device is where push messages go.
type Device struct {
	// Platform is ios or android.
	Platform string `json:"platform"`
	// Environment is that of Apple's push service, "sandbox" or "production", and empty for Android.
	Environment string `json:"environment"`
	// PushToken is the device token of Apple's push service in hexadecimal digits, or for Android a Web Push subscription as JSON, {"endpoint", "keys": {"p256dh", "auth"}}.
	PushToken     string   `json:"push_token"`
	ActivityToken string   `json:"activity_token,omitempty"`
	Language      string   `json:"language"`
	Events        []string `json:"events"`
}

// Workspace is a workspace with its plan and usage.
type Workspace struct {
	WorkspaceRef
	StorePublishing bool  `json:"store_publishing,omitempty"`
	Plan            Plan  `json:"plan"`
	Usage           Usage `json:"usage"`
	// Suspended says why the workspace may not build. Empty means it may.
	Suspended string `json:"suspended"`
	// SigningPaused is set while builds that need signing wait.
	SigningPaused bool            `json:"signing_paused"`
	Rights        WorkspaceRights `json:"rights"`
}

type Plan struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Usage is what the workspace used since the start of the month.
type Usage struct {
	Builds         int64  `json:"builds"`
	IncludedBuilds *int64 `json:"included_builds"`
	Credits        int64  `json:"credits"`
	// IncludedCredits are the plan's for the month.
	IncludedCredits *int64 `json:"included_credits"`
	// Reserved is the most that the builds in progress can still cost.
	Reserved int64 `json:"reserved"`
	// Balance is the prepaid credits left, which a refund can make negative.
	Balance  int64     `json:"balance"`
	ResetsAt time.Time `json:"resets_at"`
}

// WorkspaceRights are what this token may do in the workspace.
type WorkspaceRights struct {
	Build   bool `json:"build"`
	Approve bool `json:"approve"`
	Manage  bool `json:"manage"`
}

type StoreApp struct {
	Target     string `json:"target"`
	Identifier string `json:"identifier"`
	Directory  string `json:"directory"`
}

type Repository struct {
	StoreApps []StoreApp `json:"store_apps,omitempty"`
	ID        string     `json:"id"`
	FullName  string     `json:"full_name"`
	Private   bool       `json:"private"`
	// DefaultBranch is what a new build proposes. Empty means that the server does not know it.
	DefaultBranch string `json:"default_branch"`
}

// Target is a system a build can make packages for.
type Target struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Store says whether the target also has packages for an app store.
	Store bool   `json:"store"`
	Pools []Pool `json:"pools"`
}

// Build is one row of the list of builds.
type Build struct {
	ID        string `json:"id"`
	Number    int64  `json:"number"`
	Workspace string `json:"workspace"`
	// Repository is the full name, such as "acme/notes".
	Repository      string       `json:"repository"`
	Private         bool         `json:"private"`
	Ref             string       `json:"ref"`
	CommitSHA       string       `json:"commit_sha"`
	Target          string       `json:"target"`
	Channel         string       `json:"channel"`
	Status          BuildStatus  `json:"status"`
	CreatedBy       string       `json:"created_by"`
	OnPush          bool         `json:"on_push"`
	CreatedAt       time.Time    `json:"created_at"`
	StartedAt       *time.Time   `json:"started_at"`
	FinishedAt      *time.Time   `json:"finished_at"`
	MaxMinutes      int64        `json:"max_minutes"`
	BilledCredits   int64        `json:"billed_credits"`
	Signing         SigningState `json:"signing"`
	Publication     string       `json:"publication,omitempty"`
	Review          string       `json:"review,omitempty"`
	ReviewCheckedAt *time.Time   `json:"review_checked_at,omitempty"`
}

// BuildDetail is a build with what its page shows.
type BuildDetail struct {
	Build
	// Reason says why the build waits or how it ended.
	Reason string `json:"reason"`
	// CancelledBy is who cancelled the build, for apps that say it in their own language. It is empty when no person did.
	CancelledBy string `json:"cancelled_by,omitempty"`
	// ApprovedBy is who let the build use the signing credentials, in repositories that ask for an approval.
	ApprovedBy string `json:"approved_by,omitempty"`
	// Rejection is set when an admin rejected the build.
	Rejection *Rejection `json:"rejection,omitempty"`
	// FailureExcerpt is up to 20 lines of the log around the last error of a failed build.
	FailureExcerpt []LogLine `json:"failure_excerpt"`
	Packages       []Package `json:"packages"`
	// SignedWith describes the credentials that sign the packages. While the build waits for an approval, it names all that the build would get, variables and files included.
	SignedWith []string    `json:"signed_with"`
	Rights     BuildRights `json:"rights"`
}

// BuildRights are what this token may do with the build now.
type BuildRights struct {
	Cancel  bool `json:"cancel"`
	Retry   bool `json:"retry"`
	Approve bool `json:"approve"`
}

type Package struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Size      int64     `json:"size"`
	SHA256    string    `json:"sha256"`
	ExpiresAt time.Time `json:"expires_at"`
	// Signer is what the build machine read from the file. It is null when it found no signature that it knows.
	Signer *Signer `json:"signer"`
}

// Signer is the certificate that signed a package. SHA256 is its fingerprint.
type Signer struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
}

// StartBuild says what to build.
type StartBuild struct {
	// ExpectedCommit refuses to queue the build if the ref changed after authorization.
	ExpectedCommit string `json:"expected_commit,omitempty"`
	RepositoryID   string `json:"repository_id"`
	Ref            string `json:"ref"`
	Target         string `json:"target"`
	Channel        string `json:"channel,omitempty"`
	// AppDir is the folder of the app in the repository, its root when empty.
	AppDir  string        `json:"app_dir,omitempty"`
	Pool    Pool          `json:"pool,omitempty"`
	Signing SigningPolicy `json:"signing,omitempty"`
}

// StartBuilds asks for one build for each target, all of the same commit. The server starts all of them or none.
type StartBuilds struct {
	RepositoryID string   `json:"repository_id"`
	Ref          string   `json:"ref"`
	Targets      []string `json:"targets"`
	Channel      string   `json:"channel,omitempty"`
	// AppDir is the folder of the app in the repository, its root when empty.
	AppDir  string        `json:"app_dir,omitempty"`
	Pool    Pool          `json:"pool,omitempty"`
	Signing SigningPolicy `json:"signing,omitempty"`
}

// RetryBuild says how to build again: the same commit, or what the ref points at now.
type RetryBuild struct {
	SameCommit bool `json:"same_commit"`
}

// Approval binds a decision to what the person saw. The server refuses a build that differs with CodeApprovalMismatch.
type Approval struct {
	CommitSHA string `json:"commit_sha"`
	Target    string `json:"target"`
	Channel   string `json:"channel"`
	// Reason explains a rejection.
	Reason string `json:"reason,omitempty"`
}

// Rejection says who rejected a build. Reason is what they wrote, or empty.
type Rejection struct {
	By     string `json:"by"`
	Reason string `json:"reason"`
}

type LogLine struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

// LogPage is a part of a build's log, oldest line first. Next is the cursor for the lines after it. Done says that the build ended and no line follows.
type LogPage struct {
	Lines  []LogLine   `json:"lines"`
	Status BuildStatus `json:"status"`
	Next   string      `json:"next"`
	Done   bool        `json:"done"`
}

// LinkPurpose is what a package link is for.
type LinkPurpose string

const (
	LinkDownload LinkPurpose = "download"
	LinkInstall  LinkPurpose = "install"
)

// PackageLink is a signed address that needs no token and works for a short time.
type PackageLink struct {
	URL       string    `json:"url"`
	ExpiresAt time.Time `json:"expires_at"`
	SHA256    string    `json:"sha256"`
	Size      int64     `json:"size"`
}

type Member struct {
	ID    string `json:"id"`
	Login string `json:"login"`
	Role  Role   `json:"role"`
}

// Invite asks a GitHub account to join a workspace.
type Invite struct {
	Login string `json:"login"`
	Role  Role   `json:"role"`
}

// Host is a machine that runs builds.
type Host struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	OS         string     `json:"os"`
	Online     bool       `json:"online"`
	LastSeenAt *time.Time `json:"last_seen_at"`
	Slots      int        `json:"slots"`
	Running    int        `json:"running"`
}

// Event is an entry of the audit log.
type Event struct {
	ID        string    `json:"id"`
	Actor     string    `json:"actor"`
	Action    string    `json:"action"`
	Subject   string    `json:"subject"`
	CreatedAt time.Time `json:"created_at"`
}

// Signing pauses signing: while paused, builds that need it wait.
type Signing struct {
	Paused bool `json:"paused"`
}

// OperatorHealth is the state of the service.
type OperatorHealth struct {
	Database        bool  `json:"database"`
	LaunchesStopped bool  `json:"launches_stopped"`
	LaunchFailures  int64 `json:"launch_failures"`
}

type OperatorQueue struct {
	Waiting int64 `json:"waiting"`
	// OldestWaitSince is null while nothing waits.
	OldestWaitSince *time.Time `json:"oldest_wait_since"`
}

// OperatorActivity is what the service ran since the start of the month.
type OperatorActivity struct {
	Minutes int64 `json:"minutes"`
}

// Launches stops or resumes the launch of machines for everyone.
type Launches struct {
	Stopped bool   `json:"stopped"`
	Reason  string `json:"reason"`
}
