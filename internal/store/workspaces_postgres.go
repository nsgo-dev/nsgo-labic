package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
)

const workspaceColumns = `w.id, w.name, coalesce(w.personal_user_id, 0), w.plan, coalesce(w.stripe_customer_id, ''), w.created_at, w.plan_past_due, w.plan_ends_at, w.suspended, w.plan_from_stripe, w.stripe_live, w.signing_paused, w.signing_changed_at, w.deleted_at`

func workspaceFields(w *Workspace) []any {
	return []any{&w.ID, &w.Name, &w.PersonalUserID, &w.Plan, &w.StripeCustomer, &w.CreatedAt, &w.PlanPastDue, &w.PlanEndsAt, &w.Suspended, &w.PlanFromStripe, &w.StripeLive, &w.SigningPaused, &w.SigningChangedAt, &w.DeletedAt}
}

func notFound(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

func (p *Postgres) workspace(ctx context.Context, where string, arg any) (Workspace, error) {
	var w Workspace
	err := p.pool.QueryRow(ctx, `select `+workspaceColumns+` from workspaces w where `+where, arg).Scan(workspaceFields(&w)...)
	return w, notFound(err)
}

func (p *Postgres) PersonalWorkspace(ctx context.Context, userID int64) (Workspace, error) {
	w, err := p.workspace(ctx, `w.personal_user_id = $1`, userID)
	if !errors.Is(err, ErrNotFound) {
		return w, err
	}
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return Workspace{}, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `
		insert into workspaces (name, personal_user_id) select login, id from users where id = $1 and deleted_at is null for share
		on conflict (personal_user_id) do nothing`, userID); err != nil {
		return Workspace{}, err
	}
	if _, err := tx.Exec(ctx, `
		insert into workspace_members (workspace_id, user_id, role)
		select id, personal_user_id, 'owner' from workspaces where personal_user_id = $1
		on conflict do nothing`, userID); err != nil {
		return Workspace{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Workspace{}, err
	}
	return p.workspace(ctx, `w.personal_user_id = $1`, userID)
}

func (p *Postgres) CreateWorkspace(ctx context.Context, userID int64, name string, now time.Time) (Workspace, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return Workspace{}, err
	}
	defer tx.Rollback(ctx)
	var id int64
	if err := tx.QueryRow(ctx, `insert into workspaces (name, created_at) values ($1, $2) returning id`, name, now).Scan(&id); err != nil {
		return Workspace{}, err
	}
	tag, err := tx.Exec(ctx, `
		insert into workspace_members (workspace_id, user_id, role)
		select $1, id, 'owner' from users where id = $2 and deleted_at is null for share`, id, userID)
	if err != nil {
		return Workspace{}, err
	}
	if tag.RowsAffected() == 0 {
		return Workspace{}, ErrNotFound
	}
	if err := tx.Commit(ctx); err != nil {
		return Workspace{}, err
	}
	return p.WorkspaceByID(ctx, id)
}

func (p *Postgres) WorkspaceByID(ctx context.Context, id int64) (Workspace, error) {
	return p.workspace(ctx, `w.id = $1 and w.deleted_at is null`, id)
}

func (p *Postgres) WorkspaceByStripeCustomer(ctx context.Context, customerID string) (Workspace, error) {
	return p.workspace(ctx, `w.stripe_customer_id = $1`, customerID)
}

func (p *Postgres) WorkspaceMember(ctx context.Context, workspaceID, userID int64) (Membership, error) {
	var m Membership
	err := p.pool.QueryRow(ctx, `
		select `+workspaceColumns+`, m.role from workspaces w
		join workspace_members m on m.workspace_id = w.id
		where w.id = $1 and m.user_id = $2`, workspaceID, userID).Scan(append(workspaceFields(&m.Workspace), &m.Role)...)
	return m, notFound(err)
}

func (p *Postgres) WorkspacesByUser(ctx context.Context, userID int64) ([]Membership, error) {
	rows, err := p.pool.Query(ctx, `
		select `+workspaceColumns+`, m.role from workspaces w
		join workspace_members m on m.workspace_id = w.id
		where m.user_id = $1 order by w.personal_user_id is null, w.name, w.id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Membership{}
	for rows.Next() {
		var m Membership
		if err := rows.Scan(append(workspaceFields(&m.Workspace), &m.Role)...); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// execOne runs a statement that must change one row.
func (p *Postgres) execOne(ctx context.Context, query string, args ...any) error {
	tag, err := p.pool.Exec(ctx, query, args...)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

func (p *Postgres) RenameWorkspace(ctx context.Context, id int64, name string) error {
	return p.execOne(ctx, `update workspaces set name = $2 where id = $1 and deleted_at is null`, id, name)
}

func (p *Postgres) SetWorkspacePlan(ctx context.Context, id int64, plan string) error {
	return p.execOne(ctx, `update workspaces set plan = $2, plan_past_due = false, plan_ends_at = null, plan_from_stripe = false where id = $1 and deleted_at is null`, id, plan)
}

func (p *Postgres) SetSubscriptionPlan(ctx context.Context, id int64, plan string, pastDue bool, endsAt *time.Time) error {
	return p.execOne(ctx, `update workspaces set plan = $2, plan_past_due = $3, plan_ends_at = $4, plan_from_stripe = true where id = $1 and deleted_at is null`, id, plan, pastDue, endsAt)
}

func (p *Postgres) SuspendWorkspace(ctx context.Context, id int64, reason string) error {
	return p.execOne(ctx, `update workspaces set suspended = $2 where id = $1 and deleted_at is null`, id, reason)
}

// SetSigningPause reads the changed builds in its condition, so that it locks them before the workspace, as launches do.
func (p *Postgres) SetSigningPause(ctx context.Context, id int64, paused bool, now time.Time) error {
	return p.execOne(ctx, `
		with ready as (update builds set not_before = null where workspace_id = $1 and status = 'queued' and not_before is not null and not $2 returning id)
		update workspaces set signing_paused = $2, signing_changed_at = $3 where id = $1 and deleted_at is null and (select count(*) from ready) >= 0`, id, paused, now)
}

func (p *Postgres) SetStripeCustomer(ctx context.Context, id int64, customerID string, live bool) error {
	return p.execOne(ctx, `update workspaces set stripe_customer_id = $2, stripe_live = $3 where id = $1 and deleted_at is null`, id, customerID, live)
}

// ErrLiveCustomers reports that a test key was used with a database that has
// paying customers.
var ErrLiveCustomers = errors.New("store: the database has live Stripe customers")

// UseStripeMode prepares the database for a mode of Stripe. Going live removes
// the customers, plans and credits that test cards paid for, and returns how
// many workspaces had some. Going back to test mode is refused.
func (p *Postgres) UseStripeMode(ctx context.Context, live bool) (int64, error) {
	if !live {
		var paying bool
		err := p.pool.QueryRow(ctx, `select exists (select 1 from workspaces where stripe_live and stripe_customer_id is not null)`).Scan(&paying)
		if err == nil && paying {
			err = ErrLiveCustomers
		}
		return 0, err
	}
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	// What builds took from the balance goes too, or it would turn negative.
	if _, err := tx.Exec(ctx, `
		delete from build_credits c using workspaces w
		where w.id = c.workspace_id and w.stripe_customer_id is not null and not w.stripe_live
		  and (c.entry_key like 'checkout:%' or c.entry_key like 'reversal:%' or c.entry_key like 'build:%')`); err != nil {
		return 0, err
	}
	tag, err := tx.Exec(ctx, `
		update workspaces set stripe_customer_id = null,
			plan = case when plan_from_stripe then '' else plan end,
			plan_past_due = plan_past_due and not plan_from_stripe,
			plan_ends_at = case when plan_from_stripe then null else plan_ends_at end,
			plan_from_stripe = false
		where stripe_customer_id is not null and not stripe_live`)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), tx.Commit(ctx)
}

func (p *Postgres) WorkspaceMembers(ctx context.Context, id int64) ([]Member, error) {
	rows, err := p.pool.Query(ctx, `
		select u.id, u.login, m.role from workspace_members m
		join users u on u.id = m.user_id where m.workspace_id = $1 order by lower(u.login)`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Member{}
	for rows.Next() {
		var m Member
		if err := rows.Scan(&m.UserID, &m.Login, &m.Role); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// changeMember runs change under a lock on the workspace, so two owners cannot
// remove each other at the same time.
func (p *Postgres) changeMember(ctx context.Context, id, userID int64, keepsOwner bool, change string, args ...any) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `select id from workspaces where id = $1 for update`, id); err != nil {
		return err
	}
	var role Role
	var owners int
	if err := tx.QueryRow(ctx, `
		select role, (select count(*) from workspace_members where workspace_id = $1 and role = 'owner')
		from workspace_members where workspace_id = $1 and user_id = $2`, id, userID).Scan(&role, &owners); err != nil {
		return notFound(err)
	}
	if role == RoleOwner && owners == 1 && !keepsOwner {
		return ErrLastOwner
	}
	if _, err := tx.Exec(ctx, change, append([]any{id, userID}, args...)...); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (p *Postgres) SetMemberRole(ctx context.Context, id, userID int64, role Role) error {
	return p.changeMember(ctx, id, userID, role == RoleOwner,
		`update workspace_members set role = $3 where workspace_id = $1 and user_id = $2`, string(role))
}

func (p *Postgres) RemoveMember(ctx context.Context, id, userID int64) error {
	return p.changeMember(ctx, id, userID, false,
		`delete from workspace_members where workspace_id = $1 and user_id = $2`)
}

func (p *Postgres) Invite(ctx context.Context, i Invitation) (Invitation, error) {
	err := p.pool.QueryRow(ctx, `
		insert into workspace_invitations (workspace_id, github_id, login, role, invited_by, expires_at)
		select id, $2, $3, $4, $5, $6 from workspaces where id = $1 and deleted_at is null for share
		on conflict (workspace_id, github_id) do update
		set login = excluded.login, role = excluded.role, invited_by = excluded.invited_by, expires_at = excluded.expires_at
		returning id`,
		i.WorkspaceID, i.GitHubID, i.Login, string(i.Role), i.InvitedBy, i.ExpiresAt).Scan(&i.ID)
	return i, notFound(err)
}

const invitationColumns = `i.id, i.workspace_id, w.name, i.github_id, i.login, i.role, i.invited_by, i.expires_at`

func invitationFields(i *Invitation) []any {
	return []any{&i.ID, &i.WorkspaceID, &i.Workspace, &i.GitHubID, &i.Login, &i.Role, &i.InvitedBy, &i.ExpiresAt}
}

func (p *Postgres) invitations(ctx context.Context, where string, id int64, now time.Time) ([]Invitation, error) {
	rows, err := p.pool.Query(ctx, `
		select `+invitationColumns+` from workspace_invitations i
		join workspaces w on w.id = i.workspace_id
		where `+where+` and i.expires_at > $2 order by i.id`, id, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Invitation{}
	for rows.Next() {
		var i Invitation
		if err := rows.Scan(invitationFields(&i)...); err != nil {
			return nil, err
		}
		out = append(out, i)
	}
	return out, rows.Err()
}

func (p *Postgres) WorkspaceInvitations(ctx context.Context, id int64, now time.Time) ([]Invitation, error) {
	return p.invitations(ctx, `i.workspace_id = $1`, id, now)
}

func (p *Postgres) InvitationsFor(ctx context.Context, githubID int64, now time.Time) ([]Invitation, error) {
	return p.invitations(ctx, `i.github_id = $1`, githubID, now)
}

func (p *Postgres) AcceptInvitation(ctx context.Context, invitationID int64, user User, maxMembers int, now time.Time) (Membership, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return Membership{}, err
	}
	defer tx.Rollback(ctx)
	// The workspace is locked before its invitation, in the order of a deletion.
	var workspaceID int64
	if err := tx.QueryRow(ctx, `
		select id from workspaces where id = (select workspace_id from workspace_invitations where id = $1) and deleted_at is null for update`,
		invitationID).Scan(&workspaceID); err != nil {
		return Membership{}, notFound(err)
	}
	var role Role
	if err := tx.QueryRow(ctx, `
		delete from workspace_invitations where id = $1 and github_id = $2 and expires_at > $3
		returning role`, invitationID, user.GitHubID, now).Scan(&role); err != nil {
		return Membership{}, notFound(err)
	}
	var members int
	if err := tx.QueryRow(ctx, `
		select count(*) from workspace_members where workspace_id = $1 and user_id <> $2`, workspaceID, user.ID).Scan(&members); err != nil {
		return Membership{}, err
	}
	if maxMembers >= 0 && members >= maxMembers {
		return Membership{}, &QuotaError{Code: cloudapi.CodePlanRequired, Reason: "The workspace has as many members as its plan allows."}
	}
	// An existing member keeps the current role.
	if _, err := tx.Exec(ctx, `
		insert into workspace_members (workspace_id, user_id, role)
		select $1, id, $3 from users where id = $2 and deleted_at is null for share
		on conflict do nothing`, workspaceID, user.ID, string(role)); err != nil {
		return Membership{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Membership{}, err
	}
	return p.WorkspaceMember(ctx, workspaceID, user.ID)
}

func (p *Postgres) DeclineInvitation(ctx context.Context, invitationID, githubID int64) error {
	return p.execOne(ctx, `delete from workspace_invitations where id = $1 and github_id = $2`, invitationID, githubID)
}

func (p *Postgres) DeleteInvitation(ctx context.Context, workspaceID, invitationID int64) error {
	return p.execOne(ctx, `delete from workspace_invitations where id = $1 and workspace_id = $2`, invitationID, workspaceID)
}

func (p *Postgres) SaveWorkspaceRepository(ctx context.Context, r WorkspaceRepository) error {
	return p.execOne(ctx, `
		insert into workspace_repositories (workspace_id, repository_github_id, installation_github_id, full_name, private, default_branch)
		select id, $2, $3, $4, $5, $6 from workspaces where id = $1 and deleted_at is null for share
		on conflict (workspace_id, repository_github_id) do update
		set installation_github_id = excluded.installation_github_id, full_name = excluded.full_name, private = excluded.private,
		    default_branch = coalesce(nullif(excluded.default_branch, ''), workspace_repositories.default_branch)`,
		r.WorkspaceID, r.GitHubID, r.InstallationGitHubID, r.FullName, r.Private, r.DefaultBranch)
}

func (p *Postgres) SetSigningRules(ctx context.Context, workspaceID, githubID int64, rules []SigningRule) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	// The row lock makes two changes of one repository take turns.
	tag, err := tx.Exec(ctx, `
		select 1 from workspace_repositories where workspace_id = $1 and repository_github_id = $2 for update`, workspaceID, githubID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	if _, err := tx.Exec(ctx, `delete from build_signing_rules where workspace_id = $1 and repository_github_id = $2`, workspaceID, githubID); err != nil {
		return err
	}
	for _, rule := range rules {
		if _, err := tx.Exec(ctx, `
			insert into build_signing_rules (workspace_id, repository_github_id, ref_kind, pattern) values ($1, $2, $3, $4)`,
			workspaceID, githubID, rule.RefKind, rule.Pattern); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func (p *Postgres) SigningRules(ctx context.Context, workspaceID int64) ([]SigningRule, error) {
	rows, err := p.pool.Query(ctx, `
		select repository_github_id, ref_kind, pattern from build_signing_rules
		where workspace_id = $1 order by repository_github_id, ref_kind, pattern`, workspaceID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[SigningRule])
}

func (p *Postgres) SetSigningApproval(ctx context.Context, workspaceID, githubID int64, required bool) error {
	return p.execOne(ctx, `update workspace_repositories set signing_approval = $3 where workspace_id = $1 and repository_github_id = $2`, workspaceID, githubID, required)
}

func (p *Postgres) SigningApproval(ctx context.Context, workspaceID, githubID int64) (required bool, err error) {
	err = p.pool.QueryRow(ctx, `select exists (select 1 from workspace_repositories where workspace_id = $1 and repository_github_id = $2 and signing_approval)`, workspaceID, githubID).Scan(&required)
	return required, err
}

func (p *Postgres) WorkspaceRepositories(ctx context.Context, workspaceID int64) ([]WorkspaceRepository, error) {
	rows, err := p.pool.Query(ctx, `
		select workspace_id, repository_github_id, installation_github_id, full_name, private, default_branch, commit_statuses, signing_approval
		from workspace_repositories where workspace_id = $1 order by lower(full_name)`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []WorkspaceRepository{}
	for rows.Next() {
		var r WorkspaceRepository
		if err := rows.Scan(&r.WorkspaceID, &r.GitHubID, &r.InstallationGitHubID, &r.FullName, &r.Private, &r.DefaultBranch, &r.CommitStatuses, &r.SigningApproval); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// DeleteWorkspaceRepository also deletes the repository's signing secrets and
// triggers.
func (p *Postgres) DeleteWorkspaceRepository(ctx context.Context, workspaceID, githubID int64) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `delete from workspace_repositories where workspace_id = $1 and repository_github_id = $2`, workspaceID, githubID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	if _, err := tx.Exec(ctx, `delete from build_secrets where workspace_id = $1 and repository_github_id = $2`, workspaceID, githubID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `delete from build_triggers where workspace_id = $1 and repository_github_id = $2`, workspaceID, githubID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (p *Postgres) AddWorkspaceEvent(ctx context.Context, e WorkspaceEvent) error {
	_, err := p.pool.Exec(ctx, `
		insert into workspace_audit (workspace_id, actor, action, subject, created_at)
		select id, $2, $3, $4, $5 from workspaces where id = $1 and deleted_at is null`,
		e.WorkspaceID, e.Actor, e.Action, e.Subject, e.CreatedAt)
	return err
}

func (p *Postgres) WorkspaceEvents(ctx context.Context, workspaceID, beforeID int64, limit int) ([]WorkspaceEvent, error) {
	rows, err := p.pool.Query(ctx, `
		select id, workspace_id, actor, action, subject, created_at from workspace_audit
		where workspace_id = $1 and ($2::bigint = 0 or id < $2) order by id desc limit $3`, workspaceID, beforeID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []WorkspaceEvent{}
	for rows.Next() {
		var e WorkspaceEvent
		if err := rows.Scan(&e.ID, &e.WorkspaceID, &e.Actor, &e.Action, &e.Subject, &e.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
