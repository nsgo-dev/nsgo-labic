-- A workspace whose owner deleted it. The row stays without a name until nothing is left to delete, and longer when payments refer to it.
alter table workspaces add column if not exists deleted_at timestamptz;
alter table workspaces add column if not exists purged_at timestamptz;
create index if not exists workspaces_deleted_idx on workspaces (id) where deleted_at is not null and purged_at is null;

-- A deleted account. The row stays without a name, because builds of teams and records of payments refer to it. purged_at is set when nothing is left to delete.
alter table users add column if not exists deleted_at timestamptz;
alter table users add column if not exists purged_at timestamptz;
create index if not exists users_deleted_idx on users (id) where deleted_at is not null and purged_at is null;

-- A build belongs to its workspace. It outlives the member who started it, whose login stays in created_by.
alter table builds alter column user_id drop not null;
alter table builds drop constraint builds_user_id_fkey;
alter table builds add constraint builds_user_id_fkey foreign key (user_id) references users (id) on delete set null;

-- Which version of the terms and the privacy policy a person accepted, and where.
create table if not exists terms_acceptances (
    id bigserial primary key,
    user_id bigint not null references users (id) on delete cascade,
    version text not null,
    place text not null check (place in ('sign_in', 'checkout')),
    -- The workspace that a checkout paid for.
    workspace_id bigint references workspaces (id) on delete cascade,
    accepted_at timestamptz not null
);

create unique index if not exists terms_acceptances_sign_in_idx on terms_acceptances (user_id, version) where place = 'sign_in';

-- People whose free builds of a month are used although no workspace shows it any more. The key is a keyed hash of the GitHub account id.
create table if not exists free_build_holds (
    account_key text primary key,
    ends_at timestamptz not null
);

-- How long the machines of deleted builds existed on each day. The builds are gone, but the budget still counts what they used.
create table if not exists past_machine_use (
    day date primary key,
    seconds double precision not null
);
