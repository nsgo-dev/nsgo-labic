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
	ID           int64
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
	Active         bool
}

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

	UpsertInstallation(ctx context.Context, userID, githubID int64, accountLogin string) (Installation, error)
	InstallationsByUser(ctx context.Context, userID int64) ([]Installation, error)
	ReplaceRepositories(ctx context.Context, installationID int64, repos []Repository) error
	RepositoriesByUser(ctx context.Context, userID int64) ([]Repository, error)
	RepositoryByGitHubID(ctx context.Context, userID, githubID int64) (Repository, error)
	SetRepositoryActive(ctx context.Context, userID, githubID int64, active bool) (Repository, error)

	SaveGitHubToken(ctx context.Context, userID int64, ciphertext []byte) error
	GitHubToken(ctx context.Context, userID int64) ([]byte, error)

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
	StaleJobs(ctx context.Context, before time.Time, limit int) ([]Job, error)
	AddJobLedger(ctx context.Context, entry JobLedgerEntry) (bool, error)
	JobLedger(ctx context.Context, jobID int64) ([]JobLedgerEntry, error)
	JobLedgerPage(ctx context.Context, jobID int64, limit, offset int) ([]JobLedgerEntry, int, error)
	AppendJobLogs(ctx context.Context, jobID, agentID int64, runnerName, logFile string, startOffset int64, lines []string, now time.Time) (int, error)
	LatestJobByRunnerName(ctx context.Context, agentID int64, runnerName string) (Job, error)
	JobLogTail(ctx context.Context, jobID int64, limit int) ([]JobLogLine, error)
	JobLogsAfter(ctx context.Context, jobID, afterID int64, limit int) ([]JobLogLine, error)
	TrimJobLogs(ctx context.Context, jobID int64, maxLines int) error
	PruneJobLogs(ctx context.Context, before time.Time) (int64, error)
	InsertWebhookDelivery(ctx context.Context, deliveryID, event string, now time.Time) (bool, error)
	RecordIgnoredJob(ctx context.Context, job IgnoredJob, now time.Time) error
	IgnoredJobsByUser(ctx context.Context, userID int64, limit int) ([]IgnoredJob, error)
	PruneIgnoredJobs(ctx context.Context, before time.Time) (int64, error)
	UserIDByInstallationGitHubID(ctx context.Context, githubID int64) (int64, error)
	PruneWebhookDeliveries(ctx context.Context, before time.Time) (int64, error)

	WorkspaceStore
	BuildStore
	BuildTriggerStore
	BuildCreditStore

	Ping(ctx context.Context) error
	Close()
}
