alter table agent_runners add column if not exists repository text not null default '';
alter table agent_runners add column if not exists labels text not null default '';
alter table agent_runners add column if not exists state text not null default 'unknown';

create table if not exists runner_events (
    id bigserial primary key,
    user_id bigint not null references users (id) on delete cascade,
    agent_id bigint not null references agents (id) on delete cascade,
    runner_name text not null,
    repository text not null default '',
    labels text not null default '',
    event text not null,
    message text not null default '',
    occurred_at timestamptz not null,
    created_at timestamptz not null default now()
);

create index if not exists runner_events_user_idx on runner_events (user_id, id desc);
create index if not exists runner_events_runner_idx on runner_events (runner_name, id desc);
