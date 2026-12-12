# Connecting a GCP project

Labic can create one runner machine per request in a Google Cloud project the
user authorized. The control plane creates the instance, the instance enrolls
as a machine, and revoking the machine deletes the instance.

## What the Google Cloud project needs

1. **Compute Engine API enabled.**
2. **A service account** whose key is pasted into the dashboard. The account
   needs `roles/compute.instanceAdmin.v1`. It also needs read access to the
   image project if the image lives elsewhere (`roles/compute.viewer`).
3. **A network.** Instances join `global/networks/default` and receive an
   external address. Change the client if your project uses a different
   network.
4. **An image** containing either the agent and an actions runner, or a way to
   install them (see below).

## Image contract

The instance receives these metadata keys:

| Key | Value |
|-----|-------|
| `labic-url` | Control plane base URL |
| `labic-machine-token` | Machine token for this instance |
| `labic-labels` | Runner label requested at creation |
| `startup-script` | Present only when the bootstrap URL is configured |

Choose one of two image shapes:

- **Pre-baked image.** The VM has `/opt/labic/labic-agent` and an unpacked
  actions runner in `/opt/actions-runner`. Its entrypoint reads the metadata and
  runs
  `labic-agent --url <labic-url> --machine-token <labic-machine-token> --runner-dir /opt/actions-runner`.
- **Bootstrap image.** Set `LABIC_AGENT_BOOTSTRAP_URL` (an HTTPS URL for the
  agent binary) and `LABIC_AGENT_BOOTSTRAP_SHA256`. The startup script downloads
  the binary, verifies the digest, and starts it. The image still needs an
  unpacked actions runner at `/opt/actions-runner`.

Instances without a working agent stay in `authorized` until the user revokes
them; they still cost money.

## Configuration

| Variable | Required | Purpose |
|----------|----------|---------|
| `LABIC_AGENT_BOOTSTRAP_URL` | no | HTTPS URL of the agent binary |
| `LABIC_AGENT_BOOTSTRAP_SHA256` | with the URL | 64 character hex digest |
| `LABIC_GCP_ENDPOINT` | no | Override the Compute API base, used by tests |
| `LABIC_GCP_TOKEN_URL` | no | Override the OAuth token endpoint, used by tests |

## Flow

1. Dashboard → **Connect GCP**: name, project, zone, machine type, image, and
   the service account JSON. Labic validates the machine type and image with
   read-only calls before saving anything.
2. The key is encrypted with `LABIC_SECRET_KEY` and never returned.
3. When creating a runner, choose the GCP account as the target. Labic creates a
   machine record, starts the instance with the machine token in metadata, and
   records the instance name.
4. Revoking the machine invalidates the token, then deletes the instance. If
   deletion fails the machine shows **Retry cleanup** and the failure is
   audited.

## Order of revocation

Revoke the machines before the cloud account. Once the account is revoked its
key is deleted, so Labic can no longer delete instances that still exist; those
must be removed with `gcloud compute instances delete` by the project owner.

## Costs and limits

Each runner machine is billed by Google Cloud until it is deleted. Labic does
not stop or resize idle instances. The per-user open runner limit
(`LABIC_RUNNER_MAX_ACTIVE`) applies to cloud machines as well.

## Troubleshooting

| Symptom | Cause |
|---------|-------|
| Connect fails with 502 | Service account lacks permission, or Compute API is disabled |
| Connect rejects the image | Use `projects/<project>/global/images/<name>` or `/family/<family>` |
| Instance runs but never enrolls | Image has no agent, or bootstrap URL/digest is wrong |
| Revoke reports cleanup failure | Service account lost permission; restore it and use Retry cleanup |
