alter table agents add column if not exists labels text not null default '';
alter table agents add column if not exists max_jobs integer not null default 1;

create table if not exists jobs (
    id bigserial primary key,
    github_job_id bigint not null unique,
    run_id bigint not null default 0,
    user_id bigint not null references users (id) on delete cascade,
    repository_id bigint not null references repositories (id) on delete cascade,
    installation_github_id bigint not null default 0,
    workflow_name text not null default '',
    job_name text not null default '',
    labels text not null default '',
    status text not null default 'pending',
    conclusion text not null default '',
    agent_id bigint references agents (id) on delete set null,
    runner_name text not null default '',
    accepted_at timestamptz,
    started_at timestamptz,
    finished_at timestamptz,
    created_at timestamptz not null default now(),
    updated_at timestamptz not null default now()
);

create index if not exists jobs_user_idx on jobs (user_id, id desc);
create index if not exists jobs_status_idx on jobs (status, id);
create index if not exists jobs_agent_idx on jobs (agent_id, status);

create table if not exists job_ledger (
    id bigserial primary key,
    job_id bigint not null references jobs (id) on delete cascade,
    agent_id bigint not null references agents (id) on delete cascade,
    event text not null,
    runner_name text not null default '',
    result text not null default '',
    message text not null default '',
    event_key text not null default '',
    occurred_at timestamptz not null,
    created_at timestamptz not null default now()
);

create unique index if not exists job_ledger_event_idx
    on job_ledger (agent_id, event_key) where event_key <> '';
create index if not exists job_ledger_job_idx on job_ledger (job_id, id);

create table if not exists webhook_deliveries (
    delivery_id text primary key,
    event text not null default '',
    received_at timestamptz not null default now()
);

create table if not exists agent_runners (
    agent_id bigint not null references agents (id) on delete cascade,
    runner_name text not null,
    updated_at timestamptz not null default now(),
    primary key (agent_id, runner_name)
);

create index if not exists agent_runners_name_idx on agent_runners (runner_name);
