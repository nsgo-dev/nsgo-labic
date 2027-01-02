-- Preserve the publisher's transfer receipt separately from the store's review.
alter table builds add column review_state text not null default '';
alter table builds add column review_checked_at timestamptz;
alter table store_submissions add column store_identity text not null default '';
alter table store_submissions add column check_after timestamptz not null default now();
alter table store_submissions add column correction_until timestamptz not null default '-infinity';
-- A candidate selected by the store consumes the same release slot as a formal tag.
alter table store_submissions add column reviewed_tag text not null default '';
create index store_reviewed_tag on store_submissions(workspace_id,target,store_app,reviewed_tag) where reviewed_tag<>'';
create index store_review_due on store_submissions (check_after,build_id);
