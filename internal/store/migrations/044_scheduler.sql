-- When a build of the workspace got a machine last. Workspaces take turns, and the one that waited the longest goes first.
alter table workspaces add column if not exists last_launch_at timestamptz;

-- Every build of a request with several targets, of which build_id is the first. Null for a request from before this column.
alter table api_requests add column if not exists build_ids bigint[];
