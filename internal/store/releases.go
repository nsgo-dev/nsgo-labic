package store

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"
)

var versionTag = regexp.MustCompile(`^v(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})$`)

// ReleaseVersion is the store version for an authorized tag, or empty for a tag outside this connection's scope.
func (t BuildTrigger) ReleaseVersion(ref string) string {
	if t.Pattern != "v*" {
		if t.AppDir == "" || t.AppDir == "." || t.Pattern != t.AppDir+"/v*" {
			return ""
		}
		var ok bool
		ref, ok = strings.CutPrefix(ref, t.AppDir+"/")
		if !ok {
			return ""
		}
	}
	if !versionTag.MatchString(ref) {
		return ""
	}
	return ref[1:]
}

// PublicationOwner binds the encrypted store key to one authorized project and store.
func (t BuildTrigger) PublicationOwner() string {
	owner := fmt.Sprintf("publish:%d:%d:%d:%s:%s:%s", t.WorkspaceID, t.UserID, t.RepositoryGitHubID, t.Target, t.StoreApp, t.AppDir)
	// Preserve the binding of existing repository-wide connections.
	if t.Pattern != "v*" {
		owner += ":" + t.Pattern
	}
	return owner
}

// ClaimPublication commits a unique fence before contacting either store. Never replay an ambiguous external write after a crash.
func (p *Postgres) ClaimPublication(ctx context.Context, target string) (Build, BuildTrigger, error) {
	return p.claimPublication(ctx, BuildTrigger{Target: target}, false)
}

func (p *Postgres) ClaimScopedPublication(ctx context.Context, scope BuildTrigger) (Build, BuildTrigger, error) {
	if scope.WorkspaceID <= 0 || scope.RepositoryGitHubID <= 0 || scope.StoreApp == "" || scope.AppDir == "" {
		return Build{}, BuildTrigger{}, ErrConflict
	}
	return p.claimPublication(ctx, scope, false)
}

func (p *Postgres) claimPublication(ctx context.Context, scope BuildTrigger, upload bool) (Build, BuildTrigger, error) {
	var b Build
	var t BuildTrigger
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return b, t, err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `update builds b set publication='unknown' from store_submissions s where b.id=s.build_id and b.publication in ('submitting','uploading') and s.started_at < now()-interval '2 hours'`); err != nil {
		return b, t, err
	}
	var id, trigger int64
	if upload {
		err = tx.QueryRow(ctx, `select b.id,s.upload_trigger_id from builds b join store_submissions s on b.id=s.build_id
 where b.publication='upload_pending' and b.status='succeeded' and b.workspace_id=$1 and b.repository_github_id=$2 and b.app_dir=$3 and b.target='ios' and s.store_app=$4 and s.upload_trigger_id is not null
 order by b.id limit 1 for update of b skip locked`, scope.WorkspaceID, scope.RepositoryGitHubID, scope.AppDir, scope.StoreApp).Scan(&id, &trigger)
	} else {
		err = tx.QueryRow(ctx, `select b.id,r.trigger_id from builds b join trigger_runs r on b.id=r.build_id
 where b.target=$1 and b.publication='pending' and b.status='succeeded'
 and ($2::bigint=0 or (b.workspace_id=$2 and b.repository_github_id=$3 and b.app_dir=$4
 and exists(select 1 from build_triggers t where t.id=r.trigger_id and t.store_app=$5 and t.pattern=$6)))
 order by b.id limit 1 for update of b skip locked`, scope.Target, scope.WorkspaceID, scope.RepositoryGitHubID, scope.AppDir, scope.StoreApp, scope.Pattern).Scan(&id, &trigger)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return b, t, tx.Commit(ctx)
	}
	if err != nil {
		return b, t, err
	}
	b, err = scanBuild(tx.QueryRow(ctx, `select `+buildColumns+` from builds where id=$1`, id))
	if err != nil {
		return Build{}, t, err
	}
	t, err = scanTrigger(tx.QueryRow(ctx, `select `+triggerColumns+` from build_triggers t where id=$1 and workspace_id=$2 and user_id=$3 and repository_github_id=$4 and target=$5 and app_dir=$6 and channel='store' and ref_kind='tag' and signing_policy='required' and store_app<>'' and publish_key<>''
 and exists(select 1 from workspace_members m join workspaces w on w.id=m.workspace_id join users u on u.id=m.user_id where m.workspace_id=t.workspace_id and m.user_id=t.user_id and m.role='owner' and w.deleted_at is null and u.deleted_at is null and not w.signing_paused and w.suspended='') for share`, trigger, b.WorkspaceID, b.UserID, b.RepositoryGitHubID, b.Target, b.AppDir))
	if err != nil && !errors.Is(err, ErrNotFound) {
		return Build{}, t, err
	}
	state := "stopped"
	authorized := err == nil && (scope.WorkspaceID == 0 || t.StoreApp == scope.StoreApp && t.Pattern == scope.Pattern) && b.RefKind == RefTag && b.Channel == "store" && b.Signing == "signed" && b.SigningPolicy == "required"
	if v, _ := t.Candidate(b.Ref); upload && authorized && !b.OnPush && v != "" {
		if _, err = tx.Exec(ctx, `update store_submissions set started_at=now() where build_id=$1`, id); err != nil {
			return Build{}, t, err
		}
		state = "uploading"
	} else if version := t.ReleaseVersion(b.Ref); !upload && authorized && b.OnPush && version != "" {
		result, err := tx.Exec(ctx, `insert into store_submissions(workspace_id,target,store_app,version_tag,build_id) select $1,$2,$3,$4,$5 where not exists (
 select 1 from store_submissions where workspace_id=$1 and target=$2 and store_app=$3 and reviewed_tag=$4 and reviewed_tag<>''
 ) on conflict do nothing`, b.WorkspaceID, b.Target, t.StoreApp, "v"+version, id)
		if err != nil {
			return Build{}, t, err
		}
		if result.RowsAffected() == 1 {
			state = "submitting"
		} else {
			state = "duplicate"
		}
	}
	if _, err = tx.Exec(ctx, `update builds set publication=$2 where id=$1`, id, state); err != nil {
		return Build{}, t, err
	}
	if state != "submitting" && state != "uploading" {
		return Build{}, BuildTrigger{}, tx.Commit(ctx)
	}
	b.Publication = state
	return b, t, tx.Commit(ctx)
}

func (p *Postgres) FinishPublication(ctx context.Context, id int64, state string) error {
	return p.finishPublication(ctx, BuildTrigger{}, id, state)
}

func (p *Postgres) FinishScopedPublication(ctx context.Context, scope BuildTrigger, id int64, state string) error {
	if scope.WorkspaceID <= 0 || scope.RepositoryGitHubID <= 0 || scope.StoreApp == "" || scope.AppDir == "" {
		return ErrConflict
	}
	return p.finishPublication(ctx, scope, id, state)
}

func (p *Postgres) finishPublication(ctx context.Context, scope BuildTrigger, id int64, state string) error {
	if state != "submitted" && state != "uploaded" && state != "failed" && state != "unknown" {
		return ErrConflict
	}
	result, err := p.pool.Exec(ctx, `update builds b set publication=$2 where b.id=$1 and (b.publication=$2 or b.publication='submitting' and $2<>'uploaded' or b.publication='uploading' and $2<>'submitted' and $3::bigint>0)
 and ($3::bigint=0 or (b.workspace_id=$3 and b.repository_github_id=$4 and b.app_dir=$5 and b.target=$6
 and exists(select 1 from store_submissions s where s.build_id=b.id and s.store_app=$7)))`, id, state, scope.WorkspaceID, scope.RepositoryGitHubID, scope.AppDir, scope.Target, scope.StoreApp)
	if err == nil && result.RowsAffected() == 0 {
		return ErrConflict
	}
	return err
}
