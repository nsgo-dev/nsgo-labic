-- A build host runs disposable machines for builds. Hosts without a workspace
-- belong to the platform; the others run only their workspace's builds.
create table if not exists build_hosts (
    id bigserial primary key,
    workspace_id bigint references workspaces (id) on delete cascade,
    name text not null,
    os text not null check (os in ('linux', 'macos')),
    token_hash text not null unique,
    slots integer not null default 0,
    version text not null default '',
    created_at timestamptz not null default now(),
    last_seen_at timestamptz,
    revoked_at timestamptz
);

alter table builds add column host_os text not null default 'linux';
alter table builds add column pool text not null default 'platform' check (pool in ('platform', 'self'));
alter table builds add column host_id bigint references build_hosts (id) on delete set null;
alter table builds add column channel text not null default '';

create index if not exists builds_host_idx on builds (host_id) where host_id is not null and not runner_released;
