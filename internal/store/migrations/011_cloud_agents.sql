alter table agents add column if not exists cloud_account_id bigint references cloud_accounts (id) on delete set null;
alter table agents add column if not exists instance_name text not null default '';
alter table agents add column if not exists cleanup_failed boolean not null default false;
alter table agent_enroll_tokens add column if not exists cloud_account_id bigint references cloud_accounts (id) on delete set null;
alter table agent_enroll_tokens add column if not exists instance_name text not null default '';

create index if not exists agents_cloud_account_idx on agents (cloud_account_id, id);

-- Rollback: drop index agents_cloud_account_idx and the added columns.
