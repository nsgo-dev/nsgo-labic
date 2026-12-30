-- The sign-ins of apps and tools. Only the SHA-256 of a token is stored, and deleting its row ends it.
create table if not exists api_tokens (
    id bigserial primary key,
    user_id bigint not null references users (id) on delete cascade,
    token_hash text not null unique,
    -- What the device calls itself.
    name text not null,
    client text not null,
    scopes text[] not null,
    created_at timestamptz not null,
    last_used_at timestamptz not null,
    expires_at timestamptz not null
);

create index if not exists api_tokens_user_idx on api_tokens (user_id);

-- The codes that a client exchanges for a token. Taking a code deletes its row, so it works once.
create table if not exists api_codes (
    code_hash text primary key,
    kind text not null check (kind in ('sign_in', 'pairing')),
    user_id bigint not null references users (id) on delete cascade,
    scopes text[] not null,
    -- The rest is empty for a pairing code, whose client is not known yet.
    client text not null default '',
    name text not null default '',
    redirect_uri text not null default '',
    challenge text not null default '',
    expires_at timestamptz not null,
    check (kind = 'pairing' or (client <> '' and redirect_uri <> '' and challenge <> ''))
);

create index if not exists api_codes_user_idx on api_codes (user_id);

-- Where push messages of a sign-in go. They end with it.
create table if not exists api_devices (
    user_id bigint not null references users (id) on delete cascade,
    -- The client chooses it and keeps it across sign-ins.
    id text not null,
    token_id bigint not null unique references api_tokens (id) on delete cascade,
    platform text not null,
    environment text not null,
    push_token text not null,
    activity_token text not null,
    language text not null,
    events text[] not null,
    primary key (user_id, id),
    unique (platform, push_token)
);
