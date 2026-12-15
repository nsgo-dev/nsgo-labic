create table if not exists ignored_jobs (
    id bigserial primary key,
    github_job_id bigint not null unique,
    user_id bigint references users (id) on delete cascade,
    installation_github_id bigint not null default 0,
    repository text not null,
    job_name text not null default '',
    labels text not null default '',
    reason text not null,
    first_seen_at timestamptz not null default now(),
    last_seen_at timestamptz not null default now(),
    occurrences integer not null default 1
);

create index if not exists ignored_jobs_user_idx on ignored_jobs (user_id, last_seen_at desc);
create index if not exists ignored_jobs_seen_idx on ignored_jobs (last_seen_at);
