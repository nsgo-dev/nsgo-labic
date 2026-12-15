create table if not exists pool_groups (
    id bigserial primary key,
    user_id bigint not null references users (id) on delete cascade,
    repository text not null,
    labels text not null,
    group_id bigint not null references agent_groups (id) on delete cascade,
    created_at timestamptz not null default now(),
    unique (user_id, repository, labels)
);

create index if not exists pool_groups_user_idx on pool_groups (user_id, id desc);
