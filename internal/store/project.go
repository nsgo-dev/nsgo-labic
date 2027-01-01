package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// ProjectConnection contains only missing credentials. An existing key is never replaced by onboarding.
type ProjectConnection struct {
	WorkspaceID, RepositoryGitHubID int64
	Tag                             string
	Secrets                         []BuildSecret
	Trigger                         *BuildTrigger
}

// ConnectProject commits the signing material, tag authorization and optional store trigger together.
func (p *Postgres) ConnectProject(ctx context.Context, c ProjectConnection) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	w, r := c.WorkspaceID, c.RepositoryGitHubID
	var exists bool
	err = tx.QueryRow(ctx, `select true from workspace_repositories where workspace_id=$1 and repository_github_id=$2 for update`, w, r).Scan(&exists)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	for _, s := range c.Secrets {
		result, err := tx.Exec(ctx, `insert into build_secrets (workspace_id, repository_github_id, kind, name, ciphertext, detail, expires_at, updated_at, key_id, wrapped_key)
   values ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) on conflict do nothing`, w, r, s.Kind, s.Name, s.Ciphertext, s.Detail, s.ExpiresAt, s.UpdatedAt, s.KeyID, s.WrappedKey)
		if err != nil {
			return err
		}
		if result.RowsAffected() != 1 {
			return ErrConflict
		}
	}
	if c.Tag != "" {
		if _, err = tx.Exec(ctx, `insert into build_signing_rules (workspace_id, repository_github_id, ref_kind, pattern) values ($1,$2,'tag',$3) on conflict do nothing`, w, r, c.Tag); err != nil {
			return err
		}
	}
	if c.Trigger != nil {
		if _, err = addTrigger(ctx, tx, *c.Trigger); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func (m *Memory) ConnectProject(_ context.Context, c ProjectConnection) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	w, r := c.WorkspaceID, c.RepositoryGitHubID
	found := false
	for _, repo := range m.workspaces.repos {
		if repo.WorkspaceID == w && repo.GitHubID == r {
			found = true
			break
		}
	}
	if !found {
		return ErrNotFound
	}
	for i, s := range c.Secrets {
		for _, other := range m.builds.secrets {
			if other.WorkspaceID == w && other.RepositoryGitHubID == r && other.Kind == s.Kind && other.Name == s.Name {
				return ErrConflict
			}
		}
		for _, other := range c.Secrets[:i] {
			if other.Kind == s.Kind && other.Name == s.Name {
				return ErrConflict
			}
		}
	}
	if c.Trigger != nil {
		if _, err := m.addTriggerLocked(*c.Trigger); err != nil {
			return err
		}
	}
	for _, s := range c.Secrets {
		s.ID, s.WorkspaceID, s.RepositoryGitHubID = m.id(), w, r
		m.builds.secrets = append(m.builds.secrets, s)
	}
	if c.Tag != "" {
		rule := memorySigningRule{workspaceID: w, SigningRule: SigningRule{RepositoryGitHubID: r, RefKind: RefTag, Pattern: c.Tag}}
		for _, stored := range m.workspaces.rules {
			if stored == rule {
				return nil
			}
		}
		m.workspaces.rules = append(m.workspaces.rules, rule)
	}
	return nil
}
