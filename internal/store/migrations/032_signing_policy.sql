-- The branches and tags of a repository whose builds may use its signing credentials. A repository without a rule signs nothing.
create table if not exists build_signing_rules (
    workspace_id bigint not null,
    repository_github_id bigint not null,
    ref_kind text not null check (ref_kind in ('branch', 'tag')),
    pattern text not null,
    primary key (workspace_id, repository_github_id, ref_kind, pattern),
    foreign key (workspace_id, repository_github_id) references workspace_repositories (workspace_id, repository_github_id) on delete cascade
);

-- A name in signing_refs allowed the branch and the tag of that name. This program no longer uses the column.
insert into build_signing_rules (workspace_id, repository_github_id, ref_kind, pattern)
select r.workspace_id, r.repository_github_id, k.kind, p.pattern
from workspace_repositories r
cross join lateral regexp_split_to_table(r.signing_refs, '\s+') as p (pattern)
cross join (values ('branch'), ('tag')) as k (kind)
where p.pattern <> ''
on conflict do nothing;

-- The branch that the page suggests as the first rule. Empty until the repository is used again.
alter table workspace_repositories add column if not exists default_branch text not null default '';

-- Empty for a commit id, and for builds from before this column. Neither may sign.
alter table builds add column if not exists ref_kind text not null default '' check (ref_kind in ('', 'branch', 'tag'));

-- A row with a key_id has a data key of its own, which that key of a key management service wraps. The key of the configuration sealed the others.
alter table build_secrets add column if not exists key_id text not null default '';
alter table build_secrets add column if not exists wrapped_key bytea;
