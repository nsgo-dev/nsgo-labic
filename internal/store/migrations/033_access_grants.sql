-- GitHub accounts that the operator admitted by hand, and those that may not sign in even with an invitation or a team. The id decides, because a login can be renamed and then taken by someone else.
create table if not exists access_grants (
    github_id bigint primary key,
    login text not null,
    note text not null default '',
    created_at timestamptz not null,
    revoked_at timestamptz
);
