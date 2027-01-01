// Package store persists accounts, sessions, installations, repositories and
// audit events. Every query is scoped by user, so one account cannot read
// another account's rows.
package store

import (
	"context"
	"errors"
	"time"
)

var ErrNotFound = errors.New("store: not found")

// ErrConflict reports a uniqueness violation, such as a duplicate group name.
var ErrConflict = errors.New("store: conflict")

// ErrExpired reports a credential that passed its lifetime.
var ErrExpired = errors.New("store: expired")

// ErrUsed reports a one-time credential that was already claimed.
var ErrUsed = errors.New("store: used")

type User struct {
	ID        int64
	GitHubID  int64
	Login     string
	Name      string
	AvatarURL string
	CreatedAt time.Time
	// GitHubCreatedAt is when the GitHub account was made. Only UserByID sets it,
	// and it is nil until the next sign-in of older users.
	GitHubCreatedAt *time.Time
}

type Session struct {
	ID        int64
	UserID    int64
	TokenHash string
	ExpiresAt time.Time
	CreatedAt time.Time
}

type Installation struct {
	ID int64
	// UserID is the person who runs the installation's self-hosted jobs. It is
	// zero until someone connects the installation.
	UserID       int64
	GitHubID     int64
	AccountLogin string
	CreatedAt    time.Time
}

type Repository struct {
	ID             int64
	InstallationID int64
	GitHubID       int64
	FullName       string
	Private        bool
	// DefaultBranch is empty for rows from before the server kept it.
	DefaultBranch string
	// Active is false after the person whose list this comes from paused it.
	Active bool
	// Waiting is set while nobody chose this repository: GitHub shared it with all the others of its account, and the person has not turned it on or off. It is not active then.
	Waiting bool
}

// Paused reports whether the person turned the repository off.
func (r Repository) Paused() bool { return !r.Active && !r.Waiting }

type AuditEvent struct {
	ID        int64
	UserID    int64
	Action    string
	Subject   string
	CreatedAt time.Time
}

type Store interface {
	UpsertUser(ctx context.Context, githubID int64, login, name, avatarURL string) (User, error)
	UserByID(ctx context.Context, id int64) (User, error)
	SetGitHubCreatedAt(ctx context.Context, userID int64, at time.Time) error

	CreateSession(ctx context.Context, userID int64, tokenHash string, expiresAt time.Time) (Session, error)
	SessionByHash(ctx context.Context, tokenHash string) (Session, error)
	DeleteSession(ctx context.Context, tokenHash string) error
	DeleteExpiredSessions(ctx context.Context, now time.Time) error

	// UpsertInstallation makes the user the owner only when the installation has
	// none. A zero userID leaves it without one.
	UpsertInstallation(ctx context.Context, userID, githubID int64, accountLogin string) (Installation, error)
	// InstallationsByUser returns the installations that the user owns or sees a
	// repository of.
	InstallationsByUser(ctx context.Context, userID int64) ([]Installation, error)
	// ReplaceRepositories sets which repositories of an installation the user
	// sees. The list must come from GitHub under the user's own authorization.
	// A new repository is active unless it is Waiting, and one that waited becomes
	// active when it does not any more. What the person turned on or off stays.
	ReplaceRepositories(ctx context.Context, userID, installationID int64, repos []Repository) error
	// KeepInstallations hides the repositories of all other installations from
	// the user.
	KeepInstallations(ctx context.Context, userID int64, installationGitHubIDs []int64) error
	// RemoveInstallation, RemoveRepositories and UpdateRepository follow changes
	// on GitHub. They never make a repository visible to anyone.
	RemoveInstallation(ctx context.Context, installationGitHubID int64) error
	RemoveRepositories(ctx context.Context, installationGitHubID int64, githubIDs []int64) error
	UpdateRepository(ctx context.Context, githubID int64, fullName string, private bool) error
	RepositoriesByUser(ctx context.Context, userID int64) ([]Repository, error)
	RepositoryByGitHubID(ctx context.Context, userID, githubID int64) (Repository, error)
	SetRepositoryActive(ctx context.Context, userID, githubID int64, active bool) (Repository, error)

	SaveGitHubToken(ctx context.Context, userID int64, ciphertext []byte) error
	GitHubToken(ctx context.Context, userID int64) ([]byte, error)
	// UpdateGitHubToken replaces the token with what update returns. Updates of
	// one user run one after another, and update must not use the store.
	UpdateGitHubToken(ctx context.Context, userID int64, update func(ciphertext []byte) ([]byte, error)) error

	AddAudit(ctx context.Context, userID int64, action, subject string) error
	AuditByUser(ctx context.Context, userID int64, limit int) ([]AuditEvent, error)
	AuditPageByUser(ctx context.Context, userID int64, limit, offset int) ([]AuditEvent, int, error)

	Balance(ctx context.Context, userID int64) (int64, error)
	ReservedPlatformCredits(ctx context.Context, userID int64, rateForOS func(string) (int64, bool)) (int64, error)
	AddCredits(ctx context.Context, userID int64, deltaCredits int64, os string, minutes, creditsPerMinute int64, reason string) error
	Ledger(ctx context.Context, userID int64, limit int) ([]LedgerEntry, error)
	UserByLogin(ctx context.Context, login string) (User, error)

	CreateCloudAccount(ctx context.Context, userID int64, name, project, zone, machineType, image, network, subnet string, ciphertext []byte, now time.Time) (CloudAccount, error)
	UpdateCloudAccount(ctx context.Context, userID, id int64, name, project, zone, machineType, image, network, subnet string, ciphertext []byte, now time.Time) (CloudAccount, error)
	CloudAccountsByUser(ctx context.Context, userID int64) ([]CloudAccount, error)
	CloudAccountByID(ctx context.Context, userID, id int64) (CloudAccount, error)
	CloudAccountCredentials(ctx context.Context, userID, id int64) (CloudAccount, []byte, error)
	RevokeCloudAccount(ctx context.Context, userID, id int64, now time.Time) (CloudAccount, error)

	CreateAgentEnrollToken(ctx context.Context, userID int64, tokenHash string, expiresAt time.Time, source string) (AgentEnrollToken, error)
	CreateCloudEnrollToken(ctx context.Context, userID, cloudAccountID int64, instanceName, tokenHash string, expiresAt time.Time) (AgentEnrollToken, error)
	CreateCloudAgentPlaceholder(ctx context.Context, userID, cloudAccountID int64, instanceName, labels string, maxJobs int) (Agent, error)
	ClaimCloudAgent(ctx context.Context, cloudAccountID int64, instanceName string, agent Agent, tokenHash string) (Agent, error)
	SetAgentCleanupFailed(ctx context.Context, id int64, failed bool) error
	CloudAgentsByAccount(ctx context.Context, cloudAccountID int64) ([]Agent, error)
	UnenrolledCloudAgents(ctx context.Context, before time.Time) ([]Agent, error)
	SetAgentProvisionError(ctx context.Context, id int64, message string) error
	CleanupAgentsByUser(ctx context.Context, userID int64) ([]Agent, error)
	ConsumeAgentEnrollToken(ctx context.Context, tokenHash string, now time.Time) (AgentEnrollToken, error)
	CreateAgent(ctx context.Context, agent Agent, tokenHash string) (Agent, error)
	AgentByTokenHash(ctx context.Context, tokenHash string) (Agent, error)
	AgentByID(ctx context.Context, userID, id int64) (Agent, error)
	AgentsByUser(ctx context.Context, userID int64) ([]Agent, error)
	AgentsPageByUser(ctx context.Context, userID int64, limit, offset int) ([]Agent, int, error)
	PlatformAgents(ctx context.Context) ([]Agent, error)
	AgentRecord(ctx context.Context, id int64) (Agent, error)
	RevokeAgent(ctx context.Context, userID, id int64, now time.Time) (Agent, error)
	RecordAgentMetrics(ctx context.Context, id int64, metrics AgentMetrics, now time.Time) error
	UpdateAgentCapabilities(ctx context.Context, id int64, labels string, maxJobs int) error
	UpsertAgentRunner(ctx context.Context, agentID int64, runnerName, repository, labels, state string) error
	AgentRunnersByUser(ctx context.Context, userID int64) ([]AgentRunner, error)
	AgentRunnersByAgent(ctx context.Context, agentID int64) ([]AgentRunner, error)
	AgentRunner(ctx context.Context, agentID int64, runnerName string) (AgentRunner, error)
	SetAgentRunnerRemoval(ctx context.Context, agentID int64, runnerName, state, errMsg string, now time.Time) error
	AgentRunnersPendingRemovalByUser(ctx context.Context, userID int64) ([]AgentRunner, error)
	AgentIDByRunnerName(ctx context.Context, runnerName string) (int64, error)
	RecordRunnerEvent(ctx context.Context, event RunnerEvent) error
	RunnerEventsByUser(ctx context.Context, userID int64, limit int) ([]RunnerEvent, error)
	AgentActiveJobs(ctx context.Context, agentID int64) (int, error)
	CreateAgentGroup(ctx context.Context, userID int64, name string) (AgentGroup, error)
	AgentGroupsByUser(ctx context.Context, userID int64) ([]AgentGroup, error)
	AssignAgentGroup(ctx context.Context, userID, id int64, groupID *int64) (Agent, error)
	SetPoolGroup(ctx context.Context, userID int64, repository, labels string, groupID int64) (PoolGroup, error)
	DeletePoolGroup(ctx context.Context, userID, id int64) error
	PoolGroupsByUser(ctx context.Context, userID int64) ([]PoolGroup, error)
	PoolGroupFor(ctx context.Context, userID int64, repository, labels string) (int64, error)

	RepositoryOwner(ctx context.Context, fullName string, installationGitHubID int64) (Repository, int64, error)
	RepositoryForUser(ctx context.Context, userID int64, fullName string) (Repository, int64, error)
	// RepositoryDispatch returns a repository for the shared agents. Its Active
	// is that of the installation's owner, and false when there is none or the
	// owner does not see the repository.
	RepositoryDispatch(ctx context.Context, fullName string) (Repository, int64, int64, error)
	PendingJobUserIDs(ctx context.Context) ([]int64, error)
	JobRecord(ctx context.Context, id int64) (Job, error)
	ChargeJobUsage(ctx context.Context, jobID, userID, deltaCredits, minutes, creditsPerMinute int64, os string) (bool, error)
	UpsertJob(ctx context.Context, job Job, now time.Time) (Job, error)
	JobByGitHubID(ctx context.Context, githubJobID int64) (Job, error)
	JobByRunnerName(ctx context.Context, runnerName string) (Job, error)
	JobByID(ctx context.Context, userID, id int64) (Job, error)
	JobsByUser(ctx context.Context, userID int64, limit int) ([]Job, error)
	JobsPageByUser(ctx context.Context, userID int64, limit, offset int) ([]Job, int, error)
	ActiveJobsByUser(ctx context.Context, userID int64) ([]Job, error)
	PendingJobs(ctx context.Context, userID int64) ([]Job, error)
	AcceptJob(ctx context.Context, id, agentID int64, now time.Time) (Job, bool, error)
	ReleaseJobIfAccepted(ctx context.Context, id int64, now time.Time) (bool, error)
	SetJobAgent(ctx context.Context, id, agentID int64) error
	SetJobRunner(ctx context.Context, id int64, runnerName string) error
	StartJob(ctx context.Context, githubJobID int64, runnerName string, now time.Time) (Job, error)
	FinishJob(ctx context.Context, githubJobID int64, state JobState, conclusion string, now time.Time) (Job, error)
	FailAgentJobs(ctx context.Context, agentID int64, now time.Time) ([]int64, error)
	// StaleJobs leaves out the jobs of on-demand machines, which OpenClassJobs returns for a check with GitHub.
	StaleJobs(ctx context.Context, before time.Time, limit int) ([]Job, error)
	// OpenClassJobs returns the jobs of all users that wait for or run on an on-demand machine, the oldest first.
	OpenClassJobs(ctx context.Context) ([]Job, error)
	CreateMachine(ctx context.Context, machine Machine) (Machine, error)
	// UpdateMachine saves the machine as change leaves it, unless change returns false. Changes of one machine run one after another, and change must not use the store.
	UpdateMachine(ctx context.Context, id int64, change func(*Machine) bool) (Machine, error)
	MachineByName(ctx context.Context, name string) (Machine, error)
	// OpenMachines returns the machines of all users whose instance or runner may still exist, the oldest first.
	OpenMachines(ctx context.Context) ([]Machine, error)
	// MachinesByUser returns the user's machines that have not ended, or ended after a time, the newest first.
	MachinesByUser(ctx context.Context, userID int64, endedAfter time.Time) ([]Machine, error)
	AddJobLedger(ctx context.Context, entry JobLedgerEntry) (bool, error)
	JobLedger(ctx context.Context, jobID int64) ([]JobLedgerEntry, error)
	JobLedgerPage(ctx context.Context, jobID int64, limit, offset int) ([]JobLedgerEntry, int, error)
	AppendJobLogs(ctx context.Context, jobID, agentID int64, runnerName, logFile string, startOffset int64, lines []string, now time.Time) (int, error)
	LatestJobByRunnerName(ctx context.Context, agentID int64, runnerName string) (Job, error)
	JobLogTail(ctx context.Context, jobID int64, limit int) ([]JobLogLine, error)
	JobLogsAfter(ctx context.Context, jobID, afterID int64, limit int) ([]JobLogLine, error)
	TrimJobLogs(ctx context.Context, jobID int64, maxLines int) error
	PruneJobLogs(ctx context.Context, before time.Time) (int64, error)
	HasWebhookDelivery(ctx context.Context, deliveryID string) (bool, error)
	InsertWebhookDelivery(ctx context.Context, deliveryID, event string, now time.Time) (bool, error)
	RecordIgnoredJob(ctx context.Context, job IgnoredJob, now time.Time) error
	IgnoredJobsByUser(ctx context.Context, userID int64, limit int) ([]IgnoredJob, error)
	PruneIgnoredJobs(ctx context.Context, before time.Time) (int64, error)
	UserIDByInstallationGitHubID(ctx context.Context, githubID int64) (int64, error)
	PruneWebhookDeliveries(ctx context.Context, before time.Time) (int64, error)

	WorkspaceStore
	SourceRepositoryStore
	AccessStore
	BuildStore
	BuildTriggerStore
	EventStore
	MailStore
	DeviceMessageStore
	SealedStore
	BuildCreditStore
	UsageStore
	APITokenStore
	APIRequestStore
	ExitStore

	Ping(ctx context.Context) error
	Close()
}
