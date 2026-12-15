package store

import (
	"context"
	"time"
)

// Dump is a portable snapshot of business data. It never contains sessions,
// token hashes, private keys or GitHub access tokens.
type Dump struct {
	Version       int                `json:"version"`
	ExportedAt    time.Time          `json:"exported_at"`
	Users         []DumpUser         `json:"users"`
	Installations []DumpInstallation `json:"installations"`
	Repositories  []DumpRepository   `json:"repositories"`
	Agents        []DumpAgent        `json:"agents"`
	Groups        []DumpGroup        `json:"groups"`
	CloudAccounts []DumpCloudAccount `json:"cloud_accounts"`
	Audit         []DumpAudit        `json:"audit"`
}

type DumpUser struct {
	GitHubID  int64     `json:"github_id"`
	Login     string    `json:"login"`
	Name      string    `json:"name"`
	AvatarURL string    `json:"avatar_url"`
	CreatedAt time.Time `json:"created_at"`
}

type DumpInstallation struct {
	UserGitHubID int64     `json:"user_github_id"`
	GitHubID     int64     `json:"github_id"`
	AccountLogin string    `json:"account_login"`
	CreatedAt    time.Time `json:"created_at"`
}

type DumpRepository struct {
	InstallationGitHubID int64  `json:"installation_github_id"`
	GitHubID             int64  `json:"github_id"`
	FullName             string `json:"full_name"`
	Private              bool   `json:"private"`
}

type DumpAgent struct {
	UserGitHubID int64     `json:"user_github_id"`
	Name         string    `json:"name"`
	Labels       string    `json:"labels"`
	Source       string    `json:"source"`
	OS           string    `json:"os"`
	Arch         string    `json:"arch"`
	MaxJobs      int       `json:"max_jobs"`
	CreatedAt    time.Time `json:"created_at"`
}

type DumpGroup struct {
	UserGitHubID int64     `json:"user_github_id"`
	Name         string    `json:"name"`
	CreatedAt    time.Time `json:"created_at"`
}

type DumpCloudAccount struct {
	UserGitHubID int64     `json:"user_github_id"`
	Provider     string    `json:"provider"`
	Name         string    `json:"name"`
	Project      string    `json:"project"`
	Zone         string    `json:"zone"`
	MachineType  string    `json:"machine_type"`
	Image        string    `json:"image"`
	CreatedAt    time.Time `json:"created_at"`
}

type DumpAudit struct {
	UserGitHubID int64     `json:"user_github_id"`
	Action       string    `json:"action"`
	Subject      string    `json:"subject"`
	CreatedAt    time.Time `json:"created_at"`
}

// Exporter moves business data between deployments, for example when an
// installation moves from one GitHub organization to another.
type Exporter interface {
	Export(ctx context.Context) (Dump, error)
	Import(ctx context.Context, dump Dump) error
}
