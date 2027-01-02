package store

import (
	"context"
	"fmt"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/signing"
)

// BuildStatus is the state of one hosted build.
type BuildStatus string

const (
	// BuildAwaitingApproval holds back a build that would sign until an admin approves it.
	BuildAwaitingApproval BuildStatus = "awaiting_approval"
	BuildQueued           BuildStatus = "queued"
	BuildLaunching        BuildStatus = "launching"
	BuildRunning          BuildStatus = "running"
	BuildSucceeded        BuildStatus = "succeeded"
	BuildFailed           BuildStatus = "failed"
	BuildCancelled        BuildStatus = "cancelled"
	// BuildError is a platform fault that the build's own code cannot cause. It is
	// never charged.
	BuildError BuildStatus = "error"
)

// Terminal reports whether the build has ended.
func (s BuildStatus) Terminal() bool {
	return s == BuildSucceeded || s == BuildFailed || s == BuildCancelled || s == BuildError
}

type Build struct {
	ID          int64
	WorkspaceID int64
	// UserID is the member whose GitHub access the build was checked against.
	UserID               int64
	CreatedBy            string
	RepositoryGitHubID   int64
	Repository           string
	InstallationGitHubID int64
	Private              bool
	Ref                  string
	// RefKind is RefBranch or RefTag, or empty for a commit id.
	RefKind   string
	CommitSHA string
	// ExpectedCommit applies only during ref resolution and is never persisted.
	ExpectedCommit string
	// NSGoVersion is the version in the go.mod of the commit, or empty when it was not read before the build.
	NSGoVersion string
	AppDir      string
	Target      string
	// Channel is "store" for packages meant for an app store.
	Channel         string
	Publication     string
	Review          string
	ReviewCheckedAt *time.Time
	// HostOS is the system the build needs: OSLinux or OSMacOS.
	HostOS string
	Pool   BuildPool
	// HostID is the build host that runs the build, or zero for a machine the
	// launcher made.
	HostID           int64
	Status           BuildStatus
	Reason           string
	CreditsPerMinute int64
	MaxMinutes       int64
	BilledMinutes    int64
	BilledCredits    int64
	// IncludedCredits is the plan's monthly credits when the build was created.
	// A negative value means no limit.
	IncludedCredits int64
	// PrepaidCredits is the part of BilledCredits paid from the balance.
	PrepaidCredits int64
	RetentionDays  int
	// OnPush marks a build that a trigger started.
	OnPush bool
	// DeliveryID and TriggerID tell CreateBuild which push starts the build, and CommitStatus the context to report it under on GitHub. Builds that were read leave them empty.
	DeliveryID     string
	TriggerID      int64
	CommitStatus   string
	RunnerID       string
	RunnerReleased bool
	// LaunchAttempts counts the machines that were started for the build and never claimed it.
	LaunchAttempts int
	// NotBefore holds back a build that returned to the queue.
	NotBefore  *time.Time
	CreatedAt  time.Time
	LaunchedAt *time.Time
	ClaimedAt  *time.Time
	LastSeenAt *time.Time
	FinishedAt *time.Time
	// PlatformFault is set while the last package that the build sent could not be stored.
	PlatformFault bool
	// SigningPolicy is one of the policies of package cloudapi, or empty for the default of the channel.
	SigningPolicy cloudapi.SigningPolicy
	// Signing is how the build signs, or empty until a machine asked for it. SignedWith describes the credentials.
	Signing    cloudapi.SigningState
	SignedWith []string
	// ApprovedBy is who approved the use of the signing credentials, and ApprovedAt when. They are empty for a build that nobody had to approve.
	ApprovedBy string
	ApprovedAt *time.Time
	// ApprovalAskedAt is when the build began to wait for an approval. It stays after the decision.
	ApprovalAskedAt *time.Time
	// APIRequestID is the APIRequest that CreateBuild ends with the build. Builds that were read leave it empty.
	APIRequestID int64
	// SentBytes is what the runner says that the build's machine has sent, or zero.
	SentBytes int64
}

// BuildPool says whose machines run a build.
type BuildPool string

const (
	PoolPlatform BuildPool = "platform"
	PoolSelf     BuildPool = "self"

	OSLinux = "linux"
	OSMacOS = "macos"
)

// BuildHost runs disposable machines for builds.
type BuildHost struct {
	ID int64
	// WorkspaceID is zero for hosts of the platform.
	WorkspaceID int64
	Name        string
	OS          string
	Slots       int
	Version     string
	CreatedAt   time.Time
	LastSeenAt  *time.Time
	RevokedAt   *time.Time
}

// Pool returns the pool whose builds the host runs.
func (h BuildHost) Pool() BuildPool {
	if h.WorkspaceID == 0 {
		return PoolPlatform
	}
	return PoolSelf
}

type BuildArtifact struct {
	ID         int64
	BuildID    int64
	Name       string
	Size       int64
	SHA256     string
	StorageKey string
	ExpiresAt  time.Time
	// Pending marks a package that is announced and not stored yet.
	Pending bool
	// SignerName and SignerSHA256 are the name and the fingerprint of the certificate that signed the package, as the build machine reported them. They are empty for a package without a signature that it can read.
	SignerName   string
	SignerSHA256 string
}

// ArtifactLimits bound the packages of one build, and with Packages those of its workspace.
type ArtifactLimits struct {
	Bytes    int64
	Files    int
	Packages PackageLimits
	// PeriodStart is the month whose downloads count.
	PeriodStart time.Time
}

// reserve finds the package with the same name in packages, the ones of its build, or checks that there is room for another.
func (l ArtifactLimits) reserve(a BuildArtifact, packages []BuildArtifact) (*BuildArtifact, error) {
	total := a.Size
	for i, p := range packages {
		if p.Name == a.Name {
			if p.Size != a.Size || p.SHA256 != a.SHA256 {
				return nil, ErrConflict
			}
			return &packages[i], nil
		}
		total += p.Size
	}
	if len(packages) >= l.Files {
		return nil, &QuotaError{Code: cloudapi.CodeLimitReached, Reason: fmt.Sprintf("A build can have %d packages.", l.Files)}
	}
	if total > l.Bytes {
		return nil, &QuotaError{Code: cloudapi.CodeLimitReached, Reason: fmt.Sprintf("The packages of a build can have %s in total on your plan. With %s they would have %s.", megabytes(l.Bytes), a.Name, megabytes(total))}
	}
	return nil, nil
}

func megabytes(bytes int64) string { return fmt.Sprintf("%d MB", (bytes+1<<20-1)>>20) }

type BuildLogLine struct {
	ID   int64
	Text string
}

// BuildSecret is one encrypted signing input of a repository. Kind is "env",
// "file" or a kind of package signing. Name is the variable, the path in the
// repository or the role of the credential.
type BuildSecret struct {
	ID                 int64
	WorkspaceID        int64
	RepositoryGitHubID int64
	Kind               string
	Name               string
	Ciphertext         []byte
	// KeyID and WrappedKey belong to Ciphertext, as in secretbox.Sealed.
	KeyID      string
	WrappedKey []byte
	// Detail and ExpiresAt describe a credential without revealing it.
	Detail    string
	ExpiresAt *time.Time
	UpdatedAt time.Time
	// Scope narrows a variable or file to some builds.
	Scope signing.Scope
}

// BuildLimits are the plan limits applied when a build is created. A negative
// value means no limit.
type BuildLimits struct {
	Credits    int64
	Builds     int64
	MaxMinutes int64
	// Free is set for builds that nobody pays for.
	Free *FreeAllowance
}

// BuildUsage is what a workspace used in one period. Reserved is the highest
// possible cost of builds that have not ended.
type BuildUsage struct {
	Builds   int64
	Credits  int64
	Reserved int64
	// PrepaidUsed is the part of Credits paid from the balance.
	PrepaidUsed int64
	// Balance is the prepaid credits left now, in any period. A refund of used
	// credits can make it negative.
	Balance int64
}

// QuotaError reports that a plan limit refused a build or a member.
type QuotaError struct {
	Code   cloudapi.Code
	Reason string
}

func (e *QuotaError) Error() string { return "store: quota: " + e.Reason }

// admitBuild applies the limits to the current usage and returns how many
// minutes the build may run.
func admitBuild(limits BuildLimits, usage BuildUsage, rate int64) (int64, error) {
	if limits.Builds >= 0 && usage.Builds >= limits.Builds && usage.Balance <= 0 {
		return 0, &QuotaError{Code: cloudapi.CodeBuildsExhausted, Reason: fmt.Sprintf("Your plan includes %d builds per month and all are used.", limits.Builds)}
	}
	minutes := limits.MaxMinutes
	if limits.Credits >= 0 && rate > 0 {
		included := max(limits.Credits-(usage.Credits-usage.PrepaidUsed), 0)
		minutes = min(minutes, (included+max(usage.Balance, 0)-usage.Reserved)/rate)
	}
	if minutes < 1 {
		return 0, &QuotaError{Code: cloudapi.CodeCreditsExhausted, Reason: "The build credits of your plan for this month and your prepaid credits are used or reserved by builds in progress."}
	}
	return minutes, nil
}

// BuildFilter chooses builds of a workspace. Zero fields choose all.
type BuildFilter struct {
	Releases           bool
	RepositoryGitHubID int64
	Target             string
	// Statuses matches any of them.
	Statuses []BuildStatus
	// UserID chooses the builds that this member started, also by a push.
	UserID int64
	// Before leaves the builds with a lower id.
	Before int64
	Limit  int
}

// LostAfter is how long a runner may stay silent before it counts as lost.
const LostAfter = 3 * time.Minute

// faultReason ends a build that failed because of a PlatformFault.
const faultReason = "A package could not be stored. No credits were charged."

// buildCharge returns the minutes to bill for a build that ends at now. Time
// counts from the claim, rounds up to a minute and never exceeds the deadline
// that was reserved. A lost runner is charged until its last contact; a success is
// reported by the runner, so it is a contact itself.
func buildCharge(b Build, status BuildStatus, now time.Time) int64 {
	if b.ClaimedAt == nil || status == BuildError {
		return 0
	}
	if status != BuildSucceeded && b.LastSeenAt != nil && now.Sub(*b.LastSeenAt) > LostAfter {
		now = *b.LastSeenAt
	}
	elapsed := now.Sub(*b.ClaimedAt)
	minutes := max(int64((elapsed+time.Minute-1)/time.Minute), 1)
	return min(minutes, b.MaxMinutes)
}

// QueuedSince is when the wait for a machine began, which a build that had to be approved does not start before.
func (b Build) QueuedSince() time.Time {
	if b.ApprovedAt != nil {
		return *b.ApprovedAt
	}
	return b.CreatedAt
}

// WaitsSince is when a build that waits for an approval began to.
func (b Build) WaitsSince() time.Time {
	if b.ApprovalAskedAt != nil {
		return *b.ApprovalAskedAt
	}
	return b.CreatedAt
}

// firstStatus is the status that the store gives a new build.
func (b Build) firstStatus() BuildStatus {
	if b.Status == BuildAwaitingApproval {
		return BuildAwaitingApproval
	}
	return BuildQueued
}

func onlyBuild(builds []Build, err error) (Build, error) {
	if err != nil {
		return Build{}, err
	}
	return builds[0], nil
}

// BuildStore persists hosted builds. Methods that take a workspace id only
// return that workspace's rows.
type BuildStore interface {
	// CreateBuild checks the limits and inserts a build in one step, so
	// concurrent requests cannot pass the same remaining allowance. The build is queued unless its status is BuildAwaitingApproval. It returns
	// ErrConflict when the push of the build already ran its trigger, or its APIRequest no longer has its key.
	CreateBuild(ctx context.Context, build Build, limits BuildLimits, periodStart, now time.Time) (Build, error)
	// CreateBuilds does the same for several builds of one workspace and one APIRequest. When one of them is refused, none is created.
	CreateBuilds(ctx context.Context, builds []Build, limits BuildLimits, periodStart, now time.Time) ([]Build, error)
	BuildUsage(ctx context.Context, workspaceID int64, periodStart time.Time) (BuildUsage, error)
	// BuildMinutesSince adds up the billed minutes of all workspaces.
	BuildMinutesSince(ctx context.Context, since time.Time) (int64, error)
	// LaunchNextBuild moves the oldest queued build for the launcher to launching and records its machine when the workspace and the platform have a free slot and builds are not paused, else ErrNotFound. A machine of the platform takes a slot until it is gone. For workspace 0, it chooses the workspace whose turn it is.
	LaunchNextBuild(ctx context.Context, workspaceID int64, launch Launch, now time.Time) (Build, error)
	// LaunchHostBuild does the same for builds that the host can run. Builds on a workspace's own hosts do not count towards the platform's limit.
	LaunchHostBuild(ctx context.Context, workspaceID int64, host BuildHost, launch Launch, now time.Time) (Build, error)
	// BuildQueue returns what waits for the machines of a system and pool, in one workspace or in all of them for a zero id.
	BuildQueue(ctx context.Context, os string, pool BuildPool, workspaceID int64) (BuildQueue, error)
	// HostBuilds returns the builds of a host whose machine may still exist.
	HostBuilds(ctx context.Context, hostID int64) ([]Build, error)
	// RevokedHostBuilds returns the same for all revoked hosts, which no longer
	// report.
	RevokedHostBuilds(ctx context.Context) ([]Build, error)
	CreateBuildHost(ctx context.Context, host BuildHost, tokenHash string, now time.Time) (BuildHost, error)
	// TouchBuildHost finds an active host by its token and records contact.
	TouchBuildHost(ctx context.Context, tokenHash string, slots int, version string, now time.Time) (BuildHost, error)
	// BuildHosts returns the active hosts of a workspace, or of the platform for
	// a zero workspace id.
	BuildHosts(ctx context.Context, workspaceID int64) ([]BuildHost, error)
	RevokeBuildHost(ctx context.Context, workspaceID, id int64, now time.Time) (BuildHost, error)
	// RequeueBuild puts a launching build back into the queue, so that its machine cannot claim it any more. It returns ErrNotFound when the build ended, was claimed or has another machine by now. A counted launch is one more of LaunchAttempts.
	RequeueBuild(ctx context.Context, id int64, runnerID string, notBefore time.Time, counted bool) (Build, error)
	// HoldBuild makes a launching build wait for an approval, so that its machine cannot claim it any more. It returns ErrNotFound like RequeueBuild.
	HoldBuild(ctx context.Context, id int64, runnerID string, now time.Time) (Build, error)
	// ApproveBuild puts a build that waits for an approval into the queue. It returns ErrNotFound for any other build.
	ApproveBuild(ctx context.Context, id int64, login string, now time.Time) (Build, error)
	// RefuseBuild cancels a build only while it waits for an approval, so it cannot end one that somebody has approved in the meantime. The second result says whether it did.
	RefuseBuild(ctx context.Context, id int64, reason string, now time.Time) (Build, bool, error)
	// OfferBuild returns the launching build of a launch token and binds it to the session token, so that only the runner that asked first can ask again and claim the build.
	OfferBuild(ctx context.Context, launchTokenHash, sessionTokenHash string) (Build, error)
	// ClaimBuild starts the build and its clock, and ends the use of the launch token. It returns ErrNotFound when another session token was offered the build.
	ClaimBuild(ctx context.Context, launchTokenHash, sessionTokenHash string, now time.Time) (Build, error)
	// TouchBuild returns the running build of a session and records contact.
	TouchBuild(ctx context.Context, sessionTokenHash string, now time.Time) (Build, error)
	// FinishBuild ends a build and charges it. A build that failed with a PlatformFault ends as BuildError. The second result is false when
	// the build had already ended.
	FinishBuild(ctx context.Context, id int64, status BuildStatus, reason string, now time.Time) (Build, bool, error)
	BuildByID(ctx context.Context, workspaceID, id int64) (Build, error)
	// BuildForMember returns a build of any workspace the user belongs to, with
	// the user's role there.
	BuildForMember(ctx context.Context, userID, id int64) (Build, Role, error)
	// BuildsByWorkspace returns the builds that match the filter, newest first.
	BuildsByWorkspace(ctx context.Context, workspaceID int64, filter BuildFilter) ([]Build, error)
	// BuildsByCommit returns the builds that match the filter, grouped by the commit and the branch or tag that they build. The group with the newest build comes first, and so does the newest build of each. A page ends with the group that reaches the limit of builds, so no group is split, and more tells whether others follow. Before leaves the groups whose newest matching build has a lower id.
	BuildsByCommit(ctx context.Context, workspaceID int64, filter BuildFilter) (commits [][]Build, more bool, err error)
	// CommitBuilds returns the builds of the workspace that BuildsByCommit groups with a build, and the build itself, newest first.
	CommitBuilds(ctx context.Context, build Build) ([]Build, error)
	// OpenBuilds returns every build that has not ended, oldest first.
	OpenBuilds(ctx context.Context) ([]Build, error)
	// MarkBuildReleased records that a host's machine is gone.
	MarkBuildReleased(ctx context.Context, id int64) error

	// BuildMachine returns a machine of the launcher. Hosts report on their own machines, which have no record.
	BuildMachine(ctx context.Context, name string) (BuildMachine, error)
	// UnneededBuildMachines returns the machines that may still exist although no build uses them, oldest first.
	UnneededBuildMachines(ctx context.Context) ([]BuildMachine, error)
	// PlaceBuildMachine records where the launcher asks for the machine, before it does.
	PlaceBuildMachine(ctx context.Context, name, zone, machineType string) error
	BuildMachineLaunched(ctx context.Context, name string, now time.Time) error
	// BuildMachineDeleted records that the machine is gone, which frees its slot.
	BuildMachineDeleted(ctx context.Context, name string, now time.Time) error

	// SetBuildPause keeps all queued builds waiting, or lets them start again with an empty reason.
	SetBuildPause(ctx context.Context, reason string, now time.Time) error
	BuildPause(ctx context.Context) (BuildPause, error)

	AppendBuildLogs(ctx context.Context, buildID int64, lines []string, maxLines int) error
	BuildLogsAfter(ctx context.Context, buildID, afterID int64, limit int) ([]BuildLogLine, error)
	// BuildLogState returns the status of a build and whether its log has a line after one. Readers that wait ask it again and again.
	BuildLogState(ctx context.Context, buildID, afterID int64) (BuildStatus, bool, error)
	// BuildLogsBefore returns the last lines before a line, oldest first. A zero beforeID starts at the end of the log.
	BuildLogsBefore(ctx context.Context, buildID, beforeID int64, limit int) ([]BuildLogLine, error)
	// SetBuildFailure marks the lines that show why a build failed, and BuildFailureLines returns those that are still kept.
	SetBuildFailure(ctx context.Context, buildID, fromID, toID int64) error
	BuildFailureLines(ctx context.Context, buildID int64) ([]BuildLogLine, error)
	// PruneBuildLogs deletes logs of builds past their retention.
	PruneBuildLogs(ctx context.Context, now time.Time) error

	// ReserveBuildArtifact announces a package of a running build, and holds its size of the workspace's storage until the package is deleted or the build ends without it. The same package again returns the first record with a new expiry, and another one of its name ErrConflict. It returns ErrNotFound when the build is not running.
	ReserveBuildArtifact(ctx context.Context, artifact BuildArtifact, limits ArtifactLimits) (BuildArtifact, error)
	// BuildArtifact returns a package of a build by its name, also a pending one.
	BuildArtifact(ctx context.Context, buildID int64, name string) (BuildArtifact, error)
	// CommitBuildArtifact records that a pending package is stored, and removes the build's PlatformFault. It returns ErrNotFound when the build is not running.
	CommitBuildArtifact(ctx context.Context, id int64, expiresAt time.Time) error
	// SetBuildSigning records how a build that has not ended signs.
	SetBuildSigning(ctx context.Context, id int64, state cloudapi.SigningState, signedWith []string) error
	// SetBuildFault sets the PlatformFault of a running build.
	SetBuildFault(ctx context.Context, buildID int64) error
	// BuildArtifacts returns the stored packages.
	BuildArtifacts(ctx context.Context, buildID int64) ([]BuildArtifact, error)
	// ExpiredBuildArtifacts returns also pending packages.
	ExpiredBuildArtifacts(ctx context.Context, now time.Time) ([]BuildArtifact, error)
	DeleteBuildArtifact(ctx context.Context, id int64) error

	SetBuildSecret(ctx context.Context, secret BuildSecret) error
	// SetBuildSecretScope changes only which builds get a variable or file.
	SetBuildSecretScope(ctx context.Context, workspaceID, id int64, scope signing.Scope) (BuildSecret, error)
	BuildSecrets(ctx context.Context, workspaceID, repositoryGitHubID int64) ([]BuildSecret, error)
	// AllBuildSecrets returns the secrets of every workspace, for key rotation.
	AllBuildSecrets(ctx context.Context) ([]BuildSecret, error)
	// ExpiringBuildSecrets returns the secrets of every workspace that expire after now and not after before.
	ExpiringBuildSecrets(ctx context.Context, now, before time.Time) ([]BuildSecret, error)
	// ReplaceBuildSecretCiphertext stores the Ciphertext, KeyID and WrappedKey of a secret whose value stays the same. It
	// changes nothing when the secret was changed since old was read.
	ReplaceBuildSecretCiphertext(ctx context.Context, old []byte, secret BuildSecret) error
	DeleteBuildSecret(ctx context.Context, workspaceID, id int64) (BuildSecret, error)
}
