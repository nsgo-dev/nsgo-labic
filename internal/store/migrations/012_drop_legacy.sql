alter table balance_ledger drop column if exists runner_id;
drop table if exists runners;
drop table if exists machines;

-- Destructive migration: back up the database before applying it.
