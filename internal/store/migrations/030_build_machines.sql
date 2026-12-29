-- How often a machine was started for the build and never claimed it.
alter table builds add column if not exists launch_attempts integer not null default 0;
-- A build that went back to the queue waits until then.
alter table builds add column if not exists not_before timestamptz;

-- Every machine that the launcher was asked for. A build can have several, one after another.
create table if not exists build_machines (
    id bigserial primary key,
    -- The name of the instance, and the build's runner_id while the build uses it.
    name text not null unique,
    build_id bigint not null references builds (id) on delete cascade,
    -- Where the launcher asked for the machine last. Both are empty for machines from before this table and for containers.
    zone text not null default '',
    machine_type text not null default '',
    created_at timestamptz not null,
    -- When the cloud accepted the machine. Without it, the machine may still appear.
    launched_at timestamptz,
    -- When the machine was seen to be gone.
    deleted_at timestamptz
);

create index if not exists build_machines_build_idx on build_machines (build_id);
create index if not exists build_machines_open_idx on build_machines (id) where deleted_at is null;

insert into build_machines (name, build_id, created_at, launched_at)
select runner_id, id, coalesce(launched_at, created_at), coalesce(launched_at, created_at) from builds
where runner_id <> '' and host_id is null and not runner_released
on conflict do nothing;

-- The operator's switch for all builds. Without a reason, builds start.
create table if not exists build_pause (
    id integer primary key default 1 check (id = 1),
    reason text not null,
    changed_at timestamptz not null
);
