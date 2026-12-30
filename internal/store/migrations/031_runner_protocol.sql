-- The platform could not store the package that the build sent last. Such a build ends as an error when it fails.
alter table builds add column if not exists platform_fault boolean not null default false;

-- A package that the runner announced and that is not stored yet. Its size counts towards the build's limit, and its expiry removes what was uploaded.
alter table build_artifacts add column if not exists pending boolean not null default false;
