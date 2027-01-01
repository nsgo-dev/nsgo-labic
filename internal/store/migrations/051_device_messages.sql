-- A phone hears about what happens after it asked for it.
alter table api_devices add column if not exists registered_at timestamptz not null default now();

-- What phones are told. A phone gets one message about each event of a build, and its messages end with it.
create table if not exists device_messages (
    id bigserial primary key,
    user_id bigint not null,
    device_id text not null,
    event text not null,
    build_id bigint not null references builds (id) on delete cascade,
    created_at timestamptz not null,
    attempts integer not null default 0,
    -- As in push_events. Null when the message was sent or given up.
    next_attempt_at timestamptz,
    sent_at timestamptz,
    foreign key (user_id, device_id) references api_devices (user_id, id) on delete cascade,
    unique (user_id, device_id, event, build_id)
);

create index if not exists device_messages_next_idx on device_messages (next_attempt_at) where next_attempt_at is not null;

create index if not exists device_messages_build_idx on device_messages (build_id);
