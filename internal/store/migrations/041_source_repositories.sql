-- Private repositories that the builds of another one may read. user_id is the admin who allowed it with their own access on GitHub, which every build checks again.
create table if not exists source_repositories (
    workspace_id bigint not null,
    -- The repository that is built.
    repository_github_id bigint not null,
    -- The repository that its builds may read.
    source_github_id bigint not null check (source_github_id <> repository_github_id),
    full_name text not null,
    user_id bigint not null references users (id) on delete cascade,
    created_at timestamptz not null,
    primary key (workspace_id, repository_github_id, source_github_id),
    foreign key (workspace_id, repository_github_id) references workspace_repositories (workspace_id, repository_github_id) on delete cascade
);

create index if not exists source_repositories_user_idx on source_repositories (user_id);

-- The version of NSGo in the go.mod of the commit, or empty when nobody could read it before the build.
alter table builds add column if not exists nsgo_version text not null default '';
