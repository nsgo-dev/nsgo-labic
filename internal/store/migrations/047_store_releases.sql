-- A release is an explicit opt-in. Existing store-channel builds only produce packages.
alter table build_triggers add column if not exists store_app text not null default '';
alter table build_triggers add column if not exists publish_key text not null default '';
alter table builds add column if not exists publication text not null default '';
create index if not exists publish_queue on builds(id) where publication = 'pending' and status = 'succeeded';

-- Retain a submission fence across retries, tag recreation and package cleanup.
create table if not exists store_submissions (
    workspace_id bigint not null references workspaces(id) on delete cascade,
    target text not null,
    store_app text not null,
    version_tag text not null,
    build_id bigint not null unique,
    started_at timestamptz not null default now(),
    primary key(workspace_id, target, store_app, version_tag)
);
