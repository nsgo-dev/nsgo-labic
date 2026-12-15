alter table cloud_accounts add column if not exists network text not null default '';
alter table cloud_accounts add column if not exists subnet text not null default '';
alter table agents add column if not exists provision_error text not null default '';
