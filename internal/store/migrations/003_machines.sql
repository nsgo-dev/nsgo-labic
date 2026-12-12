create table if not exists machines (
    id bigserial primary key,
    user_id bigint not null references users (id) on delete cascade,
    name text not null,
    labels text not null,
    token_hash text unique,
    state text not null default 'authorized',
    created_at timestamptz not null default now(),
    last_seen_at timestamptz,
    revoked_at timestamptz
);

create index if not exists machines_user_idx on machines (user_id, id desc);

alter table runners add column if not exists machine_id bigint references machines (id) on delete set null;
alter table runners alter column token_hash drop not null;

create index if not exists runners_machine_idx on runners (machine_id, state, id);
