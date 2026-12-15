# Credits for platform agents

Only jobs that run on **platform-sourced agents** (`source=platform`) consume
credits. User-owned agents and cloud-sourced GCP agents are free.

## Rules

- Credits are a single balance per user.
- A job is charged when it reaches `completed` or `failed`, by wall-clock time
  from `started_at` (falling back to `accepted_at`) to `finished_at`, rounded
  up to a whole minute with a one minute minimum. Cancelled jobs are not
  charged.
- Each operating system has its own rate in credits per minute:

  | OS | Default rate |
  |----|--------------|
  | linux | 1 |
  | windows | 2 |
  | macos | 6 |

  The agent's reported OS selects the rate; `darwin` uses the `macos` rate.
  Override with `LABIC_CREDITS_PER_MINUTE_LINUX`, `..._WINDOWS`, `..._MACOS`.
- The platform only asks a platform agent for capacity on a pool when the
  repository owner's balance covers at least one minute at that agent's rate.
  User-owned agents are never gated by credits.
- A job already running is never stopped. It may end with a negative balance.
- Each job is billed at most once; `billed_minutes` and `billed_credits` on the
  job record the charge and the ledger row carries `job_id`.

## Operator commands

Create a platform agent enrollment token owned by the operator, list platform
agents, or revoke one:

```bash
labic-server platform-agent --login <github-login> --labels labic-linux-x64 --max-jobs 1
labic-server platform-agents
labic-server platform-agent-revoke --id <agent-id>
```

`platform-agent` prints the one-line install command for the host. Share the
enrollment token with that host only; the agent registers with
`source=platform` and serves matching pools of every tenant.

Grant credits and inspect the balance:

```bash
labic-server credit --login <github-login> --credits 600 --reason pilot
labic-server balance --login <github-login>
```

`credit` writes a ledger entry and an audit event. There is no HTTP endpoint
for grants.

## Ledger

Every movement is one immutable row in `balance_ledger`: the delta, the OS,
minutes, the rate snapshot, the reason, and the job id for charges. The
balance in `balances` is the running sum and is updated in the same
transaction.

## Known gaps

- A job that disappears without a terminal webhook is not charged; reconcile
  those manually.
- There is no automatic stop, refund, invoice, or payment integration.
