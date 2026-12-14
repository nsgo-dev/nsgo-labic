# Host agent runner dispatch

A host agent with `--runner-dir` accepts GitHub Actions runner jobs from the
control plane over its authenticated WebSocket stream. The agent keeps the same
state file and reuses its enrolled identity across restarts.

## Start an agent

1. Dashboard → **Generate enrollment token**, then copy the token once.
2. On the host, unpack an actions runner into a directory and start the agent:

   ```bash
   labic-agent --url https://<host> --register-token <enrollment-token> \
     --state-dir ./agent-state --runner-dir ./actions-runner
   ```

3. Create a runner from the dashboard and choose the enrolled agent as the
   target. The agent appears online while its stream is connected.

Omit `--runner-dir` to run a monitoring-only agent. It reports metrics and
rejects runner assignments.

## Stream messages

All messages are JSON envelopes with version `1`, a `type`, an optional `id`
and a `payload`.

| Direction | Type | Payload |
|-----------|------|---------|
| server → agent | `runner.assign` | `runner_id`, `agent_token`, `registration_token`, `repository`, `repository_url`, `label`, `expires_at` |
| agent → server | `runner.accepted` | `runner_id` |
| agent → server | `runner.rejected` | `runner_id`, `reason` |
| server → agent | `server.disconnect` | `reason` |
| both | `ping` / `pong` | optional message id |

After `runner.accepted`, the agent configures the actions runner with the
registration token and reports lifecycle changes to
`POST /api/v1/runners/{id}/heartbeat` using the runner agent token:

1. `running` after configuration succeeds.
2. `completed` when the job exits zero.
3. `failed` when configuration or the job fails.

Configuration failure skips the job and reports `failed`. A failed job does not
stop the agent; it waits for the next assignment.

## Scheduling

- A runner created for an agent waits as `pending` while the agent is offline or
  busy.
- The platform dispatches at most one active runner per agent.
- After a runner reaches `completed` or `failed`, the next pending runner for
  that agent is dispatched.
- If the agent rejects a runner, disconnects before acknowledging, or does not
  acknowledge before the assignment timeout, the runner returns to `pending` so
  a later connection can receive it.
- Revoking the agent closes the stream and revokes its pending, enrolled and
  running runners. The agent cancels its local job and exits.

## Security

- The stream authenticates with the long-lived agent token; the registry stores
  only its SHA-256 hash.
- Registration tokens and runner agent tokens are delivered to the agent only
  over the authenticated stream and are never logged or rendered in HTML.
- The database stores only the runner agent token hash.
- Runner targets are scoped to the signed-in user; another user's agent cannot
  be selected.
