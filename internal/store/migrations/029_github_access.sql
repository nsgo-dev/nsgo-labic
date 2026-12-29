-- What each person sees on GitHub, read with their own authorization. A webhook may delete rows here but never adds one, because it names repositories that some members of an organization cannot read.
create table if not exists user_repositories (
    user_id bigint not null references users (id) on delete cascade,
    repository_id bigint not null references repositories (id) on delete cascade,
    active boolean not null default true,
    primary key (user_id, repository_id)
);

create index if not exists user_repositories_repository_idx on user_repositories (repository_id);

-- Each person pauses a repository for themselves, so that a member who can only read it cannot stop the jobs of the installation's owner. Nothing reads repositories.active from now on.
insert into user_repositories (user_id, repository_id, active)
select i.user_id, r.id, r.active from repositories r join installations i on i.id = r.installation_id
on conflict do nothing;

-- Several people share an installation. user_id is only the person whose agents and credits run its self-hosted jobs, and is null until someone connects it.
alter table installations alter column user_id drop not null;
alter table installations drop constraint installations_user_id_fkey;
alter table installations add constraint installations_user_id_fkey
    foreign key (user_id) references users (id) on delete set null;

-- A repository that left its installation keeps its row, because jobs and their billing refer to it.
alter table repositories alter column installation_id drop not null;
alter table repositories drop constraint repositories_installation_id_fkey;
alter table repositories add constraint repositories_installation_id_fkey
    foreign key (installation_id) references installations (id) on delete set null;
