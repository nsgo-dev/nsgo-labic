package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// ReviewTask is pinned to the authorization used for this transfer, including after a reconnect.
type ReviewTask struct {
	BuildID                     int64
	Trigger                     BuildTrigger
	Version, Identity, Previous string
	lease                       time.Time
}

const reviewFrom = ` from store_submissions s
 join builds b on b.id=s.build_id and b.workspace_id=s.workspace_id and b.target=s.target
 left join trigger_runs r on b.on_push and r.build_id=b.id and r.workspace_id=b.workspace_id
 join build_triggers t on t.id=case when b.on_push then r.trigger_id else s.upload_trigger_id end
 and t.workspace_id=b.workspace_id and t.user_id=b.user_id and t.repository_github_id=b.repository_github_id
 and t.app_dir=b.app_dir and t.target=b.target and t.store_app=s.store_app and t.pool=b.pool
 join workspaces w on w.id=b.workspace_id
 join workspace_members m on m.workspace_id=w.id and m.user_id=t.user_id
 join users u on u.id=t.user_id
 where t.channel='store' and t.signing_policy='required' and t.ref_kind='tag' and t.publish_key<>''
 and b.channel='store' and b.signing='signed' and b.signing_policy='required' and b.ref_kind='tag'
 and b.status='succeeded' and b.publication in ('uploaded','submitted','unknown')
 and w.deleted_at is null and not w.signing_paused and w.suspended='' and m.role='owner' and u.deleted_at is null`

func (p *Postgres) ClaimReview(ctx context.Context) (ReviewTask, error) {
	return p.claimReview(ctx, 0, 0)
}

// ReserveCorrection excludes concurrent requests and stale background reads.
func (p *Postgres) ReserveCorrection(ctx context.Context, id, user int64) (ReviewTask, error) {
	if id <= 0 || user <= 0 {
		return ReviewTask{}, ErrConflict
	}
	return p.claimReview(ctx, id, user)
}

func (p *Postgres) claimReview(ctx context.Context, id, user int64) (ReviewTask, error) {
	var a ReviewTask
	var ref, tag string
	var onPush bool
	t := &a.Trigger
	err := p.pool.QueryRow(ctx, `with due as (select s.build_id,b.git_ref,b.on_push,b.review_state,t.id,t.workspace_id,t.repository_github_id,t.user_id,t.pattern,t.app_dir,t.target,t.store_app,t.publish_key`+reviewFrom+`
 and (($1::bigint=0 and s.check_after<=now()) or (s.build_id=$1 and t.user_id=$2 and b.target='ios' and b.review_state='rejected' and s.correction_until<=now() and s.store_identity<>''))
 and b.review_state not in ('released','superseded')
 and (b.on_push or s.started_at>now()-interval '30 days' or b.review_state<>'')
 order by s.check_after,s.build_id limit 1 for update of s skip locked)
 update store_submissions s set check_after=now()+interval '5 minutes', correction_until=case when $1::bigint=0 then s.correction_until else now()+interval '5 minutes' end from due d where s.build_id=d.build_id
 returning s.build_id,s.store_identity,s.check_after,s.version_tag,d.git_ref,d.on_push,d.review_state,d.id,d.workspace_id,d.repository_github_id,d.user_id,d.pattern,d.app_dir,d.target,d.store_app,d.publish_key`, id, user).Scan(&a.BuildID, &a.Identity, &a.lease, &tag, &ref, &onPush, &a.Previous, &t.ID, &t.WorkspaceID, &t.RepositoryGitHubID, &t.UserID, &t.Pattern, &t.AppDir, &t.Target, &t.StoreApp, &t.PublishKey)
	if errors.Is(err, pgx.ErrNoRows) && id != 0 {
		return ReviewTask{}, ErrConflict
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return ReviewTask{}, nil
	}
	if err != nil {
		return ReviewTask{}, err
	}
	if onPush {
		a.Version = t.ReleaseVersion(ref)
		if a.Version == "" || tag != "v"+a.Version {
			return ReviewTask{}, ErrConflict
		}
	} else {
		var number string
		a.Version, number = t.Candidate(ref)
		if number == "" || tag != "upload:v"+a.Version+"-build."+number || a.Identity != "" && a.Identity != number {
			return ReviewTask{}, ErrConflict
		}
		a.Identity = number
	}
	return a, nil
}

// SaveReview consumes the lease. Never replace the transfer receipt or accept a stale or revoked result.
func (p *Postgres) SaveReview(ctx context.Context, a ReviewTask, state string) error {
	switch state {
	case "", "waiting_for_review", "in_review", "rejected", "action_required", "awaiting_release", "releasing", "released", "superseded":
	default:
		return ErrConflict
	}
	if a.Identity == "" {
		return ErrConflict
	}
	res, err := p.pool.Exec(ctx, `with eligible as (select b.id`+reviewFrom+` and b.id=$1 and t.id=$2 and s.check_after=$3 and s.check_after>now() and (s.store_identity='' or s.store_identity=$4) and t.publish_key=$6 for share of t),
 saved as (update store_submissions s set store_identity=$4,
 reviewed_tag=case when $5 in ('waiting_for_review','in_review','releasing','awaiting_release','released','superseded') then $7 else s.reviewed_tag end,
 check_after=now()+case when $5='' then interval '15 minutes' else interval '4 minutes' end
 from eligible e where s.build_id=e.id and s.check_after=$3 returning s.build_id)
 update builds b set review_state=coalesce(nullif($5,''),b.review_state),review_checked_at=case when $5='' then b.review_checked_at else now() end
 from saved s where b.id=s.build_id`, a.BuildID, a.Trigger.ID, a.lease, a.Identity, state, a.Trigger.PublishKey, "v"+a.Version)
	if err == nil && res.RowsAffected() != 1 {
		return ErrConflict
	}
	return err
}

// EndVideoStep releases this request's lock. The next step checks ownership and the current store version again.
func (p *Postgres) EndVideoStep(ctx context.Context, a ReviewTask) error {
	_, err := p.pool.Exec(ctx, `update store_submissions set correction_until=now() where build_id=$1 and check_after=$2`, a.BuildID, a.lease)
	return err
}
