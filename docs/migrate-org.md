# Moving a deployment between GitHub organizations

A deployment is portable because every GitHub reference is stored as a numeric
id: user ids, installation ids and repository ids survive a change of GitHub
organization. Only the GitHub App identity and the hostname change.

Example: a pilot runs under `fdaio` and later moves to `nsgo-dev`.

## What moves

| Data | Moved | Notes |
|------|-------|-------|
| Users | yes | Keyed by GitHub user id |
| Installations | yes | Keyed by installation id |
| Repositories | yes | Keyed by repository id; refreshed on the next Setup |
| Machine inventory | yes, as history | Machines must be authorized again |
| Audit events | yes | Deduplicated on import |
| Sessions | no | Everyone signs in again |
| Runner and machine tokens | no | Stored as hashes only |
| GitHub access tokens | no | Encrypted per deployment; never exported |
| GitHub App private key | no | Belongs to the App, not the data |

## Steps

1. **Create a GitHub App in the target organization.** Use the new deployment
   hostname for the callback URL (`/auth/callback`), the setup URL
   (`/setup`, with "Redirect on update"), and the webhook URL
   (`/api/v1/github/webhook`). Subscribe to `workflow_job`. Repository
   permissions: Metadata read, Administration read and write, and Actions read.
   Save the private key and set the webhook secret.
2. **Export the old deployment.**

   ```bash
   LABIC_DATABASE_URL=... labic-server export --out dump.json
   ```

   The file contains user logins, ids and audit history. Move it over a secure
   channel and delete it after the import.
3. **Deploy the new control plane** with the new App settings:

   ```text
   LABIC_GITHUB_APP_ID      = <new app id>
   LABIC_GITHUB_APP_SLUG    = <new app slug>
   LABIC_GITHUB_CLIENT_ID   = <new client id>
   LABIC_GITHUB_CLIENT_SECRET = <new client secret>
   LABIC_GITHUB_PRIVATE_KEY_FILE = <new private key path>
   LABIC_GITHUB_WEBHOOK_SECRET   = <new webhook secret>
   LABIC_BASE_URL           = https://<new host>
   LABIC_DATABASE_URL       = <new database>
   ```

   The server applies migrations on start.
4. **Import the data.**

   ```bash
   LABIC_DATABASE_URL=... labic-server import --in dump.json
   ```

   Import is idempotent. Machines arrive revoked and must be authorized again.
5. **Sign in again** and open the dashboard. Run "Connect repositories" to
   create the installation for the new organization; only those repositories
   appear afterwards.
6. **Authorize machines again** and restart their agents with the new machine
   tokens.
7. **Cut over DNS** when the checks below pass.

## Checks after the move

- `labic-server export --out check.json` reports the same user, installation and
  repository counts as the source dump.
- An old session cookie returns 401 or redirects to `/login`.
- The dashboard lists only repositories from the new organization.
- A runner can be created and claimed end to end.

## Rollback

Keep the old deployment running until the checks pass. The export is a snapshot;
to roll back, point DNS at the old deployment. Do not import into the old
deployment after cutover, or new audit events will be lost.
