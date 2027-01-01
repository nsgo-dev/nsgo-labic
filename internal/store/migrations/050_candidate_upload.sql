-- Pin the connection that authorized a candidate even if the owner later replaces it.
alter table store_submissions add column if not exists upload_trigger_id bigint;
