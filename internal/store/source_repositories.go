package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
)

// SourceRepository is a private repository that the builds of another one may read, for a Go module or a submodule.
type SourceRepository struct {
	WorkspaceID int64
	// RepositoryGitHubID is the repository that is built.
	RepositoryGitHubID int64
	// GitHubID and FullName are the repository that its builds read.
	GitHubID int64
	FullName string
	// UserID is the admin whose access counts.
	UserID int64
	// Login is the admin's name on GitHub now. AllowSourceRepository ignores it.
	Login     string
	CreatedAt time.Time
}

type SourceRepositoryStore interface {
	// AllowSourceRepository adds the repository, or replaces who allowed it. ErrNotFound means that the repository that is built is not in the workspace, or that the admin deleted the account, and a QuotaError that its builds read most others already.
	AllowSourceRepository(ctx context.Context, source SourceRepository, most int) error
	// SourceRepositories returns those of a whole workspace.
	SourceRepositories(ctx context.Context, workspaceID int64) ([]SourceRepository, error)
	// DeleteSourceRepository returns what it deleted.
	DeleteSourceRepository(ctx context.Context, workspaceID, repositoryGitHubID, githubID int64) (SourceRepository, error)
}

func tooManySources(most int) error {
	return &QuotaError{Code: cloudapi.CodeLimitReached, Reason: fmt.Sprintf("Builds of this repository may read %d others already. Remove one first.", most)}
}

func (m *Memory) AllowSourceRepository(_ context.Context, source SourceRepository, most int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !slices.ContainsFunc(m.workspaces.repos, func(r WorkspaceRepository) bool {
		return r.WorkspaceID == source.WorkspaceID && r.GitHubID == source.RepositoryGitHubID
	}) || !m.userLivesLocked(source.UserID) {
		return ErrNotFound
	}
	source.Login = ""
	if at := m.sourceLocked(source.WorkspaceID, source.RepositoryGitHubID, source.GitHubID); at >= 0 {
		m.workspaces.sources[at] = source
		return nil
	}
	count := 0
	for _, other := range m.workspaces.sources {
		if other.WorkspaceID == source.WorkspaceID && other.RepositoryGitHubID == source.RepositoryGitHubID {
			count++
		}
	}
	if count >= most {
		return tooManySources(most)
	}
	m.workspaces.sources = append(m.workspaces.sources, source)
	return nil
}

func (m *Memory) sourceLocked(workspaceID, repositoryGitHubID, githubID int64) int {
	return slices.IndexFunc(m.workspaces.sources, func(s SourceRepository) bool {
		return s.WorkspaceID == workspaceID && s.RepositoryGitHubID == repositoryGitHubID && s.GitHubID == githubID
	})
}

func (m *Memory) SourceRepositories(_ context.Context, workspaceID int64) ([]SourceRepository, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []SourceRepository{}
	for _, source := range m.workspaces.sources {
		if user, ok := m.users[source.UserID]; ok && source.WorkspaceID == workspaceID {
			source.Login = user.Login
			out = append(out, source)
		}
	}
	slices.SortFunc(out, func(a, b SourceRepository) int {
		return cmp.Or(cmp.Compare(a.RepositoryGitHubID, b.RepositoryGitHubID), strings.Compare(strings.ToLower(a.FullName), strings.ToLower(b.FullName)))
	})
	return out, nil
}

func (m *Memory) DeleteSourceRepository(_ context.Context, workspaceID, repositoryGitHubID, githubID int64) (SourceRepository, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	at := m.sourceLocked(workspaceID, repositoryGitHubID, githubID)
	if at < 0 {
		return SourceRepository{}, ErrNotFound
	}
	source := m.workspaces.sources[at]
	if user, ok := m.users[source.UserID]; ok {
		source.Login = user.Login
	}
	m.workspaces.sources = slices.Delete(m.workspaces.sources, at, at+1)
	return source, nil
}

func (p *Postgres) AllowSourceRepository(ctx context.Context, s SourceRepository, most int) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	// The row lock makes two changes of one repository take turns, so that both together keep the limit.
	tag, err := tx.Exec(ctx, `
		select 1 from workspace_repositories where workspace_id = $1 and repository_github_id = $2 for update`, s.WorkspaceID, s.RepositoryGitHubID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	var others int
	if err := tx.QueryRow(ctx, `
		select count(*) from source_repositories where workspace_id = $1 and repository_github_id = $2 and source_github_id <> $3`,
		s.WorkspaceID, s.RepositoryGitHubID, s.GitHubID).Scan(&others); err != nil {
		return err
	}
	if others >= most {
		return tooManySources(most)
	}
	tag, err = tx.Exec(ctx, `
		insert into source_repositories (workspace_id, repository_github_id, source_github_id, full_name, user_id, created_at)
		select $1, $2, $3, $4, id, $6 from users where id = $5 and deleted_at is null for share
		on conflict (workspace_id, repository_github_id, source_github_id) do update
		set full_name = excluded.full_name, user_id = excluded.user_id, created_at = excluded.created_at`,
		s.WorkspaceID, s.RepositoryGitHubID, s.GitHubID, s.FullName, s.UserID, s.CreatedAt)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return tx.Commit(ctx)
}

func (p *Postgres) SourceRepositories(ctx context.Context, workspaceID int64) ([]SourceRepository, error) {
	rows, err := p.pool.Query(ctx, `
		select s.workspace_id, s.repository_github_id, s.source_github_id, s.full_name, s.user_id, u.login, s.created_at
		from source_repositories s join users u on u.id = s.user_id
		where s.workspace_id = $1 order by s.repository_github_id, lower(s.full_name)`, workspaceID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[SourceRepository])
}

func (p *Postgres) DeleteSourceRepository(ctx context.Context, workspaceID, repositoryGitHubID, githubID int64) (SourceRepository, error) {
	rows, err := p.pool.Query(ctx, `
		delete from source_repositories s using users u
		where u.id = s.user_id and s.workspace_id = $1 and s.repository_github_id = $2 and s.source_github_id = $3
		returning s.workspace_id, s.repository_github_id, s.source_github_id, s.full_name, s.user_id, u.login, s.created_at`, workspaceID, repositoryGitHubID, githubID)
	if err != nil {
		return SourceRepository{}, err
	}
	source, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[SourceRepository])
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrNotFound
	}
	return source, err
}
