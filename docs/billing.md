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
- Before asking for capacity, the platform reserves one minute of credits for
  each in-flight (`accepted` or `running`) platform job at the rate of the
  agent attached to that job. A platform agent is only offered a pool when
  `balance - reserved credits >= that agent's one-minute rate`. Each slot
  assigned in a scheduling pass reduces the available balance by the agent's
  rate, so multiple platform agents and slots in the same pass share the same
  balance and cannot spend the same reservation twice. Jobs whose agent no
  longer exists add no reservation; a missing or non-positive rate falls back
  to 1 credit per minute, matching job settlement.
- User-owned agents and cloud-sourced (`source=cloud`) agents are never gated
  by credits or reservations.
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

## Stale jobs

A job that stays `accepted` or `running` without a terminal webhook longer than
`LABIC_JOB_STALE_AFTER` (default `2h`, measured from `started_at` or
`accepted_at`) is reconciled by the maintenance loop: the job is marked
`failed` with conclusion `stale` at the detection time, audited as
`job_reconciled`, and billed once with the normal rules using elapsed time up
to detection. The idempotent billing guard prevents a second charge. Jobs on
user-owned or cloud agents are also marked stale but stay free. The Jobs view
shows the `failed` state with the `stale` conclusion.

## Known gaps

- There is no automatic stop, refund, invoice, or payment integration.
- Balance exhaustion for a running platform job is not enforced yet: a job
  already running is never stopped, and the product policy for stopping or
  finishing the current job is pending.
