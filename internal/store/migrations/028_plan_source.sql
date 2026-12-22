-- Whether a Stripe subscription set the plan. Only then may the end of the
-- subscription take the plan away.
alter table workspaces add column if not exists plan_from_stripe boolean not null default false;
update workspaces set plan_from_stripe = true where stripe_customer_id is not null and plan in ('starter', 'team');
-- Whether the Stripe customer is from live mode. Every customer so far is not.
alter table workspaces add column if not exists stripe_live boolean not null default false;
