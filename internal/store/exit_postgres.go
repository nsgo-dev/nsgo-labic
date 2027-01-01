package store

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
)

// Every table with a workspace_id is in one of these lists, and every table with a user_id in one of those below. TestPostgresDeletionKnowsEveryTable fails for a table that is in none.
var (
	// workspaceAccess is deleted at once. The order is the one in which other statements lock the rows.
	workspaceAccess = []string{"workspace_members", "workspace_invitations", "workspace_repositories", "source_repositories", "build_signing_rules", "build_secrets", "build_triggers", "store_submissions", "trigger_runs", "notifications"}
	// workspaceRest is deleted after the builds. GitHub still hears that they were cancelled.
	workspaceRest = []string{"commit_statuses", "build_hosts", "workspace_audit", "package_downloads"}
	// workspaceKept refers to payments, or is handled on its own.
	workspaceKept = []string{"builds", "build_credits", "terms_acceptances"}
)

var (
	// userRows is deleted with the account. Rows of self-hosted jobs come in the order of their references.
	userRows = []string{
		"sessions", "api_codes", "device_messages", "api_devices", "api_tokens", "api_requests", "workspace_members", "build_triggers", "source_repositories", "user_repositories", "user_emails", "notifications", "audit_events",
		"runner_events", "agent_enroll_tokens", "ignored_jobs", "jobs", "runner_machines", "agents", "pool_groups", "agent_groups", "cloud_accounts",
	}
	// userKept says nothing about the person once the account has no name, or is handled on its own.
	userKept = []string{"builds", "balances", "balance_ledger", "terms_acceptances", "installations"}
)

// checkFreeAllowance refuses a free build of a person whose allowance is held, and one of a workspace that stopped being personal after the caller read it. The caller holds the lock on the workspace.
func checkFreeAllowance(ctx context.Context, tx pgx.Tx, workspaceID int64, free FreeAllowance, now time.Time) error {
	var personal, held bool
	if err := tx.QueryRow(ctx, `
		select coalesce(personal_user_id = $2, false), exists (select 1 from free_build_holds where account_key = $3 and ends_at > $4)
		from workspaces where id = $1`, workspaceID, free.UserID, free.Key, now).Scan(&personal, &held); err != nil {
		return err
	}
	return freeAllowanceError(personal, held)
}

func freeAllowanceError(personal, held bool) error {
	switch {
	case !personal:
		return &QuotaError{Code: cloudapi.CodePlanRequired, Reason: "Team workspaces need a paid plan to build."}
	case held:
		return &QuotaError{Code: cloudapi.CodeBuildsExhausted, Reason: "Your free builds of this month are used."}
	}
	return nil
}

// Everything that adds a row to a table of builds or accounts, for a workspace or a person, locks theirs with "for share" and reads deleted_at with it. Audit logs, idempotency keys, counted downloads and the tables of GitHub Actions jobs do without: the last step of a deletion empties them again. The lock that a foreign key takes, "for key share", is not enough: with PostgreSQL 17, it got past the lock of a deletion while an update moved the row to another page, and the new row stayed. TestPostgresDeletionRaces shows it.

// inTx runs work in a transaction, and again when another transaction that locked the same rows in another order won.
func (p *Postgres) inTx(ctx context.Context, work func(pgx.Tx) error) error {
	for try := 1; ; try++ {
		err := pgx.BeginFunc(ctx, p.pool, work)
		var pgErr *pgconn.PgError
		if try == 3 || !errors.As(err, &pgErr) || pgErr.Code != "40P01" {
			return err
		}
	}
}

func deleteRows(ctx context.Context, tx pgx.Tx, tables []string, column string, id int64) error {
	for _, table := range tables {
		if _, err := tx.Exec(ctx, `delete from `+table+` where `+column+` = $1`, id); err != nil {
			return err
		}
	}
	return nil
}

func holdFreeBuilds(ctx context.Context, tx pgx.Tx, workspaceID int64, periodStart time.Time, hold FreeBuildHold) error {
	usage, err := buildUsage(ctx, tx, workspaceID, periodStart)
	if err != nil || usage.Builds == 0 {
		return err
	}
	_, err = tx.Exec(ctx, `
		insert into free_build_holds (account_key, ends_at) values ($1, $2)
		on conflict (account_key) do update set ends_at = greatest(free_build_holds.ends_at, excluded.ends_at)`, hold.Key, hold.EndsAt)
	return err
}

// closeWorkspace ends the access to a workspace. The caller holds the lock on it.
func closeWorkspace(ctx context.Context, tx pgx.Tx, id int64, now time.Time) error {
	if _, err := tx.Exec(ctx, `
		update workspaces set deleted_at = $2, name = '', personal_user_id = null, plan = '', plan_past_due = false, plan_ends_at = null,
			plan_from_stripe = false, suspended = ''
		where id = $1`, id, now); err != nil {
		return err
	}
	if err := deleteRows(ctx, tx, workspaceAccess, "workspace_id", id); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `update build_hosts set revoked_at = $2 where workspace_id = $1 and revoked_at is null`, id, now)
	return err
}

func (p *Postgres) DeleteWorkspace(ctx context.Context, id, ownerID int64, now time.Time) error {
	return p.inTx(ctx, func(tx pgx.Tx) error {
		var locked int64
		if err := tx.QueryRow(ctx, `select id from workspaces where id = $1 and deleted_at is null for update`, id).Scan(&locked); err != nil {
			return notFound(err)
		}
		if ownerID != 0 {
			if err := tx.QueryRow(ctx, `
				select user_id from workspace_members where workspace_id = $1 and user_id = $2 and role = 'owner'`, id, ownerID).Scan(&locked); err != nil {
				return notFound(err)
			}
		}
		return closeWorkspace(ctx, tx, id, now)
	})
}

func (p *Postgres) DeletedWorkspaces(ctx context.Context) ([]Workspace, error) {
	rows, err := p.pool.Query(ctx, `
		select `+workspaceColumns+` from workspaces w where w.deleted_at is not null and w.purged_at is null order by w.deleted_at, w.id`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Workspace, error) {
		var w Workspace
		return w, row.Scan(workspaceFields(&w)...)
	})
}

// ofDeletedWorkspace keeps the statements of a deletion away from every other workspace.
const ofDeletedWorkspace = `b.workspace_id = $1 and exists (select 1 from workspaces w where w.id = $1 and w.deleted_at is not null)`

func (p *Postgres) DeletableBuilds(ctx context.Context, workspaceID int64, endedBefore time.Time, limit int) ([]int64, error) {
	rows, err := p.pool.Query(ctx, `
		select b.id from builds b
		where `+ofDeletedWorkspace+` and b.finished_at < $2 and (b.runner_id = '' or b.runner_released)
		  and not exists (select 1 from build_machines m where m.build_id = b.id and m.deleted_at is null)
		order by b.id limit $3`, workspaceID, endedBefore, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int64])
}

func (p *Postgres) StoredArtifacts(ctx context.Context, buildID int64) ([]BuildArtifact, error) {
	return queryArtifacts(ctx, p.pool, `select `+artifactColumns+` from build_artifacts where build_id = $1 order by id`, buildID)
}

func (p *Postgres) DeleteBuild(ctx context.Context, workspaceID, id int64) error {
	return p.inTx(ctx, func(tx pgx.Tx) error {
		// The lock keeps a new package out until the build is gone.
		var locked int64
		if err := tx.QueryRow(ctx, `select b.id from builds b where `+ofDeletedWorkspace+` and b.id = $2 for update`, workspaceID, id).Scan(&locked); err != nil {
			return notFound(err)
		}
		if _, err := tx.Exec(ctx, `
			insert into past_machine_use (day, seconds)
			select day::date, sum(extract(epoch from least(m.deleted_at at time zone 'UTC', day + interval '1 day') - greatest(m.created_at at time zone 'UTC', day)))
			from build_machines m, generate_series(date_trunc('day', m.created_at at time zone 'UTC'), m.deleted_at at time zone 'UTC', interval '1 day') day
			where m.build_id = $1 and m.launched_at is not null group by day
			on conflict (day) do update set seconds = past_machine_use.seconds + excluded.seconds`, id); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `delete from builds where id = $1 and not exists (select 1 from build_artifacts where build_id = $1)`, id)
		if err == nil && tag.RowsAffected() == 0 {
			err = ErrConflict
		}
		return err
	})
}

func (p *Postgres) FinishWorkspaceDeletion(ctx context.Context, id int64, now time.Time) (bool, error) {
	done := false
	err := p.inTx(ctx, func(tx pgx.Tx) error {
		done = false
		var builds, payments bool
		if err := tx.QueryRow(ctx, `
			select exists (select 1 from builds where workspace_id = w.id),
			       w.stripe_customer_id is not null or exists (select 1 from build_credits where workspace_id = w.id)
			from workspaces w where w.id = $1 and w.deleted_at is not null for update`, id).Scan(&builds, &payments); err != nil {
			return notFound(err)
		}
		if builds {
			return nil
		}
		done = true
		if !payments {
			_, err := tx.Exec(ctx, `delete from workspaces where id = $1`, id)
			return err
		}
		if err := deleteRows(ctx, tx, slices.Concat(workspaceAccess, workspaceRest), "workspace_id", id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update build_credits set description = '' where workspace_id = $1`, id); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update workspaces set purged_at = $2 where id = $1`, id, now)
		return err
	})
	return done && err == nil, err
}

func (p *Postgres) ConvertWorkspace(ctx context.Context, c Conversion) (Workspace, error) {
	err := p.inTx(ctx, func(tx pgx.Tx) error {
		var locked int64
		if err := tx.QueryRow(ctx, `
			select id from workspaces where id = $1 and personal_user_id = $2 and deleted_at is null for update`, c.WorkspaceID, c.UserID).Scan(&locked); err != nil {
			return notFound(err)
		}
		if !c.Paid {
			usage, err := buildUsage(ctx, tx, c.WorkspaceID, c.PeriodStart)
			if err != nil {
				return err
			}
			if usage.Builds > 0 {
				return ErrFreeBuildsUsed
			}
		}
		if err := holdFreeBuilds(ctx, tx, c.WorkspaceID, c.PeriodStart, c.Hold); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update workspaces set name = $2, personal_user_id = null where id = $1`, c.WorkspaceID, c.Name)
		return err
	})
	if err != nil {
		return Workspace{}, err
	}
	return p.WorkspaceByID(ctx, c.WorkspaceID)
}

// errMembershipsChanged reports that a person joined or created a workspace while the deletion of the account locked the others.
var errMembershipsChanged = errors.New("store: memberships changed")

func (p *Postgres) DeleteAccount(ctx context.Context, d AccountDeletion, now time.Time) (AccountExit, error) {
	for try := 1; ; try++ {
		var exit AccountExit
		err := p.inTx(ctx, func(tx pgx.Tx) (err error) {
			exit, err = deleteAccount(ctx, tx, d, now)
			return err
		})
		if try == 5 || !errors.Is(err, errMembershipsChanged) {
			return exit, err
		}
	}
}

// deleteAccount locks the workspaces, then the invitations and then the user, as everything does that adds a member.
func deleteAccount(ctx context.Context, tx pgx.Tx, d AccountDeletion, now time.Time) (AccountExit, error) {
	exit := AccountExit{}
	memberships := func() ([]int64, error) {
		rows, err := tx.Query(ctx, `select workspace_id from workspace_members where user_id = $1 order by workspace_id`, d.UserID)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowTo[int64])
	}
	before, err := memberships()
	if err != nil {
		return exit, err
	}
	rows, err := tx.Query(ctx, `select `+workspaceColumns+` from workspaces w where w.id = any($1::bigint[]) order by w.id for update`, before)
	if err != nil {
		return exit, err
	}
	workspaces, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Workspace, error) {
		var w Workspace
		return w, row.Scan(workspaceFields(&w)...)
	})
	if err != nil {
		return exit, err
	}
	if _, err := tx.Exec(ctx, `delete from workspace_invitations where github_id = (select github_id from users where id = $1)`, d.UserID); err != nil {
		return exit, err
	}
	// From here on, nothing can make the person a member.
	var githubID int64
	if err := tx.QueryRow(ctx, `select github_id from users where id = $1 and deleted_at is null for update`, d.UserID).Scan(&githubID); err != nil {
		return exit, notFound(err)
	}
	after, err := memberships()
	if err != nil {
		return exit, err
	}
	if !slices.Equal(before, after) {
		return exit, errMembershipsChanged
	}
	needed := &SoleOwnerError{}
	for _, w := range workspaces {
		if w.PersonalUserID == d.UserID {
			exit.PersonalID = w.ID
			continue
		}
		var sole bool
		if err := tx.QueryRow(ctx, `
			select exists (select 1 from workspace_members where workspace_id = $1 and user_id = $2 and role = 'owner')
			  and not exists (select 1 from workspace_members where workspace_id = $1 and user_id <> $2 and role = 'owner')`, w.ID, d.UserID).Scan(&sole); err != nil {
			return exit, err
		}
		if sole {
			needed.Workspaces = append(needed.Workspaces, w)
		}
		exit.Teams = append(exit.Teams, w.ID)
	}
	if len(needed.Workspaces) > 0 {
		return AccountExit{}, needed
	}
	if exit.PersonalID != 0 {
		if err := holdFreeBuilds(ctx, tx, exit.PersonalID, d.PeriodStart, d.Hold); err != nil {
			return exit, err
		}
		if err := closeWorkspace(ctx, tx, exit.PersonalID, now); err != nil {
			return exit, err
		}
	}
	if err := deleteUserRows(ctx, tx, d.UserID); err != nil {
		return exit, err
	}
	// A revocation stays, or a person who may not sign in could come back by deleting the account.
	if _, err := tx.Exec(ctx, `delete from access_grants where github_id = $1 and revoked_at is null`, githubID); err != nil {
		return exit, err
	}
	_, err = tx.Exec(ctx, `
		update users set deleted_at = $2, github_id = -id, login = $3, name = '', avatar_url = '', github_created_at = null where id = $1`, d.UserID, now, deletedLogin)
	return exit, err
}

func deleteUserRows(ctx context.Context, tx pgx.Tx, userID int64) error {
	if err := deleteRows(ctx, tx, userRows, "user_id", userID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `delete from terms_acceptances where user_id = $1 and place = $2`, userID, TermsAtSignIn); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `update installations set user_id = null where user_id = $1`, userID)
	return err
}

func (p *Postgres) DeletedAccounts(ctx context.Context) ([]DeletedAccount, error) {
	rows, err := p.pool.Query(ctx, `select id, deleted_at from users where deleted_at is not null and purged_at is null order by deleted_at, id`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[DeletedAccount])
}

func (p *Postgres) FinishAccountDeletion(ctx context.Context, userID int64, settled bool, now time.Time) error {
	return p.inTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			update users set github_token_ciphertext = null, purged_at = case when $2 then $3::timestamptz end
			where id = $1 and deleted_at is not null`, userID, settled, now)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return deleteUserRows(ctx, tx, userID)
	})
}

func (p *Postgres) PruneFreeBuildHolds(ctx context.Context, now time.Time) error {
	_, err := p.pool.Exec(ctx, `delete from free_build_holds where ends_at <= $1`, now)
	return err
}

func (p *Postgres) AcceptTerms(ctx context.Context, a TermsAcceptance) error {
	_, err := p.pool.Exec(ctx, `
		insert into terms_acceptances (user_id, version, place, workspace_id, accepted_at)
		select id, $2, $3, nullif($4::bigint, 0), $5 from users where id = $1 and deleted_at is null for share
		on conflict do nothing`, a.UserID, a.Version, a.Place, a.WorkspaceID, a.AcceptedAt)
	return err
}

func (p *Postgres) TermsAcceptances(ctx context.Context, userID int64) ([]TermsAcceptance, error) {
	rows, err := p.pool.Query(ctx, `
		select user_id, version, place, coalesce(workspace_id, 0), accepted_at from terms_acceptances where user_id = $1 order by id desc`, userID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[TermsAcceptance])
}
