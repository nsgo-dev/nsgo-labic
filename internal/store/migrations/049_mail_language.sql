-- Messages are in the language that the person chose on the website. Empty is English.
alter table user_emails add column if not exists language text not null default '';
