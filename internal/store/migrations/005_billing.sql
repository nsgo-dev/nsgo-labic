create table if not exists balances (
    user_id bigint primary key references users (id) on delete cascade,
    credits bigint not null default 0,
    updated_at timestamptz not null default now()
);

create table if not exists balance_ledger (
    id bigserial primary key,
    user_id bigint not null references users (id) on delete cascade,
    delta_credits bigint not null,
    os text not null default '',
    minutes bigint not null default 0,
    credits_per_minute bigint not null default 0,
    reason text not null,
    runner_id bigint,
    created_at timestamptz not null default now()
);

create index if not exists balance_ledger_user_idx on balance_ledger (user_id, id desc);

alter table machines alter column user_id drop not null;
alter table machines add column if not exists system boolean not null default false;
alter table machines add column if not exists os text not null default 'linux';

alter table runners add column if not exists compute_source text not null default 'user';
alter table runners add column if not exists os text not null default 'linux';
alter table runners add column if not exists credits_per_minute bigint not null default 0;
alter table runners add column if not exists billed_minutes bigint not null default 0;
alter table runners add column if not exists billed_credits bigint not null default 0;
