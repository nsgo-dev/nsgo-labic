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

	CreateSession(ctx context.Context, userID int64, tokenHash string, expiresAt time.Time) (Session, error)
	SessionByHash(ctx context.Context, tokenHash string) (Session, error)
	DeleteSession(ctx context.Context, tokenHash string) error
	DeleteExpiredSessions(ctx context.Context, now time.Time) error

	UpsertInstallation(ctx context.Context, userID, githubID int64, accountLogin string) (Installation, error)
	InstallationsByUser(ctx context.Context, userID int64) ([]Installation, error)
	ReplaceRepositories(ctx context.Context, installationID int64, repos []Repository) error
	RepositoriesByUser(ctx context.Context, userID int64) ([]Repository, error)
	RepositoryByGitHubID(ctx context.Context, userID, githubID int64) (Repository, error)

	SaveGitHubToken(ctx context.Context, userID int64, ciphertext []byte) error
	GitHubToken(ctx context.Context, userID int64) ([]byte, error)

	AddAudit(ctx context.Context, userID int64, action, subject string) error
	AuditByUser(ctx context.Context, userID int64, limit int) ([]AuditEvent, error)

	CreateRunner(ctx context.Context, userID, repositoryID int64, machineID *int64, tokenHash, label string, expiresAt time.Time, computeSource, os string, creditsPerMinute int64) (Runner, error)
	CreateAgentRunner(ctx context.Context, userID, repositoryID, agentID int64, label string, expiresAt time.Time) (Runner, error)
	ClaimAgentRunner(ctx context.Context, agentID int64, agentTokenHash string, now time.Time) (Runner, bool, error)
	ActiveAgentRunner(ctx context.Context, agentID int64) (bool, error)
	RunnerByTokenHash(ctx context.Context, tokenHash string) (Runner, error)
	EnrollRunner(ctx context.Context, tokenHash, agentTokenHash string, now time.Time) (Runner, error)
	RunnerByID(ctx context.Context, userID, id int64) (Runner, error)
	RunnersByUser(ctx context.Context, userID int64) ([]Runner, error)
	Heartbeat(ctx context.Context, runnerID int64, agentTokenHash string, next RunnerState, now time.Time) (Runner, bool, error)
	RevokeRunner(ctx context.Context, userID, id int64, now time.Time) (Runner, error)
	ReleaseRunner(ctx context.Context, id int64, now time.Time) error
	ReleaseAgentRunner(ctx context.Context, id int64, agentTokenHash string, now time.Time) error
	ExpireRunners(ctx context.Context, now time.Time) error
	ActiveRunnerCount(ctx context.Context, userID int64) (int, error)

	CreateMachine(ctx context.Context, userID int64, name, labels, tokenHash string, cloudAccountID *int64) (Machine, error)
	SetMachineInstance(ctx context.Context, id int64, instance string) error
	SetMachineCleanupFailed(ctx context.Context, id int64, failed bool) error
	MachineByTokenHash(ctx context.Context, tokenHash string) (Machine, error)
	MachineByID(ctx context.Context, userID, id int64) (Machine, error)
	MachinesByUser(ctx context.Context, userID int64) ([]Machine, error)
	RevokeMachine(ctx context.Context, userID, id int64, now time.Time) (Machine, error)
	TouchMachine(ctx context.Context, id int64, tokenHash string, now time.Time) (Machine, error)
	ClaimRunner(ctx context.Context, machineID int64, agentTokenHash string, now time.Time) (Runner, bool, error)
	RecordRunnerBilling(ctx context.Context, runnerID, minutes, credits int64) error

	CreateSystemMachine(ctx context.Context, name, labels, os, tokenHash string) (Machine, error)
	OpenSystemMachineByOS(ctx context.Context, os string) (Machine, error)
	SystemMachines(ctx context.Context) ([]Machine, error)

	Balance(ctx context.Context, userID int64) (int64, error)
	AddCredits(ctx context.Context, userID int64, deltaCredits int64, os string, minutes, creditsPerMinute int64, reason string, runnerID *int64) error
	Ledger(ctx context.Context, userID int64, limit int) ([]LedgerEntry, error)
	UserByLogin(ctx context.Context, login string) (User, error)

	CreateCloudAccount(ctx context.Context, userID int64, name, project, zone, machineType, image string, ciphertext []byte, now time.Time) (CloudAccount, error)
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
	CleanupAgentsByUser(ctx context.Context, userID int64) ([]Agent, error)
	ConsumeAgentEnrollToken(ctx context.Context, tokenHash string, now time.Time) (AgentEnrollToken, error)
	CreateAgent(ctx context.Context, agent Agent, tokenHash string) (Agent, error)
	AgentByTokenHash(ctx context.Context, tokenHash string) (Agent, error)
	AgentByID(ctx context.Context, userID, id int64) (Agent, error)
	AgentsByUser(ctx context.Context, userID int64) ([]Agent, error)
	PlatformAgents(ctx context.Context) ([]Agent, error)
	AgentRecord(ctx context.Context, id int64) (Agent, error)
	RevokeAgent(ctx context.Context, userID, id int64, now time.Time) (Agent, error)
	RecordAgentMetrics(ctx context.Context, id int64, metrics AgentMetrics, now time.Time) error
	UpdateAgentCapabilities(ctx context.Context, id int64, labels string, maxJobs int) error
	UpsertAgentRunner(ctx context.Context, agentID int64, runnerName, repository, labels, state string) error
	AgentRunnersByUser(ctx context.Context, userID int64) ([]AgentRunner, error)
	AgentIDByRunnerName(ctx context.Context, runnerName string) (int64, error)
	RecordRunnerEvent(ctx context.Context, event RunnerEvent) error
	RunnerEventsByUser(ctx context.Context, userID int64, limit int) ([]RunnerEvent, error)
	AgentActiveJobs(ctx context.Context, agentID int64) (int, error)
	CreateAgentGroup(ctx context.Context, userID int64, name string) (AgentGroup, error)
	AgentGroupsByUser(ctx context.Context, userID int64) ([]AgentGroup, error)
	AssignAgentGroup(ctx context.Context, userID, id int64, groupID *int64) (Agent, error)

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
	PendingJobs(ctx context.Context, userID int64) ([]Job, error)
	AcceptJob(ctx context.Context, id, agentID int64, now time.Time) (Job, bool, error)
	ReleaseJobIfAccepted(ctx context.Context, id int64, now time.Time) (bool, error)
	SetJobAgent(ctx context.Context, id, agentID int64) error
	SetJobRunner(ctx context.Context, id int64, runnerName string) error
	StartJob(ctx context.Context, githubJobID int64, runnerName string, now time.Time) (Job, error)
	FinishJob(ctx context.Context, githubJobID int64, state JobState, conclusion string, now time.Time) (Job, error)
	FailAgentJobs(ctx context.Context, agentID int64, now time.Time) ([]int64, error)
	AddJobLedger(ctx context.Context, entry JobLedgerEntry) (bool, error)
	JobLedger(ctx context.Context, jobID int64) ([]JobLedgerEntry, error)
	InsertWebhookDelivery(ctx context.Context, deliveryID, event string) (bool, error)

	Ping(ctx context.Context) error
	Close()
}
