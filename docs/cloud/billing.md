# Plans and credits

The Pricing page lists the plans and their limits.

## Credits

A credit is one minute of a Linux build machine. Where Macs are offered, a minute on
one costs more, and the Pricing page has the rate. Time counts from when the machine takes the build
until the build ends. A started minute counts as a full minute. Waiting is free,
and so are builds that end because of a fault of NSGo Cloud. If the machine stops
responding, the time until its last contact counts, because a build that uses all
memory can cause that. Contact support if it was not your build.

A build reserves the credits for its longest possible time when it starts, and
returns what it did not use when it ends. That is why the page can show more
credits in use while builds run.

The plan's credits return on the first day of each month, in UTC. Unused credits
are not carried over.

## When credits run out

New builds are refused. There is no automatic extra charge. You can wait for the next month, choose a larger plan, or buy prepaid credits. Owners and admins with a [confirmed email address](workspaces.md#email) get a message at 80% and at 100%.

**Prepaid credits** are for Starter and Team. They are used after the plan's
credits and stay until you use them. While some are left, the plan's monthly number
of builds does not limit you.

## Change or cancel a plan

An owner opens **Billing → Manage subscription and invoices**. That page is run by
Stripe, which handles all card data. There you can change the plan, update the card,
download invoices, and cancel.

- A cancelled plan stays active until the end of the paid period.
- If a payment fails, the plan stays active while Stripe tries again.
- When a plan ends, a personal workspace returns to the free plan. A team
  workspace can no longer build. Members can still download packages until these
  expire.
