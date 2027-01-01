# nsgo-labic

Landing page for Labic CI runners: ephemeral GitHub Actions runners on public
clouds, private clouds, bare metal, and personal machines.

The page is one static file with inline CSS and JavaScript. There is no build
step and there are no npm dependencies. The tests use node's built-in test
runner and drive the local Chrome installation through the DevTools protocol.

## Platform control plane

The repository also hosts the control plane: a Go service that signs users in
with GitHub, keeps accounts in PostgreSQL, mirrors the repositories the user
selected when installing the GitHub App, and runs GitHub Actions jobs on
host agents.

One binary serves both editions. `LABIC_EDITION=community` allows any GitHub account. `LABIC_EDITION=official` admits the logins in `LABIC_SIGNUP_ALLOWLIST`, which it requires, and the people [admitted later](#who-may-sign-in). Everything else is configuration, so the open-source code is the same code the official deployment runs.

### Run locally

```bash
createdb labic      # or: docker compose -f deploy/docker-compose.yml up -d db
export LABIC_DATABASE_URL='postgres://localhost/labic?sslmode=disable'
export LABIC_SECRET_KEY="$(openssl rand -base64 32)"
export LABIC_GITHUB_CLIENT_ID=... LABIC_GITHUB_CLIENT_SECRET=... LABIC_GITHUB_APP_SLUG=...
export LABIC_GITHUB_WEBHOOK_SECRET=...   # enables workflow_job dispatch
make run            # http://localhost:8080
make test           # unit and handler tests; no network, no database
make test-db        # migration, store and process tests against LABIC_TEST_DATABASE_URL, whose user may create databases
```

### Workspace pages

The pages for self-hosted runners have a side bar of their own, whose foot has the menu of the account with the theme. On a server that also builds apps, that menu leads to them under **Runner service**. [`DESIGN.md`](DESIGN.md) describes how pages look and how to make one. The overview at `/dashboard` starts with what needs an action, and leads to a page for each part:

- `/agents` lists the enrolled machines with their state, labels, usage and group. New ones are enrolled here, and runners that GitHub did not remove are cleaned up here.
- `/runners` lists the runner slots that the agents reported and the on-demand machines of the last day, ten on a page with the failed and the live ones first, with a search and filters for state, source and repository.
- `/queue` has the pools with their pending jobs and runners, and the pending jobs from the oldest to the newest.
- `/jobs` lists the jobs by day, and above them the queued jobs that nothing here runs. A job has its log and the reports of its agent.
- `/groups` makes groups of agents and binds a pool to one of them.
- `/cloud` (shown when `LABIC_CLOUD_ENABLED=true`) connects Google Cloud accounts, starts machines in them, and lists your own machines seen in the last hour. See [`docs/gcp.md`](docs/gcp.md).
- `/events` is the audit log of the account.
- `/repositories` connects the GitHub App and pauses repositories. A paused one does not accept queued jobs or runner registration tokens. See [`docs/jobs.md`](docs/jobs.md).

### Run a host agent

**Enroll an agent** on the Agents page generates a single-use enrollment token and shows the install command for each platform. On Linux or macOS:

```bash
curl -fsSL https://<host>/install.sh | sh -s -- --url https://<host> \
  --token <enrollment-token> --labels <comma-separated-labels> --max-jobs 1
```

On Windows (PowerShell):

```powershell
irm https://<host>/install.ps1 -OutFile $env:TEMP\labic-install.ps1
& $env:TEMP\labic-install.ps1 -Url https://<host> -Token <enrollment-token> \
  -Labels <comma-separated-labels> -MaxJobs 1
```

Omit `--token` (or `-Token`) to be prompted for the token; input is not echoed.
The script downloads `labic-agent` from the control plane, verifies its
SHA-256, downloads and verifies the GitHub Actions runner, enrolls the host
once, starts a user service (launchd on macOS, systemd `--user` on Linux, a
logon task on Windows) and waits for the agent to connect. Re-running the
script reuses the state directory, so the same agent row comes back without a
token. `--monitor-only` skips the actions runner; `--runner-dir DIR` uses an
existing unpacked runner; `--no-service` starts the agent with `nohup`
(macOS/Linux) or a hidden process (Windows) for containers and tests.
`--help` lists every option.

The control plane serves the scripts and agent binaries when
`LABIC_AGENT_DIST_DIR` points at a distribution directory. Build all six
targets with `make agent-dist`, which writes them under `bin/dist/<target>/`:

```bash
make agent-dist
LABIC_AGENT_DIST_DIR="$PWD/bin/dist" bin/labic-server
```

Manual start on a host that already has the binary and an unpacked actions
runner:

```bash
labic-agent --url https://<host> --register-token <enrollment-token> \
  --state-dir ./agent-state --runner-dir ./actions-runner \
  --labels <comma-separated-labels> --max-jobs 1
```

`--labels` must cover the `runs-on` labels of your workflows. The platform adds
`self-hosted`, the operating system and the architecture from the reported host
profile. `--max-jobs` is the total number of runner slots on the host. With
`--max-jobs` above one, `--runner-dir` must contain one unpacked runner per slot
in numbered subdirectories, for example `1/` and `2/`. A slot binds to the first
repository and label set it serves; use more slots to serve more pools.

The agent reports its CPU architecture, CPU model, core count, memory size and
type, and disk type once. It then posts CPU, memory and disk samples every
minute and keeps a WebSocket stream open; a live stream marks the host online.
The state file holds the long-lived agent token, so a restart reuses the same
host row and runner slots.

No runner is created by hand. The platform counts pending jobs per repository
and label set and sends a capacity request to matching online agents. The agent
starts that many reusable runners; GitHub assigns the queued jobs to matching
runners. The Queue page shows `actual / desired` runners for each pool. When the
queue empties, the agent stops extra runners and keeps their registrations for
the next job.

The runner reports the result to GitHub itself. The agent reports runner
started/stopped events and the local job start/finish it reads from
`_diag/Runner_*.log`; the platform joins those events to the job by the
`runner_name` in the GitHub webhook. The platform does not choose which queued
job a runner takes; GitHub does that.

Omit `--runner-dir` to keep the host as a metrics-only monitoring agent. Revoking an agent closes its stream, stops its runners, and marks its open jobs failed.

See [`docs/jobs.md`](docs/jobs.md) for the webhook, label and ledger contract.

### Continuous integration

`.github/workflows/ci.yml` runs `make test`, `npm test` and
`./scripts/ci-test-db.sh` on GitHub-hosted `ubuntu-latest` for push to `main`,
pull requests and manual dispatch. It also runs `./scripts/ci-deploy.sh`, which validates the Kubernetes manifests and starts the server image. That hosted job is the current required
gate. The self-hosted macOS arm64 job (labels `self-hosted`, `macOS`, `ARM64`
and `labic-macos-arm64`) is kept as a fallback but is manual dispatch only
until a matching agent is registered; restore its push/PR trigger after the
real takeover in [`docs/live-ci.md`](docs/live-ci.md).

`npm test` needs headless Chrome (`CHROME_PATH=/usr/bin/google-chrome` on
Ubuntu). `scripts/ci-test-db.sh` finds the PostgreSQL tools (`initdb`,
`pg_ctl`, `createdb`) on PATH, or under `/usr/lib/postgresql/<ver>/bin` on
Ubuntu (the macOS workflow adds `/opt/homebrew/bin` and `/usr/local/bin` to
PATH), creates a temporary PostgreSQL
cluster, runs `make test-db` against it and removes the cluster on exit.
Register a matching macOS agent with `--labels labic-macos-arm64`; see
[`docs/live-ci.md`](docs/live-ci.md) for the real GitHub App and local host
setup checklist.

### Webhook

Add the webhook URL `<base-url>/api/v1/github/webhook` to the GitHub App,
subscribe to `workflow_job`, and set `LABIC_GITHUB_WEBHOOK_SECRET` to the same
secret. Repository permissions:

- Metadata: read
- Administration: read and write (runner registration tokens)
- Actions: read (`workflow_job` events)
- Contents: read (only for private app builds)
- Commit statuses: read and write (only to show build results on commits)

Builds on push also need the `push` event. Subscribe to `repository` too, so that renamed and deleted repositories change here. GitHub always sends the events about installations.

The webhook endpoint verifies `X-Hub-Signature-256` and rejects unsigned
requests. Without `LABIC_GITHUB_WEBHOOK_SECRET` the endpoint returns 503 and job
dispatch stays off.

### Connect a GCP project (disabled by default)

Cloud hosts are hidden until `LABIC_CLOUD_ENABLED=true`. Open **Cloud** in the
sidebar (`/cloud`) and paste a service account key with
`roles/compute.instanceAdmin.v1`; the key is encrypted at rest and used only to
validate and provision. A connected account offers **Update credentials**,
**Disconnect** and **Provision host**. Updating fields validates the new values;
an empty credentials field keeps the saved key. Provisioning creates an
instance that enrolls as a `source=cloud` agent and serves matching pools for
the account owner; revoking the agent deletes the instance. Disconnect is
refused while an open cloud host exists. The platform needs
`LABIC_AGENT_DIST_DIR` so the VM startup script can download the agent. See
[`docs/gcp.md`](docs/gcp.md) for the image contract and troubleshooting.

```text
LABIC_AGENT_BOOTSTRAP_URL=https://<host>/labic-agent   # optional artifact
LABIC_AGENT_BOOTSTRAP_SHA256=<64 hex characters>
```

### On-demand runners (disabled by default)

With `LABIC_RUNNERS_FILE`, each queued job that asks for a class of the file gets a Compute Engine machine of its own, which is deleted when the job ends. The operator pays for the machines and lists the GitHub accounts that may use them. See [`docs/on-demand-runners.md`](docs/on-demand-runners.md).

### Configuration

| Variable | Required | Default | Purpose |
|----------|----------|---------|---------|
| `LABIC_EDITION` | no | `community` | `community` or `official` |
| `LABIC_BRAND` | no | `Labic` | Name shown in the UI |
| `LABIC_LISTEN` | no | `:8080` | Listen address |
| `LABIC_METRICS_LISTEN` | no | - | Address for [Prometheus](docs/deploy.md#watch), such as `:9090`. Keep it off the internet |
| `LABIC_LOG_FORMAT` | no | - | `json` or `text` for [logs](docs/deploy.md#watch) that name the request and leave out secrets |
| `LABIC_BASE_URL` | no | `http://localhost:8080` | Public URL; `https` turns on secure cookies |
| `LABIC_TRUSTED_PROXIES` | no | - | Comma-separated networks whose `X-Forwarded-For` header names the client, such as `10.42.0.0/16` |
| `LABIC_DATABASE_URL` | yes | - | PostgreSQL connection string; direct, not through a transaction pooler |
| `LABIC_SECRET_KEY` | yes | - | 32 or more characters; signs state, encrypts GitHub tokens |
| `LABIC_SECRET_OLD_KEYS` | no | - | Earlier keys, separated by spaces, while you [replace the key](docs/runbook.md#replace-a-key) |
| `LABIC_SESSION_TTL` | no | `168h` | Session lifetime |
| `LABIC_GITHUB_APP_ID` | yes | - | GitHub App id, used to sign app JWTs |
| `LABIC_GITHUB_PRIVATE_KEY_FILE` | yes | - | Path to the App private key |
| `LABIC_GITHUB_CLIENT_ID` | yes | - | GitHub App client id |
| `LABIC_GITHUB_CLIENT_SECRET` | yes | - | GitHub App client secret |
| `LABIC_GITHUB_APP_SLUG` | yes | - | GitHub App slug for the install URL |
| `LABIC_GITHUB_WEBHOOK_SECRET` | for jobs | - | GitHub webhook secret; without it job dispatch is off |
| `LABIC_GITHUB_WEBHOOK_OLD_SECRETS` | no | - | Earlier webhook secrets, separated by spaces, which are still accepted while you [replace the secret](docs/runbook.md#replace-a-key) |
| `LABIC_SIGNUP_ALLOWLIST` | official | - | Comma-separated GitHub logins that may [sign in](#who-may-sign-in) |
| `LABIC_JOBS_ENABLED` | no | `true` | `false` leaves out GitHub Actions jobs: no pages for runners, jobs and agents, and no agent API. Needs `LABIC_BUILDS_ENABLED=true` |
| `LABIC_SUPPORT_EMAIL` | with a [product site](docs/builds.md#product-site) | - | Address that pages name to people without access, with stopped builds or with a failed build |
| `LABIC_LEGAL_DIR` | - | - | Directory with your `terms.md`, `privacy.md` and other legal pages in Markdown. `terms.ja.md` and `terms.zh-Hans.md` are translations of `terms.md`, which they can link to as `/legal/terms?lang=en`. The server shows them under `/legal/` and uses them instead of the two addresses below |
| `LABIC_TERMS_URL`, `LABIC_PRIVACY_URL` | with a [product site](docs/builds.md#product-site) | - | https addresses of your terms and privacy policy, shown in every footer |
| `LABIC_TERMS_VERSION` | with a [product site](docs/builds.md#product-site) | - | Version of both that people [accept](docs/builds.md#acceptance-of-the-terms), such as `2027-01-15`. Has no effect without builds |
| `LABIC_GITHUB_API_BASE_URL` | no | `https://api.github.com` | Override for tests |
| `LABIC_GITHUB_OAUTH_BASE_URL` | no | `https://github.com/login/oauth` | Override for tests |
| `LABIC_RUNNER_MAX_ACTIVE` | no | `20` | Open runners per user |
| `LABIC_AGENT_ENROLL_TTL` | no | `24h` | Host enrollment token lifetime |
| `LABIC_AGENT_ENROLL_PER_MINUTE` | no | `10` | Enrollment attempts per IP per minute |
| `LABIC_AGENT_METRICS_PER_MINUTE` | no | `4` | Metric samples per agent token per minute |
| `LABIC_AGENT_MAX_STREAMS` | no | `1000` | Concurrent host streams |
| `LABIC_AGENT_PING_INTERVAL` | no | `20s` | Host stream ping interval |
| `LABIC_AGENT_PONG_TIMEOUT` | no | `15s` | Host stream pong timeout, shorter than the ping interval |
| `LABIC_AGENT_DIST_DIR` | no | - | Directory with agent binaries served by `/install.sh` and `/labic-agent/...` |
| `LABIC_WEBHOOK_RETENTION` | no | `720h` | How long webhook delivery ids are kept for deduplication |
| `LABIC_JOB_STALE_AFTER` | no | `2h` | Mark jobs without a terminal webhook as failed `stale` after this window; jobs of on-demand machines are looked up on GitHub instead |
| `LABIC_CLOUD_HOST_TIMEOUT` | no | `10m` | Mark cloud hosts that have not enrolled after this window |
| `LABIC_AGENT_BOOTSTRAP_URL` | no | - | HTTPS URL of the agent binary for cloud VMs |
| `LABIC_AGENT_BOOTSTRAP_SHA256` | no | - | Digest checked by the startup script |
| `LABIC_CREDITS_PER_MINUTE_LINUX` | no | `1` | Platform rate |
| `LABIC_CREDITS_PER_MINUTE_WINDOWS` | no | `2` | Platform rate |
| `LABIC_CREDITS_PER_MINUTE_MACOS` | no | `6` | Platform rate |
| `LABIC_RUNNERS_FILE` | no | - | JSON file with the classes of on-demand machines and the accounts that may use them, see [`docs/on-demand-runners.md`](docs/on-demand-runners.md) |
| `LABIC_CLOUD_ENABLED` | no | `false` | Show GCP cloud accounts and provisioning |

### Who may sign in

With `LABIC_EDITION=official`, these GitHub accounts may sign in:

- The logins in `LABIC_SIGNUP_ALLOWLIST`.
- Accounts that an operator allowed.
- With `LABIC_BUILDS_ENABLED=true`, people with an open invitation to a [team workspace](docs/builds.md#workspaces), and its members while someone else is in it too.

```bash
labic-server allow --login <github-login> --note "<why>"
labic-server allow --login <github-login> --revoke
labic-server allow              # lists who was allowed or revoked
```

The rules hold for every request, so whoever loses access is signed out at once, in the browser and in apps and tools. A revocation outranks everything in the list above, in both editions. Another `allow` lifts it, and the person signs in again. The command asks GitHub for the account's id, so a login that someone else takes later gets no access. The other accounts see the address in `LABIC_SUPPORT_EMAIL`.

### Security model

- Sessions and the [API](docs/cloud-api.md) use random 256-bit tokens; only the SHA-256 hash is stored.
- GitHub access and refresh tokens are encrypted with AES-256-GCM before they reach the database and are never returned by an API. An access token that ends within five minutes is refreshed first. When GitHub refuses, the person authorizes the App again, and the answer must come from the same GitHub account.
- A person sees the repositories that GitHub lists for their own token, read at sign-in, after an installation and on **Refresh** on the Repositories page. Webhooks only remove and rename them.
- Every store query is scoped by user id, so installations, repositories and
  audit events cannot cross accounts.
- Cookies are `HttpOnly`, `SameSite=Lax`, and `Secure` when the base URL is
  HTTPS. OAuth state is signed and expires after ten minutes. POST forms check a
  double-submit CSRF token.
- Responses set a strict content security policy and no-referrer policy.

### Credits

Jobs that run on platform-sourced agents consume credits: wall-clock minutes
from start to finish, rounded up with a one minute minimum, at per-OS rates
(Linux 1, Windows 2, macOS 6 credits per minute by default). The platform only
asks platform agents for capacity when the repository owner can pay for one
minute. User-owned and cloud-sourced agents stay free.

Operators create platform agents and grant credits from the CLI:

```bash
labic-server platform-agent --login <github-login> --labels labic-linux-x64 --max-jobs 1
labic-server platform-agents
labic-server platform-agent-revoke --id <agent-id>
labic-server credit --login <github-login> --credits 600 --reason pilot
labic-server balance --login <github-login>
```

See [`docs/billing.md`](docs/billing.md) for the rules and ledger semantics.

### NSGo Cloud builds (disabled by default)

With `LABIC_BUILDS_ENABLED=true`, the console builds NSGo apps from connected
repositories, each on its own disposable machine, and offers the packages for
download. **Builds**, **Triggers** and **Signing** are its pages. Plans limit credits, builds, concurrency and access to
private repositories. [`docs/builds.md`](docs/builds.md) is the operator guide
and [`docs/nsgo-cloud.md`](docs/nsgo-cloud.md) the design: plans,
private build security and roadmap. [`docs/cloud-api.md`](docs/cloud-api.md) is
the API contract for apps and tools, and [`docs/phone-app.md`](docs/phone-app.md)
is about the iOS and Android app in [`app/`](app).

### Run in production

[`docs/deploy.md`](docs/deploy.md) deploys the control plane on Kubernetes from `deploy/k8s/base`, and [`docs/runbook.md`](docs/runbook.md) is for incidents. Two commands help on any platform:

```bash
labic-server check            # tries the database, GitHub App, bucket, build machines and Stripe
labic-server migrate --plan   # lists the migrations that the next start applies
```

The control plane migrates the database when it starts. Operator commands never do, and refuse a schema of another version. A second control plane on the same database waits until the first one stops.

### Move between organizations

`labic-server export --out dump.json` and `labic-server import --in dump.json`
move users, installations, repositories, agent inventory, agent groups, cloud
accounts and audit events to another deployment. Sessions, tokens, credentials
and job history are never exported. Agents arrive revoked and enroll again on
their hosts after the move. See [`docs/migrate-org.md`](docs/migrate-org.md) for the full cutover
checklist.

### Phase status

- Phase 1: sign-in, installation and repository authorization, audit trail.
- Phase 2: runner enrollment tokens, registration, lifecycle and the agent.
- Phase 3: self-hosted machine authorization and organization migration.
- Phase 4A: GCP project authorization and VM provisioning (BYOK, free).
- Phase 5A: credits for platform runners.
- Host model: agents are the only host; platform and GCP hosts enroll as agents.
- Phase 6A: host agent registry, live presence, groups and metrics.
- Phase 7A: host agent runner dispatch over the authenticated stream.
- Phase 8A: GitHub `workflow_job` jobs, label matching, reusable agent runners
  and the execution ledger.
- Phase 9A: queue-driven runner pools and capacity reconciliation.
- Completed follow-ups: runner log streaming (TASK-022), automatic runner
  unregistration (TASK-023), slot rebalancing across repositories (TASK-024),
  webhook delivery retention (TASK-025), stale job billing reconciliation
  (TASK-026), ignored job notices (TASK-027), GCP host health checks and
  configurable network (TASK-028), agent group scheduling targets (TASK-029),
  reusable runner lifecycle (TASK-030), macOS default label matching
  (TASK-031), credit reservation for in-flight platform jobs (TASK-035) and
  manual GCP cloud host stop/start (TASK-036).
- CI: self-hosted workflow (TASK-032), live CI setup runbook (TASK-033) and
  GitHub-hosted fallback job (TASK-037).

## Commands

```bash
npm run serve    # http://localhost:4173
npm test         # structural checks, then browser checks at 1440px and 390px
npm run shoot    # re-render preview-desktop.png, preview-mobile.png, og.png
npm run preview  # build the artifact preview fragment in preview/
```

Set `CHROME_PATH` if Chrome is not at the default macOS location.

The structural checks read `index.html` as text. The browser checks serve the
repository over a local HTTP server, open it in headless Chrome, and measure the
layout, the FAQ accordion, and the phone menu. Font downloads from Google are
allowed to fail; the page falls back to system fonts.

## Files

| Path | Purpose |
|------|---------|
| `index.html` | The page |
| `assets/favicon.svg` | Tab icon |
| `og.html`, `og.png` | Social preview source and rendered image |
| `preview-desktop.png`, `preview-mobile.png` | Rendered previews |
| `COPY.md` | Copy deck and claim ledger |
| `tests/site.test.mjs` | Structural checks |
| `tests/browser.test.mjs` | Layout and interaction checks |
| `tests/cdp.mjs` | Minimal DevTools protocol client used by the browser checks |
| `scripts/shoot.mjs` | Preview renderer |
| `scripts/build-preview.mjs` | Builds the artifact preview fragment |
| `docs/jobs.md` | Webhook, label matching and ledger contract |
| `docs/on-demand-runners.md` | Disposable machines for GitHub Actions jobs |
| `TASKS.md` | Task record |

## Accessibility

Contrast is measured with the WCAG relative luminance formula on the tokens in
`index.html`:

| Pair | Ratio |
|------|-------|
| `--fg` on `--bg` | 17.3:1 |
| `--fg-dim` on `--bg` | 9.7:1 |
| `--fg-dim` on `--surface` | 8.9:1 |
| `--fg-faint` on `--bg` | 6.0:1 |
| `--accent` on `--bg` | 7.4:1 |
| `--accent-ink` on `--accent` | 7.3:1 |

Every pair passes the 4.5:1 threshold for body text. The page has one `h1`,
headings step without gaps, each control has a visible focus ring, the FAQ uses
native `details` elements, and the phone menu is a button with `aria-expanded`.

## Deployment

The page needs a static host and nothing else. Serve `index.html`, `og.png` and
`assets/` from the same directory.

The repository publishes itself with GitHub Pages from the `main` branch root
and serves the custom domain in `CNAME`:

```text
https://labic.nsgo.dev/
```

The canonical URL, `og:url` and `og:image` point at that address.

## License

Apache License 2.0. See `LICENSE`.
