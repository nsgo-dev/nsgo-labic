create table if not exists runners (
    id bigserial primary key,
    user_id bigint not null references users (id) on delete cascade,
    repository_id bigint not null references repositories (id) on delete cascade,
    label text not null,
    token_hash text not null unique,
    agent_token_hash text,
    state text not null default 'pending',
    created_at timestamptz not null default now(),
    expires_at timestamptz not null,
    enrolled_at timestamptz,
    last_seen_at timestamptz,
    finished_at timestamptz,
    revoked_at timestamptz
);

create index if not exists runners_user_idx on runners (user_id, id desc);
create index if not exists runners_state_idx on runners (state, expires_at);
create unique index if not exists runners_agent_token_idx
    on runners (agent_token_hash) where agent_token_hash is not null;
