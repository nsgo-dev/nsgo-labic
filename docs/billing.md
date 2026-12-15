# Credits for platform machines

Only runners on **platform machines** consume credits. Everything else is
free: user-authorized machines, one-off tokens, and every GCP instance (the
user's own key).

## Rules

- Credits are a single balance per user.
- A platform runner bills wall-clock time from claim to `completed` or `failed`,
  rounded up to a whole minute with a one minute minimum.
- Each operating system has its own rate in credits per minute:

  | OS | Default rate |
  |----|--------------|
  | linux | 1 |
  | windows | 2 |
  | macos | 6 |

  Override with `LABIC_CREDITS_PER_MINUTE_LINUX`, `..._WINDOWS`, `..._MACOS`.
- The rate is copied onto the runner when it is created, so changing the
  configuration never rewrites history.
- A runner cannot be created, and a queued runner cannot be claimed, when the
  balance is below one minute at that runner's rate.
- A job that is already running is never stopped. It may end with a negative
  balance, which the dashboard shows as owed credits.

## Platform agents

Platform agents are agents with `source=platform`, owned by the operator
account. They join the shared capacity pool and serve matching pools of every
tenant. The operator creates an enrollment token and runs the printed install
command on the host:

```bash
labic-server platform-agent --login <operator-login> --labels labic-linux-x64 --max-jobs 1
labic-server platform-agents
labic-server platform-agent-revoke --id <agent-id>
```

A job that runs on a platform agent is billed to the repository owner when the
job reaches `completed` or `failed`, by wall-clock time from `started_at`
(falling back to `accepted_at`) to `finished_at`, rounded up with a one minute
minimum, using the rate of the agent's operating system (darwin maps to the
macos rate). Each job is billed at most once. The platform only requests
platform capacity for a tenant when the balance covers at least one minute at
that rate; user-owned and cloud-sourced agents stay free.

## Operator commands (legacy platform machines)

Register a legacy platform machine and copy its token to the host:

```bash
labic-server platform-machine --name gpu-box-1 --os linux --labels linux,x64
```

Grant credits and inspect the balance:

```bash
labic-server credit --login <github-login> --credits 600 --reason pilot
labic-server balance --login <github-login>
```

`credit` writes a ledger entry and an audit event. There is no HTTP endpoint
for grants.

## Ledger

Every movement is one immutable row in `balance_ledger`: the delta, the OS,
minutes, the rate snapshot, the reason, and the runner id for charges. The
balance in `balances` is the running sum and is updated in the same
transaction.

## Known gaps

- Time is charged when the runner reports `completed` or `failed`. A runner that
  disappears without reporting is not charged; reconcile those manually.
- There is no automatic stop, refund, invoice, or payment integration.
