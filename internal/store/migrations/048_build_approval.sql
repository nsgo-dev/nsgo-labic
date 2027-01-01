-- A build that would sign waits for an admin when its repository asks for that. Existing repositories keep building without.
alter table workspace_repositories add column if not exists signing_approval boolean not null default false;
alter table builds add column if not exists approval_asked_at timestamptz;
alter table builds add column if not exists approved_by text not null default '';
alter table builds add column if not exists approved_at timestamptz;

drop index if exists builds_open_idx;
create index if not exists builds_open_idx on builds (status) where status in ('awaiting_approval', 'queued', 'launching', 'running');
