create table if not exists stripe_customers (
    user_id bigint primary key references users (id) on delete cascade,
    customer_id text not null unique
);
