-- What members see of a signing credential; its value stays encrypted.
alter table build_secrets add column if not exists detail text not null default '';
alter table build_secrets add column if not exists expires_at timestamptz;
-- Patterns of the refs that may use signing credentials. Empty allows every ref.
alter table workspace_repositories add column if not exists signing_refs text not null default '';
