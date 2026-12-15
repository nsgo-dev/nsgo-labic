alter table agent_runners add column if not exists removal_state text not null default '';
alter table agent_runners add column if not exists removal_error text not null default '';
alter table agent_runners add column if not exists removed_at timestamptz;
