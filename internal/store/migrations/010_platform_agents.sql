alter table agents add column if not exists source text not null default 'user';
alter table agent_enroll_tokens add column if not exists source text not null default 'user';
alter table balance_ledger add column if not exists job_id bigint references jobs (id) on delete set null;
alter table jobs add column if not exists billed_minutes bigint not null default 0;
alter table jobs add column if not exists billed_credits bigint not null default 0;

-- Rollback: drop the added columns. The defaults keep older binaries working.
