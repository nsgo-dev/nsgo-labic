create table if not exists cloud_accounts (
    id bigserial primary key,
    user_id bigint not null references users (id) on delete cascade,
    provider text not null default 'gcp',
    name text not null,
    project text not null,
    zone text not null,
    machine_type text not null,
    image text not null,
    credentials_ciphertext bytea not null,
    created_at timestamptz not null default now(),
    last_validated_at timestamptz,
    revoked_at timestamptz
);

create index if not exists cloud_accounts_user_idx on cloud_accounts (user_id, id desc);

alter table machines add column if not exists cloud_account_id bigint references cloud_accounts (id) on delete set null;
alter table machines add column if not exists instance_name text;
alter table machines add column if not exists cleanup_failed boolean not null default false;
