-- The branch that the form of a new build proposes. Empty until the repository is read from GitHub again. 032 adds the same column to workspace_repositories.
alter table repositories add column if not exists default_branch text not null default '';
