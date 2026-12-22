-- Prepaid build credits. The balance of a workspace is the sum of its entries.
create table if not exists build_credits (
    id bigserial primary key,
    workspace_id bigint not null references workspaces (id) on delete cascade,
    entry_key text not null unique,
    credits bigint not null,
    description text not null,
    payment_intent text not null default '',
    created_at timestamptz not null
);

create index if not exists build_credits_workspace_idx on build_credits (workspace_id, id desc);
create index if not exists build_credits_payment_idx on build_credits (payment_intent) where payment_intent <> '';

-- The credits that the plan included when the build was created; -1 is no limit.
-- Builds from before this migration never use prepaid credits.
alter table builds add column if not exists included_credits bigint not null default -1;
alter table builds add column if not exists prepaid_credits bigint not null default 0;

alter table workspaces add column if not exists plan_past_due boolean not null default false;
alter table workspaces add column if not exists plan_ends_at timestamptz;
