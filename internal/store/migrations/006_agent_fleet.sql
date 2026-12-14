create table if not exists agent_groups (
    id bigserial primary key,
    user_id bigint not null references users (id) on delete cascade,
    name text not null,
    created_at timestamptz not null default now(),
    unique (user_id, name)
);

alter table machines add column if not exists arch text not null default '';
alter table machines add column if not exists cpu_model text not null default '';
alter table machines add column if not exists cpu_threads int not null default 0;
alter table machines add column if not exists mem_bytes bigint not null default 0;
alter table machines add column if not exists mem_type text not null default '';
alter table machines add column if not exists disk_bytes bigint not null default 0;
alter table machines add column if not exists disk_type text not null default '';
alter table machines add column if not exists agent_version text not null default '';
alter table machines add column if not exists specs_reported_at timestamptz;
alter table machines add column if not exists cpu_percent double precision not null default 0;
alter table machines add column if not exists mem_used_bytes bigint not null default 0;
alter table machines add column if not exists disk_used_bytes bigint not null default 0;
alter table machines add column if not exists usage_reported_at timestamptz;
alter table machines add column if not exists group_id bigint references agent_groups (id) on delete set null;

create index if not exists machines_group_idx on machines (group_id, id);
create index if not exists agent_groups_user_idx on agent_groups (user_id, id);

-- Rollback: drop index agent_groups_user_idx, machines_group_idx; drop the
-- added machines columns; drop table agent_groups. The migration only adds
-- columns with defaults, so the previous binary keeps working on this schema.
