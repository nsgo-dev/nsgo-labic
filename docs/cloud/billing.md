# Plans and credits

The Pricing page lists the plans and their limits.

A plan belongs to one workspace. In your personal workspace it is for you alone, on every plan. To work with others, [make it a team](workspaces.md#make-a-team-of-your-personal-workspace), before or after you choose a plan.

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

The plan's credits, builds and downloads follow the calendar month in UTC, not the date of your invoice. They start again on the first day of each month. Unused credits are not carried over.

## When credits run out

New builds are refused. There is no automatic extra charge. You can wait for the next month, choose a larger plan, or buy prepaid credits. Owners and admins with a [confirmed email address](workspaces.md#email) get a message at 80% and at 100%.

**Prepaid credits** are for Starter and Team. They are used after the plan's credits and do not expire. While some are left, the plan's monthly number of builds does not limit you.

When the paid plan ends, they stay. A team workspace cannot use them until it has a paid plan again. A personal workspace can use them for what the free plan builds: public repositories, without signing.

## Packages

The plan limits how much the packages of a workspace take at one time, and how much of them is downloaded in a month. **Billing** shows both.

- A build reserves room for a package before it sends it. If the package does not fit, the build fails with the reason, and counts like any failed build. A new build is refused while there is no room at all, so that it does not use credits for nothing.
- Room comes back when packages reach the end of their retention, or with a larger plan.
- Nothing that you have is deleted or locked early. You can download your packages also when a limit is reached, or after a change to a smaller plan. Only new packages are refused.
- Each download link that NSGo Cloud makes counts as one download of the whole package, because the storage does not report how often a link was used in its five minutes. An interrupted or repeated download from one link is therefore not exact.

## Change or cancel a plan

An owner opens **Billing → Manage subscription and invoices**. That page is run by
Stripe, which handles all card data. There you can change the plan, update the card,
download invoices, and cancel.

- A cancelled plan stays active until the end of the paid period.
- If a payment fails, the plan stays active while Stripe tries again.
- When a plan ends, a personal workspace returns to the free plan. A team
  workspace can no longer build. Members can still download packages until these
  expire.
- You can [delete a workspace](workspaces.md#delete-a-workspace) when its plan has ended. Prepaid credits that are left are lost.
