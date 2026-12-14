# Agents

An agent is the process that runs on a machine authorized in the dashboard. It
keeps one WebSocket open to the control plane, reports its inventory once, and
reports usage every minute. The dashboard shows the fleet on the Agents card.

## What the agent reports

Once at startup:

| Field | JSON key | Notes |
|-------|----------|-------|
| Operating system | `os` | `linux`, `darwin` or `windows` |
| Architecture | `arch` | Go architecture name, for example `amd64` |
| CPU model | `cpu_model` | Empty when the host cannot report it |
| Threads | `cpu_threads` | Logical processors |
| Memory total | `mem_bytes` | Bytes |
| Memory type | `mem_type` | Best effort, for example `ddr4` |
| Disk total | `disk_bytes` | Bytes on the agent's mount, `/` by default |
| Disk type | `disk_type` | Best effort, `ssd` or `hdd` |
| Agent version | `agent_version` | Build version |

Every telemetry interval, 60 seconds by default:

| Field | JSON key |
|-------|----------|
| CPU busy | `cpu_percent` (0 to 100) |
| Memory used | `mem_used_bytes` |
| Disk used | `disk_used_bytes` |

Media type detection is best effort. On Linux the memory type needs
`dmidecode` and root; elsewhere it is usually empty. Pass `--mem-type` and
`--disk-type` to set the values explicitly:

```bash
bin/labic-agent --url http://localhost:8080 --machine-token <token> \
  --runner-dir ~/actions-runner --telemetry 60s --mem-type ddr5 --disk-type ssd
```

## Endpoints

All three use the machine token from the dashboard as `Authorization: Bearer`.
Bodies are JSON and are limited to 8 KiB.

| Method | Path | Purpose |
|--------|------|---------|
| `GET` | `/api/v1/machines/stream` | Upgrade to the long-lived WebSocket |
| `POST` | `/api/v1/machines/specs` | Send the inventory once |
| `POST` | `/api/v1/machines/telemetry` | Send one usage snapshot |

The stream sends `{"type":"ready"}` after the upgrade, `{"type":"job"}` when a
runner is queued for the machine, and a WebSocket ping every 20 seconds. A
client that misses a pong for 60 seconds is disconnected. The agent reconnects
with jittered exponential backoff and keeps its 15 second claim loop as a
fallback.

## Labels

The control plane derives labels from the reported inventory. They are not
stored, so they cannot drift from the report.

| Source | Label |
|--------|-------|
| `darwin` | `macos`, otherwise the reported OS |
| `amd64` or `386` | `x86` |
| `arm64` or `arm` | `arm` |
| Memory | `4g`, `8g`, `16g`, `32g`, `64g` or `128g` |

The memory label is the largest bucket the machine satisfies. A machine with
12 GiB is labeled `8g`, so a `16g` label always means at least 16 GiB. Machines
below 4 GiB get no memory label.

## Groups

A group is a named collection of one account's machines. An agent belongs to at
most one group. Groups are preparation for label-aware scheduling; the current
release only stores and shows them.

## Protection

The agent API is reachable without a session, so every endpoint is bounded.

| Setting | Default | Effect |
|---------|---------|--------|
| `LABIC_WS_MAX_CONNECTIONS` | `2000` | Concurrent streams in one process |
| `LABIC_WS_MAX_PER_MACHINE` | `2` | Streams per machine, all connections |
| `LABIC_WS_MAX_PER_IP` | `20` | Streams per client address |
| `LABIC_AUTH_FAILURES_PER_MINUTE` | `10` | Failed tokens per address per minute |
| `LABIC_AUTH_FAILURES_GLOBAL_PER_MINUTE` | `1000` | Failed tokens across the process |
| `LABIC_TELEMETRY_MIN_INTERVAL` | `5s` | Minimum gap between reports from one machine |
| `LABIC_AGENT_MAX_BODY_BYTES` | `8192` | POST body limit |
| `LABIC_TRUST_FORWARDED_FOR` | `false` | Use `X-Forwarded-For` for limits |

Details:

- Authentication runs before the WebSocket upgrade, so a failed token never
  takes a connection slot.
- A failed token charges the per-address and global budgets. Exceeding either
  returns `429` before the database is queried.
- Bodies above the limit return `413`; invalid values return `400`.
- The rate limiter keeps at most 10000 keys and drops expired entries first.
- Every stream goroutine has a fixed send buffer and recovers from panics; a
  slow or malformed peer only loses its own connection.

Behind a reverse proxy, forward the `Upgrade` and `Connection` headers or the
stream fails while POST endpoints keep working. Set
`LABIC_TRUST_FORWARDED_FOR=true` only when the proxy overwrites that header.
Online state, job notifications and limits live in one process; a multi-replica
deployment needs shared state, which this release does not provide.

Machines created by `labic-server platform-machine` are operator-owned and stay
outside tenant dashboards, so they do not appear on the Agents card.

## Local check

```bash
go build -o bin/labic-server ./cmd/server
go build -o bin/labic-agent ./cmd/agent

LABIC_DATABASE_URL='postgres://localhost/labic?sslmode=disable' \
LABIC_SECRET_KEY="$(openssl rand -base64 32)" \
./bin/labic-server

./bin/labic-agent --url http://localhost:8080 --machine-token <token> \
  --runner-dir /tmp/labic-runner
```

The dashboard shows the agent as online when the stream opens and fills the
usage columns after the first telemetry interval.
