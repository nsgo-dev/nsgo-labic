create table if not exists agent_groups (
    id bigserial primary key,
    user_id bigint not null references users (id) on delete cascade,
    name text not null,
    created_at timestamptz not null default now()
);

create unique index if not exists agent_groups_user_name_idx on agent_groups (user_id, lower(name));

create table if not exists agents (
    id bigserial primary key,
    user_id bigint not null references users (id) on delete cascade,
    group_id bigint references agent_groups (id) on delete set null,
    name text not null,
    token_hash text unique,
    tags text not null default '',
    os text not null,
    arch text not null,
    cpu_model text not null default '',
    cpu_cores integer not null default 0,
    memory_total_bytes bigint not null default 0,
    memory_type text not null default 'unknown',
    disk_type text not null default 'unknown',
    disk_total_bytes bigint not null default 0,
    cpu_percent double precision not null default 0,
    load1 double precision not null default 0,
    memory_used_bytes bigint not null default 0,
    disk_used_bytes bigint not null default 0,
    metrics_at timestamptz,
    last_seen_at timestamptz,
    revoked_at timestamptz,
    created_at timestamptz not null default now()
);

create index if not exists agents_user_idx on agents (user_id, id desc);

create table if not exists agent_enroll_tokens (
    id bigserial primary key,
    user_id bigint not null references users (id) on delete cascade,
    token_hash text not null unique,
    expires_at timestamptz not null,
    used_at timestamptz,
    created_at timestamptz not null default now()
);
