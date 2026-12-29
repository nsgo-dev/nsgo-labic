-- On-demand machines, one for each GitHub Actions job that asks for a class of the operator's runners file.
alter table jobs add column if not exists runner_class text not null default '';
create index if not exists jobs_runner_class_idx on jobs (id)
    where runner_class <> '' and status in ('pending', 'accepted', 'running');

create table if not exists runner_machines (
    id bigserial primary key,
    -- The name of the instance and of the runner on GitHub.
    name text not null unique,
    class text not null,
    user_id bigint not null references users (id) on delete cascade,
    repository_id bigint not null references repositories (id) on delete cascade,
    installation_github_id bigint not null,
    project text not null default '',
    zone text not null default '',
    machine_type text not null default '',
    -- GitHub's id of the runner, or 0 while the machine has none.
    runner_id bigint not null default 0,
    -- The job that the runner got, which can be another one than the job that made the control plane start the machine.
    github_job_id bigint not null default 0,
    state text not null default 'creating',
    reason text not null default '',
    created_at timestamptz not null,
    launched_at timestamptz,
    started_at timestamptz,
    ended_at timestamptz,
    -- When Compute Engine deletes the machine by itself.
    expires_at timestamptz,
    -- An ended machine is done when both are set.
    instance_deleted_at timestamptz,
    runner_removed_at timestamptz
);

create index if not exists runner_machines_user_idx on runner_machines (user_id, id desc);
create index if not exists runner_machines_open_idx on runner_machines (id)
    where instance_deleted_at is null or runner_removed_at is null;
