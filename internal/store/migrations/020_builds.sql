create table if not exists account_plans (
    user_id bigint primary key references users (id) on delete cascade,
    plan text not null,
    updated_at timestamptz not null default now()
);

create table if not exists builds (
    id bigserial primary key,
    user_id bigint not null references users (id) on delete cascade,
    repository_github_id bigint not null,
    repository text not null,
    installation_github_id bigint not null,
    private boolean not null,
    git_ref text not null,
    commit_sha text not null,
    app_dir text not null default '.',
    target text not null,
    status text not null default 'queued',
    reason text not null default '',
    credits_per_minute bigint not null,
    max_minutes bigint not null,
    billed_minutes bigint not null default 0,
    billed_credits bigint not null default 0,
    retention_days integer not null,
    launch_token_hash text unique,
    session_token_hash text unique,
    runner_id text not null default '',
    runner_released boolean not null default false,
    created_at timestamptz not null,
    launched_at timestamptz,
    claimed_at timestamptz,
    last_seen_at timestamptz,
    finished_at timestamptz
);

create index if not exists builds_user_idx on builds (user_id, id desc);
create index if not exists builds_open_idx on builds (status) where status in ('queued', 'launching', 'running');
create index if not exists builds_unreleased_idx on builds (id) where runner_id <> '' and not runner_released;

create table if not exists build_logs (
    id bigserial primary key,
    build_id bigint not null references builds (id) on delete cascade,
    line text not null
);

create index if not exists build_logs_build_idx on build_logs (build_id, id);

create table if not exists build_artifacts (
    id bigserial primary key,
    build_id bigint not null references builds (id) on delete cascade,
    name text not null,
    size bigint not null,
    sha256 text not null,
    storage_key text not null unique,
    expires_at timestamptz not null,
    unique (build_id, name)
);

create index if not exists build_artifacts_expiry_idx on build_artifacts (expires_at);

create table if not exists build_secrets (
    id bigserial primary key,
    user_id bigint not null references users (id) on delete cascade,
    repository_github_id bigint not null,
    kind text not null,
    name text not null,
    ciphertext bytea not null,
    updated_at timestamptz not null,
    unique (user_id, repository_github_id, kind, name)
);
