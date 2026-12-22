# Run NSGo Cloud builds

Operator guide for hosted NSGo app builds. The design, plans and security model
are in [`nsgo-cloud.md`](nsgo-cloud.md). Builds are off by default.

## Set up

1. Give the GitHub App the repository permission **Contents: read**, in addition
   to those in the README. Existing installations must accept the change.
2. Build the runner image:

   ```bash
   docker build -f deploy/build-runner.Dockerfile -t labic-build-runner .
   ```

3. Add these settings to a working control plane:

   ```bash
   export LABIC_BUILDS_ENABLED=true
   export LABIC_BUILD_SECRETS_KEY="$(openssl rand -base64 32)"
   export LABIC_BUILD_ARTIFACT_DIR=/var/lib/labic/packages
   export LABIC_BUILD_LAUNCHER=docker
   export LABIC_BUILD_DOCKER_IMAGE=labic-build-runner
   export LABIC_BUILD_DOCKER_NETWORK=host   # reaches a control plane on localhost
   ```

4. Put a workspace on a paid plan, because the free plan builds public
   repositories only:

   ```bash
   labic-server plan --login <github-login> --plan starter   # personal workspace
   labic-server plan --workspace <id> --plan team            # team workspace
   ```

5. Open **Builds**, choose the repository, ref and target, and start a build.

Keep `LABIC_BUILD_SECRETS_KEY` safe and backed up. Without it, stored signing
secrets cannot be read. Encrypt the disk that holds the package directory.

The Docker launcher is for demonstrations and CI: containers share the host's
kernel. Do not use it for builds from more than one customer.

## Settings

| Variable | Default | Purpose |
|----------|---------|---------|
| `LABIC_BUILDS_ENABLED` | `false` | Turns builds on |
| `LABIC_BUILD_SECRETS_KEY` | - | 32 or more characters, different from `LABIC_SECRET_KEY` |
| `LABIC_BUILD_ARTIFACT_DIR` | - | Directory for packages |
| `LABIC_BUILD_RUNNER_URL` | `LABIC_BASE_URL` | Control plane address that runners use |
| `LABIC_BUILD_MAX_RUNNERS` | `10` | Machines at one time across all accounts |
| `LABIC_BUILD_LAUNCHER` | - | `docker`, `gcp`, or `hosts` when only [build hosts](build-hosts.md) run builds |
| `LABIC_BUILD_DOCKER_IMAGE` | - | Runner image |
| `LABIC_BUILD_DOCKER_NETWORK` | - | Docker network |
| `LABIC_BUILD_GCP_CREDENTIALS_FILE` | - | Service account key that creates instances |
| `LABIC_BUILD_GCP_PROJECT`, `LABIC_BUILD_GCP_ZONE` | - | Where instances run |
| `LABIC_BUILD_GCP_IMAGE` | - | `projects/<project>/global/images/<name>` |
| `LABIC_BUILD_GCP_MACHINE_TYPE` | `e2-standard-4` | Machine type |
| `LABIC_BUILD_GCP_NETWORK`, `LABIC_BUILD_GCP_SUBNET` | default network | Network |

`LABIC_CREDITS_PER_MINUTE_LINUX` and `LABIC_CREDITS_PER_MINUTE_MACOS` set the
rates of a build minute.

## GCP launcher

Each build gets an instance with no service account, deleted when the build ends
and by Compute Engine itself 15 minutes after the build's limit. The image needs
what `deploy/build-runner.Dockerfile` installs, with the runner at
`/usr/local/bin/labic-build-runner` and a `builder` user.

The launcher has unit tests only. It has not run against a real project, and no
image is published. Use a dedicated project, and a network that blocks inbound
traffic and access to other internal hosts.

## Plans through Stripe (test mode only)

Without Stripe, an operator sets plans with `labic-server plan`. To try the
purchase flow, create a Stripe sandbox with two products, Starter and Team, each
with one monthly price, turn on the customer portal, and set:

| Variable | Purpose |
|----------|---------|
| `LABIC_STRIPE_KEY` | Restricted test key (`rk_test_`) that can write customers, Checkout sessions and portal sessions and read subscriptions |
| `LABIC_STRIPE_WEBHOOK_SECRET` | Signing secret of the webhook endpoint |
| `LABIC_STRIPE_PRICE_STARTER`, `LABIC_STRIPE_PRICE_TEAM` | Price ids |

Send `checkout.session.completed`, `checkout.session.async_payment_succeeded` and
`customer.subscription.*` events to `<base-url>/api/v1/stripe/webhook`. An event
only tells the control plane which customer changed. It then reads the current
subscriptions from Stripe, so repeated or late events cannot set a wrong plan.

Live keys and live events are refused. Tax, refunds, disputes and invoices are
not handled yet, and must be before launch. The flow has been tested against a
stand-in for the Stripe API, not a real sandbox.

## Workspaces

The **Workspace** page creates team workspaces, invites members by GitHub user
name, sets roles and shows the audit log, which admins can export as CSV. Roles
are described in [`nsgo-cloud.md`](nsgo-cloud.md#workspaces-and-roles).

The database migration that adds workspaces moves builds and plans to each user's
personal workspace. It deletes signing secrets saved before it, because their
encryption is tied to the old owner; enter them again.

## Signing secrets

A secret belongs to one repository in one workspace and is one of:

- a **variable** that starts with `NSGO_`, such as `NSGO_CERTIFICATE_PASSWORD`
- a **file**, given as base64 and written to its path in the repository before
  the build, such as `assets/codesign.pfx` for `sign.certificate` in `nsgo.yaml`

## Limits

- Linux machines build `linux_x64`, `linux_arm64`, `windows_x64`,
  `windows_arm64`, `android_arm64` and `web`.
- macOS [build hosts](build-hosts.md) build `macos_universal`, `macos_arm64`,
  `macos_x64`, `ios`, `tvos` and `watchos`. These targets are offered once a
  macOS host is registered.
- **Package for: App store** runs `nsgo build -channel store`. Web has no store
  package.
- A build that finds no free machine within 6 hours ends without a charge.
- Private Go modules and Git submodules are not fetched.
- A build may upload 50 files of up to 1 GiB each.
- The newest 20,000 log lines are kept.
- Plans follow calendar months in UTC.

## Test

`scripts/ci-e2e.sh OUTPUT_DIR` creates an NSGo app, serves it from a stand-in for
a private GitHub repository, builds it for Linux, Windows and Android in disposable
containers, and downloads and checks the packages. CI runs it as `build-e2e` and
keeps the packages and build pages as an artifact.
