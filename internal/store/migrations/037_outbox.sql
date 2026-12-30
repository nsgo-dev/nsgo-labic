-- Pushes that a trigger may build and that are not worked through yet. The row comes in one transaction with the delivery in webhook_deliveries, and goes when every trigger has its row in trigger_runs.
create table if not exists push_events (
    delivery_id text primary key,
    repository_github_id bigint not null,
    installation_github_id bigint not null,
    full_name text not null,
    private boolean not null,
    default_branch text not null default '',
    ref_kind text not null check (ref_kind in ('branch', 'tag')),
    ref text not null,
    commit_sha text not null,
    received_at timestamptz not null,
    attempts integer not null default 0,
    -- When a worker may take the push. A worker that takes it moves this ahead, so another one takes over when it stops.
    next_attempt_at timestamptz not null
);

create index if not exists push_events_next_idx on push_events (next_attempt_at);

-- What a delivery did for a trigger: it started a build, or was refused. The key lets a delivery that comes twice, or two workers, start a trigger once. Triggers can be deleted, so their id is no reference.
create table if not exists trigger_runs (
    delivery_id text not null,
    trigger_id bigint not null,
    workspace_id bigint not null references workspaces (id) on delete cascade,
    build_id bigint references builds (id) on delete cascade,
    repository text not null,
    ref_kind text not null,
    ref text not null,
    commit_sha text not null,
    app_dir text not null,
    target text not null,
    channel text not null,
    -- Why no build started. Both are empty for a build.
    code text not null default '',
    reason text not null default '',
    created_at timestamptz not null,
    primary key (delivery_id, trigger_id)
);

create index if not exists trigger_runs_refused_idx on trigger_runs (workspace_id, created_at desc) where build_id is null;
create index if not exists trigger_runs_build_idx on trigger_runs (build_id);

-- The newest result of each target on a commit, for GitHub.
create table if not exists commit_statuses (
    id bigserial primary key,
    workspace_id bigint not null references workspaces (id) on delete cascade,
    build_id bigint references builds (id) on delete cascade,
    repository_github_id bigint not null,
    installation_github_id bigint not null,
    repository text not null,
    commit_sha text not null,
    context text not null,
    -- 'queued' until the build ends, then its status. Empty for a push that was refused.
    state text not null,
    -- When the build was created or ended.
    since timestamptz not null,
    attempts integer not null default 0,
    -- Null when GitHub has the state, or refused it.
    next_attempt_at timestamptz,
    -- One worker at a time reports a row, so an older state cannot arrive after a newer one.
    claimed_until timestamptz,
    unique (repository_github_id, commit_sha, context)
);

create index if not exists commit_statuses_next_idx on commit_statuses (next_attempt_at) where next_attempt_at is not null;
create index if not exists commit_statuses_build_idx on commit_statuses (build_id);

-- An admin of the repository allows results of members who cannot push to it.
alter table workspace_repositories add column if not exists commit_statuses boolean not null default false;

-- The address that a user entered for notifications. Nothing but a code goes to an address before the user confirms it.
create table if not exists user_emails (
    user_id bigint primary key references users (id) on delete cascade,
    address text not null default '',
    confirmed_at timestamptz,
    pending_address text not null default '',
    code_hash text not null default '',
    code_expires_at timestamptz,
    code_attempts integer not null default 0,
    build_mail boolean not null default true,
    workspace_mail boolean not null default true
);

-- The body is emptied once a message was sent or given up.
create table if not exists notifications (
    id bigserial primary key,
    user_id bigint not null references users (id) on delete cascade,
    workspace_id bigint not null references workspaces (id) on delete cascade,
    -- What the message is about. It is recorded once for each person.
    event text not null,
    -- Whether the person gets it as an admin of the workspace, or for a build of their own.
    for_admins boolean not null,
    subject text not null,
    body text not null,
    created_at timestamptz not null,
    attempts integer not null default 0,
    -- As in push_events. Null when the message was sent or given up.
    next_attempt_at timestamptz,
    sent_at timestamptz,
    unique (user_id, event)
);

create index if not exists notifications_next_idx on notifications (next_attempt_at) where next_attempt_at is not null;

create index if not exists builds_finished_idx on builds (finished_at) where finished_at is not null;
