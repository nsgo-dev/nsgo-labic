-- Preserve the publisher's transfer receipt separately from the store's review.
alter table builds add column review_state text not null default '';
alter table builds add column review_checked_at timestamptz;
alter table store_submissions add column store_identity text not null default '';
alter table store_submissions add column check_after timestamptz not null default now();
alter table store_submissions add column correction_until timestamptz not null default '-infinity';
create index store_review_due on store_submissions (check_after,build_id);
