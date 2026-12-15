create table if not exists job_logs (
    id bigserial primary key,
    job_id bigint not null references jobs (id) on delete cascade,
    agent_id bigint not null references agents (id) on delete cascade,
    runner_name text not null,
    log_file text not null,
    start_offset bigint not null,
    line_no integer not null,
    text text not null,
    created_at timestamptz not null default now()
);

create unique index if not exists job_logs_batch_idx
    on job_logs (agent_id, runner_name, log_file, start_offset, line_no);
create index if not exists job_logs_job_idx on job_logs (job_id, id);
create index if not exists job_logs_created_idx on job_logs (created_at);
