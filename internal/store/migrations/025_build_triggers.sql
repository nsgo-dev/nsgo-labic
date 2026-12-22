-- A trigger starts a build when a matching branch or tag is pushed.
create table if not exists build_triggers (
    id bigserial primary key,
    workspace_id bigint not null references workspaces (id) on delete cascade,
    repository_github_id bigint not null,
    user_id bigint not null references users (id) on delete cascade,
    created_by text not null,
    ref_kind text not null check (ref_kind in ('branch', 'tag')),
    pattern text not null,
    app_dir text not null default '.',
    target text not null,
    channel text not null default '',
    pool text not null default 'platform' check (pool in ('platform', 'self')),
    created_at timestamptz not null,
    unique (workspace_id, repository_github_id, ref_kind, pattern, app_dir, target, channel, pool)
);

create index if not exists build_triggers_repository_idx on build_triggers (repository_github_id);

alter table builds add column if not exists on_push boolean not null default false;
