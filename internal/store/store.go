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
var ErrConflict = errors.New("store: conflict")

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
	RunnerByTokenHash(ctx context.Context, tokenHash string) (Runner, error)
	EnrollRunner(ctx context.Context, tokenHash, agentTokenHash string, now time.Time) (Runner, error)
	RunnerByID(ctx context.Context, userID, id int64) (Runner, error)
	RunnersByUser(ctx context.Context, userID int64) ([]Runner, error)
	Heartbeat(ctx context.Context, runnerID int64, agentTokenHash string, next RunnerState, now time.Time) (Runner, bool, error)
	RevokeRunner(ctx context.Context, userID, id int64, now time.Time) (Runner, error)
	ReleaseRunner(ctx context.Context, id int64, now time.Time) error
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

	ReportMachineSpecs(ctx context.Context, id int64, specs MachineSpecs, now time.Time) error
	ReportMachineUsage(ctx context.Context, id int64, usage MachineUsage, now time.Time) error
	CreateAgentGroup(ctx context.Context, userID int64, name string) (AgentGroup, error)
	AgentGroupsByUser(ctx context.Context, userID int64) ([]AgentGroup, error)
	AssignMachineGroup(ctx context.Context, userID, machineID int64, groupID *int64) error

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

	Ping(ctx context.Context) error
	Close()
}
