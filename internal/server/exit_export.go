package server

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/plans"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

// workspaceExport is what NSGo Cloud keeps about a workspace. It has no logs, which each build's page has, and no value of a secret, which nobody can read again.
type workspaceExport struct {
	ExportedAt   time.Time             `json:"exported_at"`
	Workspace    cloudapi.WorkspaceRef `json:"workspace"`
	Plan         cloudapi.Plan         `json:"plan"`
	CreatedAt    time.Time             `json:"created_at"`
	Members      []cloudapi.Member     `json:"members"`
	Invitations  []cloudapi.Invitation `json:"invitations"`
	Repositories []cloudapi.Repository `json:"repositories"`
	Sources      []exportedSource      `json:"source_repositories"`
	SigningRefs  []exportedRule        `json:"signing_refs"`
	Secrets      []exportedSecret      `json:"secrets"`
	Triggers     []exportedTrigger     `json:"triggers"`
	Hosts        []cloudapi.Host       `json:"hosts"`
	Builds       []exportedBuild       `json:"builds"`
	Credits      []exportedCredits     `json:"credits"`
	AuditLog     []cloudapi.Event      `json:"audit_log"`
}

// exportedSource is another private repository that the builds of one may read.
type exportedSource struct {
	RepositoryID string `json:"repository_id"`
	SourceID     string `json:"source_id"`
	FullName     string `json:"full_name"`
	AllowedBy    string `json:"allowed_by"`
}

type exportedRule struct {
	RepositoryID string `json:"repository_id"`
	Kind         string `json:"kind"`
	Pattern      string `json:"pattern"`
}

type exportedSecret struct {
	RepositoryID string `json:"repository_id"`
	Kind         string `json:"kind"`
	Name         string `json:"name"`
	Detail       string `json:"detail,omitempty"`
	// Systems and Packages narrow a variable or file to some builds.
	Systems   []string   `json:"systems,omitempty"`
	Packages  string     `json:"packages,omitempty"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	UpdatedAt time.Time  `json:"updated_at"`
}

type exportedTrigger struct {
	RepositoryID string                 `json:"repository_id"`
	Kind         string                 `json:"kind"`
	Pattern      string                 `json:"pattern"`
	AppDir       string                 `json:"app_dir"`
	Target       string                 `json:"target"`
	Channel      string                 `json:"channel,omitempty"`
	Signing      cloudapi.SigningPolicy `json:"signing,omitempty"`
	CreatedBy    string                 `json:"created_by"`
	CreatedAt    time.Time              `json:"created_at"`
}

type exportedBuild struct {
	cloudapi.Build
	Reason     string             `json:"reason,omitempty"`
	SignedWith []string           `json:"signed_with"`
	Packages   []cloudapi.Package `json:"packages"`
}

type exportedCredits struct {
	Credits     int64     `json:"credits"`
	Description string    `json:"description"`
	CreatedAt   time.Time `json:"created_at"`
}

const exportPageRows = 500

// exportWorkspace collects what an owner can take along.
func (s *Server) exportWorkspace(ctx context.Context, workspace store.Membership) (workspaceExport, error) {
	plan := plans.ForWorkspace(workspace.Workspace)
	export := workspaceExport{
		ExportedAt: s.now().UTC(), Workspace: workspaceRef(workspace), Plan: cloudapi.Plan{ID: plan.ID, Name: plan.Name}, CreatedAt: workspace.CreatedAt.UTC(),
		Secrets: []exportedSecret{}, Builds: []exportedBuild{}, AuditLog: []cloudapi.Event{},
	}
	if err := requireRole(workspace.Role, store.RoleOwner); err != nil {
		return export, err
	}
	var err error
	load := func(step func() error) {
		if err == nil {
			err = step()
		}
	}
	load(func() (e error) { export.Members, e = s.workspaceMembers(ctx, workspace); return })
	load(func() (e error) { export.Invitations, e = s.sentInvitations(ctx, workspace); return })
	load(func() (e error) { export.Hosts, e = s.workspaceHosts(ctx, workspace); return })
	load(func() error {
		repositories, err := s.store.WorkspaceRepositories(ctx, workspace.ID)
		export.Repositories = apiAll(repositories, apiRepository)
		for _, repository := range repositories {
			if err != nil {
				break
			}
			var secrets []store.BuildSecret
			secrets, err = s.store.BuildSecrets(ctx, workspace.ID, repository.GitHubID)
			export.Secrets = append(export.Secrets, apiAll(secrets, func(secret store.BuildSecret) exportedSecret {
				return exportedSecret{
					RepositoryID: apiID(secret.RepositoryGitHubID), Kind: secret.Kind, Name: secret.Name, Detail: secret.Detail,
					Systems: secret.Scope.Systems, Packages: secret.Scope.Packages,
					ExpiresAt: apiTime(secret.ExpiresAt), UpdatedAt: secret.UpdatedAt.UTC(),
				}
			})...)
		}
		return err
	})
	load(func() error {
		sources, err := s.store.SourceRepositories(ctx, workspace.ID)
		export.Sources = apiAll(sources, func(source store.SourceRepository) exportedSource {
			return exportedSource{RepositoryID: apiID(source.RepositoryGitHubID), SourceID: apiID(source.GitHubID), FullName: source.FullName, AllowedBy: source.Login}
		})
		return err
	})
	load(func() error {
		rules, err := s.store.SigningRules(ctx, workspace.ID)
		export.SigningRefs = apiAll(rules, func(rule store.SigningRule) exportedRule {
			return exportedRule{RepositoryID: apiID(rule.RepositoryGitHubID), Kind: rule.RefKind, Pattern: rule.Pattern}
		})
		return err
	})
	load(func() error {
		triggers, err := s.store.BuildTriggers(ctx, workspace.ID)
		export.Triggers = apiAll(triggers, func(t store.BuildTrigger) exportedTrigger {
			return exportedTrigger{
				RepositoryID: apiID(t.RepositoryGitHubID), Kind: t.RefKind, Pattern: t.Pattern, AppDir: t.AppDir, Target: t.Target, Channel: t.Channel,
				Signing: t.SigningPolicy, CreatedBy: t.CreatedBy, CreatedAt: t.CreatedAt.UTC(),
			}
		})
		return err
	})
	load(func() error {
		entries, err := s.store.BuildCreditEntries(ctx, workspace.ID, auditExportRows)
		export.Credits = apiAll(entries, func(entry store.CreditEntry) exportedCredits {
			return exportedCredits{Credits: entry.Credits, Description: entry.Description, CreatedAt: entry.CreatedAt.UTC()}
		})
		return err
	})
	load(func() error {
		for before := int64(0); ; {
			builds, err := s.store.BuildsByWorkspace(ctx, workspace.ID, store.BuildFilter{Before: before, Limit: exportPageRows})
			if err != nil {
				return err
			}
			for _, build := range builds {
				before = build.ID
				packages := []store.BuildArtifact{}
				if build.FinishedAt == nil || build.FinishedAt.AddDate(0, 0, build.RetentionDays).After(s.now()) {
					if packages, err = s.store.BuildArtifacts(ctx, build.ID); err != nil {
						return err
					}
				}
				export.Builds = append(export.Builds, exportedBuild{
					Build: apiBuild(build), Reason: build.Reason, SignedWith: append([]string{}, build.SignedWith...), Packages: apiAll(packages, apiPackage),
				})
			}
			if len(builds) < exportPageRows {
				return nil
			}
		}
	})
	load(func() error {
		for before := int64(0); ; {
			events, err := s.store.WorkspaceEvents(ctx, workspace.ID, before, exportPageRows)
			if err != nil {
				return err
			}
			export.AuditLog = append(export.AuditLog, apiAll(events, apiEvent)...)
			if len(events) < exportPageRows {
				return nil
			}
			before = events[len(events)-1].ID
		}
	})
	return export, err
}

func (s *Server) handleWorkspaceExport(w http.ResponseWriter, r *http.Request) {
	user, workspace, ok := s.leavingUser(w, r, store.RoleOwner)
	if !ok {
		return
	}
	ctx, cancel := contextWithTimeout(r, githubSyncTime)
	defer cancel()
	export, err := s.exportWorkspace(ctx, workspace)
	if err != nil {
		s.buildFailure(w, r, "Could not collect the data. Try again.", err)
		return
	}
	s.auditWorkspace(ctx, workspace.ID, user.Login, "workspace_exported", "")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="workspace-`+apiID(workspace.ID)+`.json"`)
	w.Header().Set("Cache-Control", "private, no-store")
	// The export of an old workspace is large.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(5 * time.Minute))
	out := json.NewEncoder(w)
	out.SetIndent("", "  ")
	if err := out.Encode(export); err != nil {
		slog.Warn("send workspace export failed", "workspace", workspace.ID, "error", err)
	}
}
