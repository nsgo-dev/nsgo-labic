create table if not exists users (
    id bigserial primary key,
    github_id bigint not null unique,
    login text not null,
    name text not null default '',
    avatar_url text not null default '',
    github_token_ciphertext bytea,
    created_at timestamptz not null default now()
);

create table if not exists sessions (
    id bigserial primary key,
    user_id bigint not null references users (id) on delete cascade,
    token_hash text not null unique,
    expires_at timestamptz not null,
    created_at timestamptz not null default now()
);

create index if not exists sessions_expires_at_idx on sessions (expires_at);

create table if not exists installations (
    id bigserial primary key,
    user_id bigint not null references users (id) on delete cascade,
    github_id bigint not null unique,
    account_login text not null,
    created_at timestamptz not null default now()
);

create table if not exists repositories (
    id bigserial primary key,
    installation_id bigint not null references installations (id) on delete cascade,
    github_id bigint not null unique,
    full_name text not null,
    private boolean not null default false
);

create index if not exists repositories_installation_idx on repositories (installation_id);

create table if not exists audit_events (
    id bigserial primary key,
    user_id bigint not null references users (id) on delete cascade,
    action text not null,
    subject text not null default '',
    created_at timestamptz not null default now()
);

create index if not exists audit_events_user_idx on audit_events (user_id, id desc);
