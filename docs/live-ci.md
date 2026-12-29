# Run nsgo-labic CI on a local Labic agent

This runbook connects a real GitHub App and one local macOS host to Labic.
The result is the repository CI workflow running on a self-hosted runner that
the Labic control plane manages.

## 1. Prepare the control plane

The control plane must be reachable from GitHub over HTTPS. GitHub sends the
webhook to `https://<host>/api/v1/github/webhook`, and the GitHub App uses the
same host for the OAuth callback and setup URL. Use a deployed host or a tunnel
to the local server. Set `LABIC_BASE_URL` to the public HTTPS origin so session
cookies are secure.

Create a GitHub App in the organization:

- Homepage URL: `https://<host>/`
- Callback URL: `https://<host>/auth/callback`
- Setup URL: `https://<host>/setup` with "Redirect on update"
- Webhook URL: `https://<host>/api/v1/github/webhook`
- Webhook secret: generate a random value and keep it outside the repository
- Subscribe to `workflow_job` and `repository`
- Repository permissions: Metadata read, Administration read and write,
  Actions read

Save the App ID, client id, client secret, slug and private key. Install the App
on the organization and allow access to the repository.

Start the server with those values in an untracked environment file:

```text
LABIC_DATABASE_URL=postgres://<user>:<password>@<db-host>/<db>?sslmode=require
LABIC_SECRET_KEY=<random 32+ characters>
LABIC_BASE_URL=https://<host>
LABIC_GITHUB_APP_ID=<app id>
LABIC_GITHUB_PRIVATE_KEY_FILE=<path to the App private key>
LABIC_GITHUB_CLIENT_ID=<client id>
LABIC_GITHUB_CLIENT_SECRET=<client secret>
LABIC_GITHUB_APP_SLUG=<app slug>
LABIC_GITHUB_WEBHOOK_SECRET=<webhook secret>
LABIC_AGENT_DIST_DIR=<directory with bin/dist targets>
```

Build the agent binaries with `make agent-dist` and start the server. The server
applies database migrations on start. Sign in with GitHub, open the dashboard
and connect the repository. The repository must appear in the account before
its `workflow_job` events create jobs.

## 2. Enroll the local host

The host needs the tools that the CI workflow runs:

- Go 1.27 or newer
- Node.js and headless Chrome
- PostgreSQL tools: `initdb`, `pg_ctl` and `createdb`

The host also needs outbound access to GitHub and to the control plane. Generate
an enrollment token in the dashboard, then run the installer on the host:

```bash
curl -fsSL https://<host>/install.sh | sh -s -- --url https://<host> \
  --token <enrollment-token> --labels labic-macos-arm64 --max-jobs 1
```

The script downloads `labic-agent` and actions runner 2.339.0, verifies both
checksums, enrolls the host once and starts a launchd user service on macOS.
The token is single-use; the installer does not store it after enrollment.

For a manual start with an existing unpacked actions runner:

```bash
bin/labic-agent --url https://<host> --register-token <enrollment-token> \
  --state-dir ./agent-state --runner-dir ./actions-runner \
  --labels labic-macos-arm64 --max-jobs 1
```

The agent adds `self-hosted`, `darwin` (matching `macOS`) and `arm64` to its
matching labels. The runner registration uses the custom label
`labic-macos-arm64`; GitHub also gives the runner its standard `macOS` and
`ARM64` labels.

## 3. Verify the takeover

1. The dashboard Agents view shows the host online with label
   `labic-macos-arm64` and state `ready`.
2. Push a branch or open a pull request. GitHub sends `workflow_job` with
   status `queued` and labels including `self-hosted` and `labic-macos-arm64`.
3. The Queue view shows the pending count and a desired runner. The dashboard
   Jobs view moves the job from `pending` to `running`.
4. The local host configures one runner, the workflow runs `make test`,
   `npm test` and `./scripts/ci-test-db.sh`, and the job completes.
5. The job page shows the terminal conclusion, the ledger and the runner log
   tail.
6. Trigger a second run. The same slot restarts the existing runner
   registration without running `config.sh` again.
7. Revoke a test agent and confirm its runner appears in Runner cleanup if the
   GitHub delete fails, and disappears after a successful retry.

## Troubleshooting

- **No capacity request:** check that the webhook secret matches GitHub, the
  App has access to the repository, the repository is connected in the
  dashboard, and the workflow `runs-on` contains `self-hosted` plus a label the
  host serves.
- **Runner configure fails:** check the host can reach `github.com` and the
  control plane, the App has Administration read and write, and the host date
  is correct.
- **Workflow cannot find tools:** check the runner service PATH. The workflow
  adds `/opt/homebrew/bin` and `/usr/local/bin`, but the tools must exist there
  or on the system PATH.
- **Job stays pending:** check the host stream is online and `--runner-dir`
  contains `config.sh` and `run.sh`. A monitoring-only agent never accepts
  capacity requests.
- **Logs do not appear:** the agent reads `_diag/Runner_*.log` under the runner
  directory. Check the job page and the agent log for retry warnings.
