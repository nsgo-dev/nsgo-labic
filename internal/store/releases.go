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
	var b Build
	var t BuildTrigger
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return b, t, err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `update builds b set publication='unknown' from store_submissions s where b.id=s.build_id and b.publication='submitting' and s.started_at < now()-interval '2 hours'`); err != nil {
		return b, t, err
	}
	var id, trigger int64
	err = tx.QueryRow(ctx, `select b.id,r.trigger_id from builds b join trigger_runs r on b.id=r.build_id
 where b.target=$1 and b.publication='pending' and b.status='succeeded' order by b.id limit 1 for update of b skip locked`, target).Scan(&id, &trigger)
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
	if version := t.ReleaseVersion(b.Ref); err == nil && version != "" && b.OnPush && b.RefKind == RefTag && b.Channel == "store" && b.Signing == "signed" && b.SigningPolicy == "required" {
		result, err := tx.Exec(ctx, `insert into store_submissions(workspace_id,target,store_app,version_tag,build_id) values ($1,$2,$3,$4,$5) on conflict do nothing`, b.WorkspaceID, b.Target, t.StoreApp, "v"+version, id)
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
	if state != "submitting" {
		return Build{}, BuildTrigger{}, tx.Commit(ctx)
	}
	b.Publication = state
	return b, t, tx.Commit(ctx)
}

func (p *Postgres) FinishPublication(ctx context.Context, id int64, state string) error {
	result, err := p.pool.Exec(ctx, `update builds set publication=$2 where id=$1 and publication='submitting'`, id, state)
	if err == nil && result.RowsAffected() == 0 {
		return ErrConflict
	}
	return err
}
