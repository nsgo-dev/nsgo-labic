package store

import (
	"context"
	"errors"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"
)

var candidateNumber = regexp.MustCompile(`^[1-9][0-9]{0,8}$`)

// Candidate identifies an iOS archive without turning a prerelease tag into a submission trigger.
func (t BuildTrigger) Candidate(ref string) (string, string) {
	i := strings.LastIndex(ref, "-build.")
	if i < 0 {
		return "", ""
	}
	// A retry tag pins a different commit for the same unuploaded archive number. Never include the attempt in the store upload reservation or the IPA version check.
	tag := ref[:i]
	n, attempt, retry := strings.Cut(ref[i+len("-build."):], ".")
	if retry && !candidateNumber.MatchString(attempt) {
		return "", ""
	}
	if t.Target != "ios" || !candidateNumber.MatchString(n) {
		return "", ""
	}
	v := t.ReleaseVersion(tag)
	if v == "" {
		return "", ""
	}
	return v, n
}

// QueueUpload reserves the binary before returning. An ambiguous receipt must never cause another transfer.
func (p *Postgres) QueueUpload(ctx context.Context, b Build, t BuildTrigger) (string, error) {
	v, n := t.Candidate(b.Ref)
	if v == "" || t.ID <= 0 || t.UserID <= 0 || t.StoreApp == "" || b.CommitSHA == "" {
		return "", ErrConflict
	}
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	var state string
	err = tx.QueryRow(ctx, `select b.publication from builds b join build_triggers t on t.workspace_id=b.workspace_id and t.user_id=b.user_id and t.repository_github_id=b.repository_github_id and t.app_dir=b.app_dir and t.target=b.target and t.pool=b.pool
 join workspace_members m on m.user_id=b.user_id and m.workspace_id=b.workspace_id join workspaces w on w.id=b.workspace_id
 where b.id=$1 and t.id=$2 and b.workspace_id=$3 and b.user_id=$4 and b.repository_github_id=$5 and b.app_dir=$6 and b.git_ref=$7 and b.commit_sha=$8
 and t.store_app=$9 and t.pattern=$10 and t.publish_key<>'' and t.ref_kind='tag' and t.signing_policy='required' and t.channel='store'
 and b.ref_kind='tag' and not b.on_push and b.channel='store' and b.target='ios' and b.status='succeeded' and b.signing='signed' and b.signing_policy='required'
 and m.role='owner' and not w.signing_paused and w.suspended='' and w.deleted_at is null for update of b for share of t`, b.ID, t.ID, t.WorkspaceID, t.UserID, t.RepositoryGitHubID, t.AppDir, b.Ref, b.CommitSHA, t.StoreApp, t.Pattern).Scan(&state)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrConflict
	}
	if err != nil {
		return "", err
	}
	fence := "upload:v" + v + "-build." + n
	if state != "" {
		var found bool
		err = tx.QueryRow(ctx, `select exists(select 1 from store_submissions where build_id=$1 and upload_trigger_id=$2 and version_tag=$3)`, b.ID, t.ID, fence).Scan(&found)
		if err != nil {
			return "", err
		}
		if !found {
			return "", ErrConflict
		}
		return state, tx.Commit(ctx)
	}
	result, err := tx.Exec(ctx, `insert into store_submissions(workspace_id,target,store_app,version_tag,build_id,upload_trigger_id) values($1,'ios',$2,$3,$4,$5) on conflict do nothing`, t.WorkspaceID, t.StoreApp, fence, b.ID, t.ID)
	if err != nil {
		return "", err
	}
	if result.RowsAffected() != 1 {
		return "", ErrConflict
	}
	if _, err = tx.Exec(ctx, `update builds set publication='upload_pending' where id=$1`, b.ID); err != nil {
		return "", err
	}
	return "upload_pending", tx.Commit(ctx)
}

func (p *Postgres) ClaimUpload(ctx context.Context, scope BuildTrigger) (Build, BuildTrigger, error) {
	if scope.WorkspaceID <= 0 || scope.RepositoryGitHubID <= 0 || scope.Target != "ios" || scope.StoreApp == "" || scope.AppDir == "" {
		return Build{}, BuildTrigger{}, ErrConflict
	}
	return p.claimPublication(ctx, scope, true)
}
