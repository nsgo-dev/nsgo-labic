# GitHub jobs, agents and the execution ledger

Labic turns queued GitHub Actions jobs into runner capacity on host agents. No
runner is created by hand. The platform counts the pending queue and asks agents
to provide enough matching runners; GitHub still assigns each queued job to a
runner.

## GitHub App setup

1. Add the webhook URL `<base-url>/api/v1/github/webhook`.
2. Set the webhook secret and export the same value as
   `LABIC_GITHUB_WEBHOOK_SECRET`.
3. Subscribe to the `workflow_job` and `repository` events.
4. Repository permissions:
   - Metadata: read
   - Administration: read and write (registration tokens)
   - Actions: read (workflow job events)

The endpoint verifies `X-Hub-Signature-256` with HMAC-SHA256. A missing or
invalid signature returns 401. Deliveries are idempotent by
`X-GitHub-Delivery`: a delivery that was applied is not applied again, and one that failed halfway is answered with 500 and can come again. Delivery ids are kept for `LABIC_WEBHOOK_RETENTION`
(default 30 days); expired ids are pruned when a new delivery is recorded.
Only `workflow_job` events with `self-hosted` or the label of an [on-demand
class](on-demand-runners.md) in the labels create work. Jobs
for repositories the App has not installed, or for another installation, are
ignored. A queued job for an installation whose repository is not connected is
recorded in `ignored_jobs` (keyed by GitHub job id with an occurrence counter
and last seen time) and shown on the dashboard as **Ignored jobs** for the
installation owner, with a reminder to connect the repository and rerun the
workflow. A queued job for a repository that is installed but paused is
recorded the same way with reason `repository is not active`; activate the
repository on the Repositories page and rerun the workflow. Entries older than
seven days are pruned when a new ignored job is recorded. An unknown
installation is recorded without a user owner, and so is a private repository that the owner cannot read on GitHub.

### Lost events

GitHub does not repeat a delivery that failed. Every minute, the control plane reads the list of deliveries from GitHub and asks for the `workflow_job` events again that nothing has accepted. It needs no permission for this.

- An event must be at most six hours old, and among the last 1000 deliveries of the App. After a longer outage, redeliver older events under **Advanced** in the App's settings, or start the jobs again.
- An event gets up to eight more attempts, after 1, 2, 4, 8, 16 and 32 minutes and then every hour.
- A pass asks for at most 50 events. When GitHub refuses, the next pass waits for one minute, then two, and at most five.
- Other events, such as pushes and changes of repositories, are not requested again.

Events can come late and in any order. When a queued event is about a job that is older than a minute, the control plane first asks GitHub whether the job still waits. A job that has started or ended meanwhile is recorded that way and gets no runner.

## Who sees and owns an installation

Everyone who has access to an installation on GitHub can use it here. Each person sees only the repositories that GitHub lists for their own token. The list is read at sign-in, when GitHub returns to `/setup`, and by **Refresh repositories**. A webhook removes and renames repositories, and never adds one: it covers the whole installation, and some members cannot read all of it.

Jobs run for one person, whose agents and credits they use: the first who chose **Install App on GitHub** or **Connect repositories** here. Signing in, refreshing, or connecting later does not change that. To move the jobs, uninstall the App and connect again. A job of a repository that this person cannot read is ignored as not connected.

A repository that leaves the installation disappears for everyone. Its jobs and ledger stay.

## Repository activation

Repositories synced from an installation start active. The Repositories page
lists every connected repository with an Active switch and offers an Activate
control for paused repositories. Each person pauses for themselves, and the
flag is stored in `user_repositories.active`. Jobs follow the flag of the
person they run for.

- A paused repository does not accept queued jobs. The webhook records an
  ignored job with reason `repository is not active` instead of creating a job.
- A paused repository does not issue runner registration tokens. The runner
  prepare endpoint returns 403 `repository is not active`.
- A sync keeps the flag of repositories that the person already sees. A repository that is new to them starts active.
- Export and import do not carry the flag. After an import, a repository appears active once the person signs in.

## Labels

A job matches an agent when every job label is available on the agent. The agent
provides:

- `self-hosted`
- the operating system from the host profile, for example `linux` or `darwin`
  (on macOS, GitHub's default `macOS` label matches the same host)
- the architecture from the host profile, for example `x64` or `arm64`
- every custom label passed with `--labels`

A job for `runs-on: [self-hosted, linux, x64, labic-linux-x64]` needs all four
labels. A job without `self-hosted` never reaches an agent. A job that names an [on-demand class](on-demand-runners.md) gets a machine of its own instead of an agent, with or without `self-hosted`.

## Pools

A pool is one repository plus one label set, for example `acme/one` with
`self-hosted,linux,x64,labic-linux-x64`.

1. A queued webhook creates a `pending` job.
2. The platform counts pending jobs per pool. That count is the desired runner
   count, capped by the total capacity of matching online agents.
3. The platform sends `capacity.request` to agents. An agent accepts a count up
   to its free slots and `--max-jobs`.
4. The agent prepares that many reusable runners for the repository and labels,
   then keeps them running.
5. GitHub assigns queued jobs to matching runners. One runner runs one job at a
   time.
6. When the pending count drops, the platform lowers the desired count and the
   agent stops extra runners. It keeps the runner registration for the next job
   in that pool.
7. When the pending count reaches zero, the desired count is zero and no runner
   process stays idle.

The platform does not bind a specific job to a specific runner. It provides the
right amount of matching capacity; the `runner_name` in the webhook is the
source of truth for which runner executed which job.

### Group targets

A pool can be bound to one agent group from the dashboard Groups card
(repository, labels and group). Capacity requests for that pool then go only
to matching agents in that group; other agents are released back to zero.
Removing the target returns the pool to the default behaviour: matching agents
of the account plus shared platform agents. Labels in a target are stored in
sorted canonical order.

## Agent

```bash
labic-agent --url https://<host> --register-token <enrollment-token> \
  --state-dir ./agent-state --runner-dir ./actions-runner \
  --labels labic-linux-x64 --max-jobs 1
```

- `--runner-dir` is the unpacked actions runner. With `--max-jobs` above one,
  put one unpacked runner per slot in numbered subdirectories (`1/`, `2/`).
- `--max-jobs` is the total number of runner slots on the host.
- A slot binds to the first repository and label set it serves. The registration,
  name and directory are reused for that pool. Use more slots to serve more
  pools. The runner stays registered between jobs; when a pool needs no
  capacity the agent stops the runner process group and starts the same
  registration again on the next capacity request.
- When a pool needs capacity and no unbound slot is free, the agent may move
  an idle slot bound to a pool whose desired count is zero. It first calls
  `POST /api/v1/agents/runners/remove` with reason `rebalance` to unregister
  the old repository runner, then configures the slot for the new pool. A slot
  that is running, stopping or executing a job never moves. A successful or
  failed move starts a cooldown (default two minutes; a failed unregistration
  also backs off for 30 seconds) so slots do not bounce between pools. If
  unregistration fails the old binding stays in place and the failure is
  visible in the dashboard runner cleanup list. The platform audits
  `runner_rebalanced` for each moved slot.
- Omitting `--runner-dir` keeps the agent in monitoring mode. It reports
  metrics but rejects capacity requests.

The state directory stores the agent identity and `runner_slots.json`. A restart
reuses the same agent row, runner names and configured runner directories.

## Stream messages

All messages are JSON envelopes with version `1`, a `type`, an optional `id` and
a `payload`.

| Direction | Type | Payload |
|-----------|------|---------|
| server → agent | `capacity.request` | `repository`, `repository_url`, `labels`, `desired` |
| agent → server | `capacity.accepted` | `repository`, `labels`, `count`, `runners` |
| agent → server | `capacity.rejected` | `repository`, `labels`, `reason` |
| agent → server | `agent.hello` | `labels`, `max_jobs`, `runners` (each with `name`, `repository`, `labels`, `state`) |
| server → agent | `server.disconnect` | `reason` |

`capacity.request` asks one agent for a target count in one pool. The agent
replies with the count it actually serves. A rejection sets that agent's target
to zero and the platform backs off for 30 seconds before retrying.

The agent hello restores runner names and pool assignments after a reconnect.
The platform seeds its allocation from running runners in the hello.

## HTTP endpoints

All use `Authorization: Bearer <agent token>`.

`POST /api/v1/agents/runners/prepare` with `repository` and `labels` returns the
repository URL, labels and a one-time registration token for a new runner. A
paused repository returns 403 `repository is not active`.

`POST /api/v1/agents/runners/events` records runner lifecycle events:
`started`, `stopped`, `configured` or `failed` with `runner_name`, `repository`,
`labels` and an optional message.

`POST /api/v1/agents/runners/logs` sends one incremental batch of runner log
lines: `runner_name`, `log_file`, `start_offset` and up to 64 lines. Each batch
is at most 12 KiB and each line is cut at 500 characters. The agent redacts
credential-shaped strings and retries the same batch with the same offset
after a failure; the store deduplicates by `(agent_id, runner_name, log_file,
start_offset, line_no)`, so a reconnect or retry never repeats lines. A batch
for a runner with no job yet returns 404 and is retried briefly. The platform
redacts again before storing. Per job, only the latest 2000 lines are kept;
lines older than 7 days are pruned when new lines arrive. The job page renders
the latest 200 lines and polls `GET /jobs/{id}/logs?after=<id>` every 2
seconds; polling stops after the job is terminal and the tail is drained.

`POST /api/v1/agents/runners/remove` removes one runner registration on
GitHub: `runner_name`, `repository` and an optional `reason` (`revoke` or
`rebalance`). The platform uses the App installation token (Administration
write) to find the repository runner by name and delete it; a runner that is
already gone counts as removed. The `agent_runners` row records
`removal_state` (`removed` or `failed`), `removal_error` and `removed_at`.
Failures return 502, are audited as `runner_unregister_failed` and stay in the
dashboard **Runner cleanup** list until **Retry cleanup** succeeds. Revoking an
agent unregisters all of its recorded runners the same way; successful
removals audit `runner_unregistered`, and a `rebalance` reason also audits
`runner_rebalanced`. A new runner event for the same name clears the removal
state. The GitHub runner removal token is only used by the runner `config.sh`
itself; the control plane deletes through the REST API.

`POST /api/v1/agents/runners/jobs` records a local job event:

```json
{
  "runner_name": "labic-9-1",
  "event": "finished",
  "result": "success",
  "message": "build",
  "occurred_at": "2026-12-14T14:29:08Z",
  "event_key": "labic-9-1:finished:1765722548"
}
```

The platform finds the open job by `runner_name` and attaches the event to its
ledger. If the webhook for the job has not arrived yet, the endpoint returns 404
and the agent retries for a short window. `event_key` is unique per agent and
event, so retries are idempotent.

The agent reads `Running job:` and `Job ... completed with result:` from the
runner `_diag/Runner_*.log` file. It ignores lines from earlier jobs.

## Job states

`pending` → `running` → `completed`, `failed` or `cancelled`.

- `pending`: queued by GitHub and waiting for a runner or for capacity.
- `running`: GitHub sent `in_progress`, or the agent reported a started event.
- `completed`, `failed`, `cancelled`: the authoritative GitHub
  `workflow_job.completed` conclusion.

The agent's `finished` result is recorded in the ledger. It does not override
the GitHub conclusion. If the webhook never arrives, the job stays `running`;
the ledger still shows the local result.

## Dashboard

The Queue view lists every pool with its pending count, `actual / desired`
runners and assigned agents. The Jobs view lists each job with its repository,
labels, runner, state and ledger summary. The job page shows the full ledger.
The Agents view shows the declared labels, the slot limit and the current job
count. There is no manual runner form.

The workspace shell groups the pages in the sidebar. The Dashboard keeps the
existing sections. The Runners page shows active, registered and failed runner
counts with search by runner, repository, agent or labels, filters for state,
source and repository, and ten runners per page. A runner card expands to show
its agent, source, labels, state and removal error. The Repositories page
connects the GitHub App, activates paused repositories and toggles each
repository Active switch. The shell collapses through the sidebar toggle and
keeps that choice in `localStorage` under `labic-sidebar`.

## Failure handling

- No matching agent or no free slot: the job stays `pending`; the platform keeps
  the desired count and retries when capacity changes.
- An agent rejects a capacity request: the platform backs off for that agent and
  pool, then retries; other agents can take the capacity.
- A runner fails to start or exits unexpectedly: the agent reports `failed`; the
  platform reduces that allocation and re-evaluates the queue.
- The agent is offline: its allocation is removed; jobs stay pending.
- The agent is revoked: its stream closes, its runners stop, and its accepted or
  running jobs are marked `failed` with conclusion `agent_revoked`.
- The queue empties: the platform lowers the desired count; the agent stops
  idle runners and keeps registrations for the next job.
- GitHub cancels or times out a job: the `completed` webhook sets the terminal
  state even if the agent already stopped its runner.

## Security

- The webhook secret is never logged. The signature check uses a constant-time
  comparison.
- Agent tokens and runner registration tokens are never rendered in HTML or
  logged.
- The platform stores only the agent token hash. Registration tokens are minted
  on demand and returned only to the authenticated agent.
- Every job, runner, ledger event and dashboard query is scoped by user id.

## Known gaps

- The platform cannot force GitHub to assign a specific job to a specific
  runner. It controls the amount of matching capacity; GitHub assigns the
  queued job.
