-- A repository waits when GitHub shared it with all the others of its account and the person has not turned it on or off here yet. It is not active meanwhile. Repositories from before stay as they are.
alter table user_repositories add column if not exists waiting boolean not null default false;
