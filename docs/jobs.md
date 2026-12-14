# GitHub jobs, agents and the execution ledger

Labic turns a queued GitHub Actions job into work for a host agent. No runner is
created by hand. GitHub stays the scheduler; the platform decides which agent
adds capacity, and the agent reports its local execution ledger.

## GitHub App setup

1. Add the webhook URL `<base-url>/api/v1/github/webhook`.
2. Set the webhook secret and export the same value as
   `LABIC_GITHUB_WEBHOOK_SECRET`.
3. Subscribe to the `workflow_job` event.
4. Repository permissions:
   - Metadata: read
   - Administration: read and write (registration tokens)
   - Actions: read (workflow job events)

The endpoint verifies `X-Hub-Signature-256` with HMAC-SHA256. A missing or
invalid signature returns 401. Deliveries are idempotent by
`X-GitHub-Delivery`. Only `workflow_job` events with `self-hosted` in the labels
create work. Jobs for repositories the App has not installed, or for another
installation, are ignored.

## Labels

A job matches an agent when every job label is available on the agent. The agent
provides:

- `self-hosted`
- the operating system from the host profile, for example `linux` or `darwin`
- the architecture from the host profile, for example `x64` or `arm64`
- every custom label passed with `--labels`

A job for `runs-on: [self-hosted, linux, x64, labic-linux-x64]` needs all four
labels. A job without `self-hosted` never reaches an agent.

## Agent

```bash
labic-agent --url https://<host> --register-token <enrollment-token> \
  --state-dir ./agent-state --runner-dir ./actions-runner \
  --labels labic-linux-x64 --max-jobs 1
```

- `--runner-dir` is the unpacked actions runner. With `--max-jobs` above one,
  put one unpacked runner per slot in numbered subdirectories (`1/`, `2/`).
- `--max-jobs` bounds concurrent jobs. The agent rejects an offer with
  `agent is busy` when the limit is reached.
- A slot is bound to the first repository and label set it serves. The runner
  registration, name and directory are reused for later jobs of the same
  repository and labels. The runner process runs for the accepted job and stops
  after it, so GitHub cannot assign an unexpected job to an idle runner.
- Omitting `--runner-dir` keeps the agent in monitoring mode. It reports
  metrics and rejects every offer.

The state directory stores the agent identity and `runner_slots.json`. A restart
reuses the same agent row, runner names and configured runner directories.

## Stream messages

All messages are JSON envelopes with version `1`, a `type`, an optional `id` and
a `payload`.

| Direction | Type | Payload |
|-----------|------|---------|
| server → agent | `job.offer` | `job_id`, `github_job_id`, `run_id`, `repository`, `repository_url`, `workflow_name`, `job_name`, `labels` |
| agent → server | `job.accepted` | `job_id` |
| agent → server | `job.rejected` | `job_id`, `reason` |
| server → agent | `job.confirmed` | `job_id` |
| server → agent | `job.withdrawn` | `job_id`, `reason` |
| agent → server | `agent.hello` | `labels`, `max_jobs`, `runners` |
| server → agent | `server.disconnect` | `reason` |

An offer is valid until the platform withdraws it. The agent may accept one
offer per free slot. A rejection, a timeout or a disconnect returns the job to
`pending`; the platform excludes that agent for a short backoff and retries.

After `job.confirmed`, the agent calls the prepare endpoint and reports ledger
events over HTTP. These operations survive a stream reconnect.

## HTTP endpoints

`POST /api/v1/agents/jobs/{id}/prepare` with `Authorization: Bearer <agent
token>` returns the repository URL, labels and a one-time registration token.
Only the assigned agent can call it.

`POST /api/v1/agents/jobs/{id}/events` with the same token records a ledger
event:

```json
{
  "event": "finished",
  "runner_name": "labic-9-1",
  "result": "success",
  "message": "",
  "occurred_at": "2026-12-14T14:29:08Z",
  "event_key": "11:finished"
}
```

Events: `accepted`, `prepared`, `started`, `finished`, `failed`. `event_key` is
unique per agent and job event, so retries are idempotent. The platform records
`accepted` itself when the agent accepts. The agent reports the rest.

## Job states

`pending` → `accepted` → `running` → `completed`, `failed` or `cancelled`.

- `pending`: queued by GitHub, or waiting for an agent with capacity.
- `accepted`: an agent accepted; the registration token was issued.
- `running`: the agent reported `started` or GitHub sent `in_progress`.
- `completed`, `failed`, `cancelled`: the authoritative GitHub
  `workflow_job.completed` conclusion.

The agent's `finished` result is recorded in the ledger. It does not override
the GitHub conclusion. If the webhook never arrives, the job stays `running`;
the ledger still shows the local result.

## Dashboard

The Jobs view lists each job with its repository, labels, agent, runner, state
and ledger summary. The job page shows the full ledger. The Agents view shows
the declared labels, the job limit and the current job count. There is no
manual runner form.

## Failure handling

- The agent is offline or busy: the job stays `pending` and is offered later.
- The offer is not acknowledged: the platform withdraws it and retries.
- The agent accepts but never reports `prepared` or `started` within 15 minutes:
  the job returns to `pending` so another agent can take it.
- The agent rejects the offer because it is busy or does not serve the labels:
  the job stays `pending`; the same agent is not offered again immediately.
- Runner configuration fails: the agent reports `failed` and frees the slot.
  The next job can still be accepted.
- The agent is revoked: its stream closes, its local runner stops, and its
  accepted or running jobs are marked `failed` with conclusion `agent_revoked`.
- GitHub cancels or times out the job: the `completed` webhook sets the terminal
  state even if the agent already stopped its runner.

## Security

- The webhook secret is never logged. The signature check uses a constant-time
  comparison.
- Agent tokens and runner registration tokens are never rendered in HTML or
  logged.
- The platform stores only the agent token hash. Registration tokens are minted
  on demand and returned only to the assigned agent.
- Every job, ledger event and dashboard query is scoped by user id.

## Known gaps

- The platform cannot force GitHub to assign a specific job to a specific
  runner. It controls which agent adds a matching runner; GitHub assigns the
  queued job.
- Revoking an agent stops the local runner but does not unregister it on GitHub.
  Unregistering needs a removal token and is not implemented yet.
- Runner logs are not streamed. The ledger uses the runner `_diag/Runner_*.log`
  markers and GitHub webhooks.
- A job that arrives before its repository is synced is ignored; rerun the
  workflow after connecting the repository.
- `webhook_deliveries` is not pruned automatically. Prune it periodically on
  long-running deployments.
