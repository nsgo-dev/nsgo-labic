-- The systems whose builds get a variable or file, and packages, which narrows it further to 'direct' or 'store'. Null means every build, which is what the values from before this migration keep.
alter table build_secrets add column if not exists systems text[];
alter table build_secrets add column if not exists packages text not null default '' check (packages in ('', 'direct', 'store'));

-- signing_policy says what happens to a build that cannot be signed. Empty stands for the default: a package for an app store must be signed, and others need not be. signing is empty until a machine asks for the build, and in the builds from before this migration.
alter table builds add column if not exists signing_policy text not null default '' check (signing_policy in ('', 'required', 'optional'));
alter table builds add column if not exists signing text not null default '';
alter table builds add column if not exists signed_with text[] not null default '{}';
alter table build_triggers add column if not exists signing_policy text not null default '' check (signing_policy in ('', 'required', 'optional'));

-- The certificate that signed a package, as the build machine read it from the file.
alter table build_artifacts add column if not exists signer_name text not null default '';
alter table build_artifacts add column if not exists signer_sha256 text not null default '';
