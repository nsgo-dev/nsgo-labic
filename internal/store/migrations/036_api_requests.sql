-- The idempotency keys of the API. A key belongs to a person, and the row holds it while its request runs, so of two requests with the same key only one starts a build, also on two servers.
create table if not exists api_requests (
    id bigserial primary key,
    user_id bigint not null references users (id) on delete cascade,
    key text not null,
    -- What the key came with, as a SHA-256.
    request_hash text not null,
    -- The build that the request started. Null while it runs.
    build_id bigint references builds (id) on delete cascade,
    created_at timestamptz not null,
    unique (user_id, key)
);

create index if not exists api_requests_created_idx on api_requests (created_at);
create index if not exists api_requests_build_idx on api_requests (build_id);

-- The first and the last line of a failed build's log that show why it failed. The text stays in build_logs alone and ends with it.
alter table builds add column if not exists failure_from bigint not null default 0;
alter table builds add column if not exists failure_to bigint not null default 0;

-- While signing is paused, builds that would sign wait.
alter table workspaces add column if not exists signing_paused boolean not null default false;
-- When it was paused or resumed. The time in the queue starts again then.
alter table workspaces add column if not exists signing_changed_at timestamptz;
