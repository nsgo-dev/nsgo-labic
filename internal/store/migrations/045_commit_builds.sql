-- The builds of a commit from the newest, for the page of a build and for the list by commit. Nothing writes to the table meanwhile, because the server migrates while no control plane runs.
create index if not exists builds_commit_idx on builds (workspace_id, commit_sha, id desc);
