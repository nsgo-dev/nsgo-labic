alter table runners add column if not exists agent_id bigint references agents (id) on delete set null;
alter table runners add column if not exists dispatched_at timestamptz;

create index if not exists runners_agent_idx on runners (agent_id, state, id);
