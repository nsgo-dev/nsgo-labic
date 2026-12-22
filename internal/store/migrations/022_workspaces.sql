-- Builds, signing secrets, plans and billing belong to a workspace. Every user
-- has a personal workspace; team workspaces have members with roles.
create table if not exists workspaces (
    id bigserial primary key,
    name text not null,
    personal_user_id bigint unique references users (id) on delete cascade,
    plan text not null default '',
    stripe_customer_id text unique,
    created_at timestamptz not null default now()
);

create table if not exists workspace_members (
    workspace_id bigint not null references workspaces (id) on delete cascade,
    user_id bigint not null references users (id) on delete cascade,
    role text not null check (role in ('owner', 'admin', 'developer', 'viewer')),
    created_at timestamptz not null default now(),
    primary key (workspace_id, user_id)
);

create index if not exists workspace_members_user_idx on workspace_members (user_id);

create table if not exists workspace_invitations (
    id bigserial primary key,
    workspace_id bigint not null references workspaces (id) on delete cascade,
    github_id bigint not null,
    login text not null,
    role text not null check (role in ('owner', 'admin', 'developer', 'viewer')),
    invited_by text not null,
    expires_at timestamptz not null,
    unique (workspace_id, github_id)
);

create index if not exists workspace_invitations_github_idx on workspace_invitations (github_id);

create table if not exists workspace_repositories (
    workspace_id bigint not null references workspaces (id) on delete cascade,
    repository_github_id bigint not null,
    installation_github_id bigint not null,
    full_name text not null,
    private boolean not null,
    primary key (workspace_id, repository_github_id)
);

create table if not exists workspace_audit (
    id bigserial primary key,
    workspace_id bigint not null references workspaces (id) on delete cascade,
    actor text not null,
    action text not null,
    subject text not null default '',
    created_at timestamptz not null default now()
);

create index if not exists workspace_audit_idx on workspace_audit (workspace_id, id desc);

insert into workspaces (name, personal_user_id, plan, stripe_customer_id)
select u.login, u.id, coalesce(p.plan, ''), c.customer_id
from users u
left join account_plans p on p.user_id = u.id
left join stripe_customers c on c.user_id = u.id;

insert into workspace_members (workspace_id, user_id, role)
select id, personal_user_id, 'owner' from workspaces;

drop table account_plans;
drop table stripe_customers;

alter table builds add column workspace_id bigint references workspaces (id) on delete cascade;
alter table builds add column created_by text not null default '';
update builds b set workspace_id = w.id, created_by = w.name from workspaces w where w.personal_user_id = b.user_id;
alter table builds alter column workspace_id set not null;
drop index builds_user_idx;
create index builds_workspace_idx on builds (workspace_id, id desc);

-- The ciphertext of a secret is tied to its owner, so secrets saved before
-- workspaces existed cannot be moved and must be entered again.
drop table build_secrets;

create table build_secrets (
    id bigserial primary key,
    workspace_id bigint not null references workspaces (id) on delete cascade,
    repository_github_id bigint not null,
    kind text not null,
    name text not null,
    ciphertext bytea not null,
    updated_at timestamptz not null,
    unique (workspace_id, repository_github_id, kind, name)
);
