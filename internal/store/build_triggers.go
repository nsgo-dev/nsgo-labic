package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
)

const (
	RefBranch = "branch"
	RefTag    = "tag"
)

// BuildTrigger starts a build when a matching branch or tag is pushed.
type BuildTrigger struct {
	ID                 int64
	WorkspaceID        int64
	RepositoryGitHubID int64
	// UserID is the member who made the trigger. Their access is checked for
	// every build.
	UserID    int64
	CreatedBy string
	RefKind   string
	Pattern   string
	AppDir    string
	Target    string
	Channel   string
	Pool      BuildPool
	CreatedAt time.Time
	// SigningPolicy is that of the builds.
	SigningPolicy cloudapi.SigningPolicy
	StoreApp      string
	PublishKey    string `json:"-"`
}

type BuildTriggerStore interface {
	ConnectProject(ctx context.Context, project ProjectConnection) error
	StoreAuthorizations(ctx context.Context) ([]BuildTrigger, error)
	ReplaceStoreAuthorization(ctx context.Context, t BuildTrigger, replacement string) error
	// CreateBuildTrigger returns ErrConflict for a trigger that exists.
	CreateBuildTrigger(ctx context.Context, trigger BuildTrigger) (BuildTrigger, error)
	// CreateBuildTriggers adds all of them or, when one exists, none.
	CreateBuildTriggers(ctx context.Context, triggers []BuildTrigger) error
	BuildTriggers(ctx context.Context, workspaceID int64) ([]BuildTrigger, error)
	// RepositoryTriggers returns the triggers of a repository in all workspaces.
	RepositoryTriggers(ctx context.Context, repositoryGitHubID int64) ([]BuildTrigger, error)
	DeleteBuildTrigger(ctx context.Context, workspaceID, id int64) (BuildTrigger, error)
}

const triggerColumns = `id, workspace_id, repository_github_id, user_id, created_by, ref_kind, pattern, app_dir, target, channel, pool, created_at, signing_policy, store_app, publish_key`

func scanTrigger(row pgx.Row) (BuildTrigger, error) {
	var t BuildTrigger
	err := row.Scan(&t.ID, &t.WorkspaceID, &t.RepositoryGitHubID, &t.UserID, &t.CreatedBy, &t.RefKind, &t.Pattern, &t.AppDir,
		&t.Target, &t.Channel, &t.Pool, &t.CreatedAt, &t.SigningPolicy, &t.StoreApp, &t.PublishKey)
	return t, notFound(err)
}

func (p *Postgres) CreateBuildTrigger(ctx context.Context, t BuildTrigger) (BuildTrigger, error) {
	return addTrigger(ctx, p.pool, t)
}

func (p *Postgres) CreateBuildTriggers(ctx context.Context, triggers []BuildTrigger) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	for _, t := range triggers {
		if _, err := addTrigger(ctx, tx, t); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func addTrigger(ctx context.Context, q rowQuerier, t BuildTrigger) (BuildTrigger, error) {
	created, err := scanTrigger(q.QueryRow(ctx, `
		insert into build_triggers (workspace_id, repository_github_id, user_id, created_by, ref_kind, pattern, app_dir, target, channel, pool, created_at, signing_policy, store_app, publish_key)
		select w.id, $2, u.id, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14 from workspaces w, users u
		where w.id = $1 and w.deleted_at is null and u.id = $3 and u.deleted_at is null for share returning `+triggerColumns,
		t.WorkspaceID, t.RepositoryGitHubID, t.UserID, t.CreatedBy, t.RefKind, t.Pattern, t.AppDir, t.Target, t.Channel, string(t.Pool), t.CreatedAt, string(t.SigningPolicy), t.StoreApp, t.PublishKey))
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return BuildTrigger{}, ErrConflict
	}
	return created, err
}

func (p *Postgres) queryTriggers(ctx context.Context, column string, id int64) ([]BuildTrigger, error) {
	rows, err := p.pool.Query(ctx, `select `+triggerColumns+` from build_triggers where `+column+` = $1 order by id`, id)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (BuildTrigger, error) { return scanTrigger(row) })
}

func (p *Postgres) BuildTriggers(ctx context.Context, workspaceID int64) ([]BuildTrigger, error) {
	return p.queryTriggers(ctx, "workspace_id", workspaceID)
}

func (p *Postgres) RepositoryTriggers(ctx context.Context, repositoryGitHubID int64) ([]BuildTrigger, error) {
	return p.queryTriggers(ctx, "repository_github_id", repositoryGitHubID)
}

func (p *Postgres) DeleteBuildTrigger(ctx context.Context, workspaceID, id int64) (BuildTrigger, error) {
	return scanTrigger(p.pool.QueryRow(ctx, `delete from build_triggers where id = $1 and workspace_id = $2 returning `+triggerColumns, id, workspaceID))
}

func (m *Memory) CreateBuildTrigger(_ context.Context, t BuildTrigger) (BuildTrigger, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.addTriggerLocked(t)
}

func (m *Memory) CreateBuildTriggers(_ context.Context, triggers []BuildTrigger) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	before := len(m.builds.triggers)
	for _, t := range triggers {
		if _, err := m.addTriggerLocked(t); err != nil {
			m.builds.triggers = m.builds.triggers[:before]
			return err
		}
	}
	return nil
}

func (m *Memory) addTriggerLocked(t BuildTrigger) (BuildTrigger, error) {
	if m.liveWorkspaceLocked(t.WorkspaceID) == nil || !m.userLivesLocked(t.UserID) {
		return BuildTrigger{}, ErrNotFound
	}
	for _, other := range m.builds.triggers {
		same := t
		same.StoreApp, same.PublishKey = other.StoreApp, other.PublishKey
		same.ID, same.UserID, same.CreatedBy, same.CreatedAt, same.SigningPolicy = other.ID, other.UserID, other.CreatedBy, other.CreatedAt, other.SigningPolicy
		if same == other {
			return BuildTrigger{}, ErrConflict
		}
	}
	t.ID = m.id()
	m.builds.triggers = append(m.builds.triggers, t)
	return t, nil
}

func (m *Memory) selectTriggers(match func(BuildTrigger) bool) []BuildTrigger {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []BuildTrigger{}
	for _, t := range m.builds.triggers {
		if match(t) {
			out = append(out, t)
		}
	}
	return out
}

func (m *Memory) BuildTriggers(_ context.Context, workspaceID int64) ([]BuildTrigger, error) {
	return m.selectTriggers(func(t BuildTrigger) bool { return t.WorkspaceID == workspaceID }), nil
}

func (m *Memory) RepositoryTriggers(_ context.Context, repositoryGitHubID int64) ([]BuildTrigger, error) {
	return m.selectTriggers(func(t BuildTrigger) bool { return t.RepositoryGitHubID == repositoryGitHubID }), nil
}

func (m *Memory) DeleteBuildTrigger(_ context.Context, workspaceID, id int64) (BuildTrigger, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, t := range m.builds.triggers {
		if t.ID == id && t.WorkspaceID == workspaceID {
			m.builds.triggers = append(m.builds.triggers[:i], m.builds.triggers[i+1:]...)
			return t, nil
		}
	}
	return BuildTrigger{}, ErrNotFound
}

func (p *Postgres) StoreAuthorizations(ctx context.Context) ([]BuildTrigger, error) {
	rows, err := p.pool.Query(ctx, `select `+triggerColumns+` from build_triggers where publish_key<>'' order by id`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (BuildTrigger, error) { return scanTrigger(row) })
}

func (m *Memory) StoreAuthorizations(context.Context) ([]BuildTrigger, error) {
	return m.selectTriggers(func(t BuildTrigger) bool { return t.PublishKey != "" }), nil
}

func (p *Postgres) ReplaceStoreAuthorization(ctx context.Context, t BuildTrigger, replacement string) error {
	result, err := p.pool.Exec(ctx, `update build_triggers set publish_key=$1 where id=$2 and publish_key=$3`, replacement, t.ID, t.PublishKey)
	if err == nil && result.RowsAffected() == 0 {
		return ErrConflict
	}
	return err
}

func (m *Memory) ReplaceStoreAuthorization(_ context.Context, t BuildTrigger, replacement string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, current := range m.builds.triggers {
		if current.ID == t.ID && current.PublishKey == t.PublishKey {
			m.builds.triggers[i].PublishKey = replacement
			return nil
		}
	}
	return ErrConflict
}
