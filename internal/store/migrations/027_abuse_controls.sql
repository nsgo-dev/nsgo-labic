-- A reason here stops all builds of the workspace. Its members can read it.
alter table workspaces add column if not exists suspended text not null default '';
-- When the GitHub account was made. Set at every sign-in.
alter table users add column if not exists github_created_at timestamptz;
