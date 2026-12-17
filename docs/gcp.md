# Connecting a GCP project

Labic can create a GCP host from a connected project. The host enrolls as an
agent with `source=cloud`, appears in the Agents card and serves matching
pools for the account owner; it is free. Revoking the agent deletes the
instance.

## What the Google Cloud project needs

1. **Compute Engine API enabled.**
2. **A service account** whose key is pasted into the dashboard. The account
   needs `roles/compute.instanceAdmin.v1`. It also needs read access to the
   image project if the image lives elsewhere (`roles/compute.viewer`).
3. **A network.** Instances join `global/networks/default` and receive an
   external address by default. When connecting an account you may enter an
   optional network (name or `projects/<p>/global/networks/<n>` path) and
   subnet (name or `regions/<r>/subnetworks/<s>` path); bare names are turned
   into those paths.
4. **An image** that can run the platform installer and already has an unpacked
   actions runner at `/opt/actions-runner`.

## Image contract

The instance receives these metadata keys:

| Key | Value |
|-----|-------|
| `labic-url` | Control plane base URL |
| `labic-enroll-token` | Single-use enrollment token for this host |
| `labic-labels` | Comma separated labels requested at provisioning |
| `labic-max-jobs` | Concurrent runner slots |
| `startup-script` | Runs `curl -fsSL <base>/install.sh \| sh -s -- --url <base> --token <enroll-token> --labels <labels> --max-jobs <n> --runner-dir /opt/actions-runner` |

The installer downloads the agent binary from the control plane, so the
platform needs `LABIC_AGENT_DIST_DIR` pointing at the output of
`make agent-dist`. On the VM the installer runs as root and installs a system
systemd unit.

## Flow

1. Sidebar **Cloud** opens `/cloud` (`Cloud credentials`). The provider cards
   list Google Cloud and the providers that have no adapter yet; those cards
   are read-only and show `Not available yet`.
2. **Connect** on Google Cloud opens the form: name, project, zone, machine
   type, image, the service account JSON and optional network/subnet. Labic
   validates the machine type and image with read-only calls before saving
   anything.
3. The key is encrypted with `LABIC_SECRET_KEY` and never returned. The
   connected card shows a `Connected` badge and each account.
4. **Update credentials** opens the form with the non-secret fields filled in.
   The credentials field is empty; leave it empty to keep the saved key, or
   paste a new key to replace it. Labic validates the new values before saving
   and audits `cloud_account_updated`.
5. Under **Provision host** choose labels and max jobs. Labic creates a
   placeholder cloud agent, an enrollment token and the instance. The instance
   appears in the Agents card as `cloud` and switches to its reported hardware
   after enrollment.
6. Revoking the agent invalidates the token, marks its open jobs failed and
   deletes the instance. If deletion fails the Agents card shows **Retry
   cleanup** and the failure is audited as `cloud_cleanup_failed`.
7. **Disconnect** is refused while open cloud agents exist. Once the account is
   revoked its key is deleted, so delete remaining instances with
   `gcloud compute instances delete`.
8. The **On-prem runners** card lists user-enrolled agents seen in the last
   hour. Stopped and older hosts are not listed.

Updating the project or zone of an account affects later provisioning only;
existing instances keep their recorded account and instance name.


## Stop and start

The Agents card shows **Stop** and **Start** for cloud hosts. **Stop** stops the
Compute Engine instance; the agent stream is closed and the agent appears
offline. **Start** starts the instance again; when it boots, the installed
platform service starts and the agent reconnects to the control plane. The
existing `roles/compute.instanceAdmin.v1` role includes both calls. Each
successful action is audited as `cloud_host_stopped` or `cloud_host_started`.
Stopping keeps the instance and its disk; only revoking the cloud agent deletes
the instance.

## Health check

The maintenance loop checks cloud hosts that are still waiting for their first
enrollment after `LABIC_CLOUD_HOST_TIMEOUT` (default `10m`). It asks Compute
Engine for the instance status and records a `provision_error` on the agent:
an instance that is not `RUNNING` reports its state, and a running instance
whose agent has not enrolled points at the startup script,
`/opt/actions-runner` and `LABIC_AGENT_DIST_DIR`. The failure is audited as
`cloud_host_unhealthy` and shown on the Agents card with a link to this
document. A host is checked once; enrollment clears the error.

## Costs and limits

Each runner machine is billed by Google Cloud while it runs (and its disk may
still incur charges while stopped). Labic does not stop idle instances
automatically; use **Stop** on the Agents card to pause a host, and revoke a
cloud agent to delete it.

## Troubleshooting

| Symptom | Cause |
|---------|-------|
| Connect fails with 502 | Service account lacks permission, or Compute API is disabled |
| Connect rejects the image | Use `projects/<project>/global/images/<name>` or `/family/<family>` |
| Host stays `waiting for first report` | Image has no startup-script support, no `/opt/actions-runner`, or the platform has no agent distribution directory |
| Revoke reports cleanup failure | Service account lost permission; restore it and use Retry cleanup |
