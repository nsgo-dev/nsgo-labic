# NSGo Cloud design

NSGo Cloud builds, signs and packages NSGo apps from private GitHub
repositories. The NSGo framework stays free under Apache-2.0; the hosted build
capacity, signing and support are the paid product.

Status: in development. Nothing here is on sale, and prices are proposals until
launch.

## Product scope

A user connects a repository, picks a ref and one or more targets, and downloads the
packages that `nsgo build` produces. They do not write a workflow, keep a build
host, or put signing material in their CI.

| In scope | Not in scope |
|----------|--------------|
| Builds of NSGo apps from GitHub repositories | General CI: arbitrary workflows, test matrices |
| Signing with the customer's own certificates | Holding or issuing certificates for customers |
| Package downloads with checksums | A paid update or distribution service on its own |
| Usage metering, plan limits, audit trail | Source hosting |

Distribution is bundled into plans later instead of being sold separately:
CrabNebula Cloud made that service free in 2026.

**Paid builds are private.** The free plan builds public repositories only and
exists to introduce the product. Private repositories need a paid plan.

## Plans

A **credit** is one Linux build minute. Windows and macOS build hosts use the
rates Labic already has: 2 and 6 credits per minute. NSGo packages Windows apps
on a Linux host, so a Windows package normally costs the Linux rate.

| | Free | Starter | Team | Enterprise |
|---|---|---|---|---|
| Price | $0 | $19/month | $149/month | from $12,000/year |
| Repositories | public | public and private | public and private | public and private |
| Included credits per month | 100 | 600 | 4,000 | by contract |
| macOS minutes that buys | not offered | 100 | 666 | by contract |
| Builds per month | 15 | 150 | 1,000 | no fixed limit |
| Members of a team workspace | personal only | 5 | 25 | no fixed limit |
| Concurrent builds | 1 | 2 | 5 | 20, adjustable |
| Longest build | 15 min | 30 min | 60 min | 120 min |
| Signing secrets | no | yes | yes | yes |
| Packages per build | 1 GiB | 5 GiB | 5 GiB | 5 GiB |
| Packages stored at one time | 2 GiB | 25 GiB | 250 GiB | 1,024 GiB |
| Package downloads per month | 5 GiB | 50 GiB | 400 GiB | 2,048 GiB |
| Full-speed egress per build machine | 2 GiB | 10 GiB | 10 GiB | 10 GiB |
| Package and log retention | 7 days | 30 days | 90 days | 365 days |
| Runners | shared pool | shared pool | shared pool | self-hosted option |

`internal/plans` holds these numbers, and the pages and `labic-server check` use them from there. A test compares this table with it. Storage, downloads and egress are first values from the cost model below, not from measurements.

Credits reset on the first day of each UTC month and do not roll over. When they run out, new builds are refused; there is no surprise bill. Starter and Team can buy prepaid credits at **$15 for 1,000** ($0.09 per macOS minute). They are used after the plan's credits, do not expire, and lift the monthly number of builds while some are left. Without a paid plan they wait: a team cannot build at all, and a personal workspace can use them only for what the free plan builds. The Billing page and Checkout say so before the payment.

For comparison: Expo EAS charges $19 and $199 per month plus usage, and
Codemagic charges $0.095 per macOS minute and $0.045 per Linux or Windows
minute.

### Cost model

Figures are in US dollars. *Published* prices were read in December 2026;
*assumed* values must be replaced with invoices before launch.

| Input | Value | Kind |
|-------|-------|------|
| GCP `e2-standard-4`, us-central1, on demand | $0.134/hour, $0.0022/min | third-party price list |
| GCP internet egress, premium tier | $0.12/GiB | published |
| Package storage | $0.02/GiB a month | assumed: a standard bucket; the store is not chosen yet |
| Build of a small app on that machine | $0.005 in total, for 127 seconds of machine time | measured: 6 builds in December 2026, list prices, without egress |
| Fully loaded Linux minute | $0.005 | assumed: VM price doubled for boot, teardown, disk and package egress, then rounded up |
| macOS host | $1.00/hour | assumed; no provider quote yet |
| macOS host utilisation | 25% | assumed; macOS hosts are leased for at least 24 hours |
| Fully loaded macOS minute | $0.067, $0.011 per credit | derived |
| Stripe card fee and Billing | 2.9% + $0.30, and 0.7% | published; domestic US cards |

Margins if a customer uses **every** included credit:

| Plan | All Linux: cost | Gross margin | All macOS: cost | Gross margin |
|------|-----------------|--------------|-----------------|--------------|
| Free | $0.50 | cost of acquisition | not offered | - |
| Starter, $19 | $3.00 + $0.98 fees | 79% | $6.67 + $0.98 fees | 60% |
| Team, $149 | $20.00 + $5.66 fees | 83% | $44.40 + $5.66 fees | 66% |
| Prepaid, per credit | $0.005 | 67% before fees | $0.011 | 26% before fees |

These margins exclude support, tax, the always-on control plane and engineering
time. macOS utilisation is the largest risk: at 10%, a macOS minute costs $0.167
and Starter used only for macOS falls to about 7%. macOS therefore opens only
once hosts are contracted, with a waiting list instead of idle machines. [`LABIC_BUILD_APPLE`](builds.md#apple-targets) switches between the two.

Sponsored CI minutes that the NSGo open-source projects receive are for those
projects. They never run customer builds and are not counted in this model.

### Usage beside credits

| What | How it is known | What it limits |
|------|-----------------|----------------|
| Stored packages | Exact: sizes in the database, with the places that running builds have reserved | New packages |
| Downloads through the control plane | Measured: the bytes it handed to the connection | New packages |
| Downloads from the bucket | Estimated: the size of the package for each link. A link works for five minutes and can be used often, in part or never | New packages |
| What a machine sends | Counted on GCP machines by the kernel, which slows the machine down after the plan's number. The number that a report shows comes from the runner, which runs as the same user as the build, and is missing when a machine was lost or cancelled | The speed of the machine |
| Machine time | Measured by the control plane, from the request for a machine until it is gone | Free builds, with a [budget](builds.md#limit-what-machines-cost) |

A limit never stops a download and never deletes a package. `labic-server cost` puts prices on these numbers; the invoices of the providers decide.

GitHub-hosted Actions runners are not used for customer builds either. GitHub's
terms do not allow Actions to be used to provide a commercial service that
offers Actions, or hosted runners for work unrelated to the repository's own
project.

## Workspaces and roles

Builds, signing secrets, the plan, billing and the audit log belong to a
**workspace**. Every user has a personal workspace, which takes no other
members. Its owner can turn it into a team, which keeps its id and with it everything that refers to it, signing credentials included. Team workspaces have members with one role each:

| Role | Can |
|------|-----|
| Owner | Everything, including billing, the name, other owners, export and deletion |
| Admin | Manage members, repositories, signing secrets; read and export the audit log |
| Developer | Start and cancel builds, manage triggers |
| Viewer | Read builds and logs, download packages |

- A workspace always keeps at least one owner.
- The free allowance belongs to people, not workspaces: a team workspace needs a
  paid plan to build, so making more workspaces does not add free builds. Converting a workspace, or deleting the account and coming back, does not either.
- Invitations are bound to a GitHub account id. A login can be renamed and taken
  by someone else.
- Membership does not grant access to code. Starting a build or adding signing
  secrets also needs access to the repository on GitHub, checked at that moment
  with the member's own authorization. Members can read the logs and packages of
  every build in the workspace.

## Private build security

### Threats

| Threat | Control |
|--------|---------|
| One customer's build reads another's source or secrets | One disposable machine per build; it is never reused |
| A build script steals platform credentials | The machine holds none: no cloud service account, database access or platform key |
| A build attacks another machine, or sends mail | GCP machines have no public address, and firewall rules leave them only the web ports of the internet; see [`builds.md`](builds.md#network) |
| A stolen runner token starts or reads another build | The launch token is bound to one build, works only for the machine that used it first, and stops before customer code runs. The session token that replaces it stops working when the build ends |
| A repository token leaks | It opens only the build's repository and those that an admin allowed for it, with `contents: read`. It stays in the memory of the runner, whose relay adds it to requests to GitHub: Git, git-lfs and Go get an address on the machine and never the token, so it is in no file, no environment and no list of processes. It expires within an hour, and is revoked before customer code runs |
| A repository leads the fetch elsewhere | Hooks, templates, filters, credential helpers and other protocols than https are off. The relay sends the token to GitHub's own address only, and only for the repositories it is for. Addresses in `.gitmodules`, `.lfsconfig` and `go.mod` cannot change that |
| A developer reads a private repository through a build | An admin who can read it on GitHub has to allow it for that repository first. Both belong to one installation, and each build checks the admin's role and access again |
| A database leak exposes certificates | AES-256-GCM encryption with a data key for each credential, which a key in Cloud KMS wraps |
| A customer tampers with metering | Time is measured by the control plane from claim to finish, and finishing destroys the machine. A runner that goes silent is charged until its last contact, so stopping it does not make a build free |
| A former collaborator builds a repository they lost | Access is checked again with GitHub under the user's own authorization on each build |
| A member learns the names of private repositories they cannot read | Each person's list comes from GitHub under their own authorization. Webhooks cover the whole installation, so they only remove and rename |
| Another program catches the sign-in code of an app | The code goes only to the exact address of its client, lives a minute and needs the PKCE verifier. The first attempt uses it up |
| A website signs its own app in as a visitor | The page that asks names the account, the device and the rights. It needs a click with a form token and cannot be framed |
| Someone guesses or finds a pairing code | It has 60 random bits, works once within 5 minutes, and an address gets 10 attempts a minute |
| A stolen phone keeps access | Its owner signs it out on the **Devices** page, which holds for its next request. Tokens are stored as hashes |
| A stolen token operates the service | The scope is given only to the people in the settings, alone and for 12 hours, and each request checks the list again |
| Someone mines or collects free credits | Account age, half of the capacity kept for paid plans, suspension; see [`builds.md`](builds.md#prevent-abuse) |
| The log or the metrics give away a secret or who builds what | Structured logs drop query strings, tokens, cookies and signatures from every line, also from errors. Metrics have no names in them and a port of their own that the public cannot reach |
| Costs run away | Limits per plan, also for stored packages, downloads and what a machine sends; a cap on all active runners; a hard deadline for each build; and a [budget](builds.md#limit-what-machines-cost) for machines that stops free builds first |

A customer's own build code can read that customer's own signing secrets, as in
any CI system. Anyone who can push to a branch or tag that may sign is trusted with
them. None may until an admin names it.

### Life of a build

1. The control plane checks access, resolves the ref to a commit, reserves
   credits and queues the build.
2. The launcher creates a machine with a launch token for this build.
3. The runner makes up a session token and claims the build with both. The answer holds a repository token and this build's secrets. From then on the launch token works only together with that session token, so the runner can ask again when an answer is lost, and nobody else can. The runner then starts the build, which ends the launch token and starts the metering clock.
4. The runner fetches the commit **directly from GitHub** with its submodules, files in Git LFS and Go modules, and revokes the repository token. Source never passes through the control plane.
5. The runner writes the signing material and runs `nsgo build`. The build gets
   a clean environment without runner credentials.
6. Masked logs go to the control plane, and packages directly to the bucket, with a grant for one key, size and SHA-256 each. The control plane [checks each package](builds.md#package-storage) before anyone can download it.
7. The build finishes, the runner deletes its workspace, and the control plane
   destroys the machine. Destruction is retried until the cloud says that the
   machine does not exist, leftovers are found by their labels, and the cloud
   provider enforces its own maximum lifetime as a backstop.

Every request of the runner can be repeated. The runner does so for 5 minutes while it claims the build and for 10 minutes afterwards, so a restart of the control plane does not end a build or charge it twice.

### What is kept

| Data | Kept |
|------|------|
| Source code | Never stored by the control plane; lives on the disposable machine only |
| Repository name, ref, commit id, target | With the build record |
| Packages and logs | Until the plan's retention ends |
| Signing secrets | Encrypted until the customer deletes them; values are never shown again |
| Audit events | With the workspace; sign-in events with the account |
| Acceptance of the terms | Version and time at sign-in, with the account; at a checkout, with the payment |
| Email addresses | Only those that members enter and confirm, until they remove them or delete the account |

Logs can quote source, for example in compiler errors, so they are private to
the account and follow the same retention as packages.

### Deletion

Deleting a workspace or an account has two steps. The first is one transaction that ends all access and deletes names, members, invitations, repositories, credentials, triggers, refused pushes and waiting messages. The second runs in maintenance: it stops open builds, deletes packages from storage before their records, then builds with their logs, and last the workspace. It starts an hour after the deletion and after the end of each build, when no request and no upload address from before works any more. Commit statuses stay as long as their builds, so that GitHub hears which ones were stopped. Every part of it can stop and run again, and none touches a workspace that is not deleted.

Rows that payments refer to stay without a name: the workspace with its Stripe customer, credit entries without their description, and the terms accepted at a checkout. A deleted user stays as a row without login, name or GitHub id, because builds of teams refer to it. The time that machines of deleted builds ran stays as one number for each day, so that a deletion frees nothing of the [budget](builds.md#limit-what-machines-cost). [Security](cloud/security.md#what-stays-after-a-deletion) says this to customers.

A deletion waits for the end of a subscription, and an account's for a new owner of each team that has no other.

### Certificates

- Customers bring their own certificates. The platform holds none: an Apple
  Enterprise certificate, for example, may only sign apps for the company that
  owns it.
- Credentials belong to one repository: Apple certificates, profiles and App Store
  Connect keys, Windows certificates and Android keystores, checked when they are
  saved. [`cloud/signing.md`](cloud/signing.md) describes them.
- A build gets only the credentials that sign its target and channel, the variables and files that the customer chose for them, and all of that only when a rule of the repository names its branch or tag. Without a rule nothing signs. A rule is for branches or for tags, and the build records which of them its ref was when it started. A commit id is neither: GitHub also finds the commits of forks by id, and their authors may not push.
- Each credential has a random data key, which a key in Google Cloud KMS wraps. The account, repository and secret name are authenticated with both, so a row copied to another repository does not decrypt. The row names its KMS key, and only keys in the settings are used.
- A deployment without KMS encrypts with `LABIC_BUILD_SECRETS_KEY`, separate from the session key. The gcp launcher refuses that unless the operator allows it.
- Values are delivered to one machine, when it claims the build and before it starts, and masked in logs.
- A package for an app store must be signed unless the person who starts the build says otherwise. A build that cannot be is refused, or ends without a charge when that shows at its machine. The build keeps what it signed with, and each package the certificate that the machine found in it.
- For Windows, a `.pfx` file signs, or Azure Artifact Signing through six variables. Hardware tokens cannot work on a machine that is made for one build. A credential type of its own for cloud signing can come later.
- An operator can [rotate the key or move to KMS](builds.md#move-to-kms) without losing credentials.

### Audit

Build creation, refusal, claim, secret use, use of other repositories, completion, cancellation, package download, changes to secrets and to the repositories that builds may read, and plan changes are recorded with the account.
Secret names are recorded, values never.

## Architecture

NSGo Cloud extends Labic instead of starting a second control plane. Labic
already has the parts that are slow to get right, and its rule that one
open-source binary serves every edition still holds: the product is the
operated service, not the code. The feature is off unless
`LABIC_BUILDS_ENABLED=true`.

```text
Browser ── Labic control plane ── PostgreSQL
              │        │
              │        └── package storage (S3 bucket, or a directory)
              │ launcher (docker for demos, GCP for production),
              │ or build hosts that ask for work (macOS, self-hosted)
              ▼
        disposable machine ── source ── GitHub
          runner + nsgo
```

| Reused from Labic | Added |
|-------------------|-------|
| GitHub sign-in, sessions, CSRF, security headers | Build queue, state machine and limits |
| GitHub App installations and repository mirror | Repository-scoped source tokens, commit resolution |
| PostgreSQL store and migrations | Tables for plans, builds, packages, logs, secrets |
| GCP client for creating and deleting instances | Launcher interface, one machine per build |
| `secretbox` encryption | Authenticated context and a separate key |
| Credit rates per operating system | Included monthly credits and reservations |
| Log redaction, audit events, maintenance loop | Package storage, download and retention |

### Open core and operations

All product code is public under Apache-2.0, including plans, metering and
billing. We sell the operated service: capacity, Apple hosts, isolation,
support and the responsibility for customer secrets. Anyone may host the same
code for themselves.

| Layer | Where | Contents |
|-------|-------|----------|
| Core | this repository | Control plane, runner, launchers, build hosts, signing, metering, plan limits, Stripe integration, abuse controls and their mechanisms |
| Policy | configuration of a deployment | Plan prices in Stripe, launch switches, thresholds of abuse controls, blocked accounts |
| Operations | private, outside this repository | Cloud accounts, keys, host images with licensed software, network rules, on-call procedures, customer contracts, fraud investigations |

The rule: code goes in the core, and a value that would help an attacker or that
identifies a customer goes in configuration. There is no private fork and no
closed module, so the public tests cover what runs in production. The accepted
cost is that competitors can host it too, and that abuse controls must work even
when their code is known.

### Why builds are not Actions jobs

Labic's existing agents run jobs from the customer's own GitHub workflow. Their
runners are registered with GitHub and reused between jobs. That is right for
hosts a customer owns, and wrong here: hosts would be shared between customers,
each repository would need a workflow, certificates would have to live in GitHub
secrets, and metering would depend on webhooks. Builds therefore use a second,
smaller runner that takes one build and exits. Both share the account,
repository and audit model.

### States

`queued` → `launching` → `running` → `succeeded`, `failed`, `cancelled` or
`error`.

A `launching` build returns to `queued` when its machine cannot be created or does
not claim it; see [`builds.md`](builds.md#when-a-machine-does-not-start).

`failed` is the customer's build failing, including running out of time, and is
charged. `error` is a platform fault and costs no credits: three machines
did not start, GitHub no longer gives access to the repository, or a package could not be stored.
A runner that stops responding counts as `failed`, because the build runs as the same user
and can stop it. After a real fault of the machine, an operator gives the credits
back with `labic-server build-credits`.

A build reserves its longest possible cost when it is created. Usage plus
reservations can never exceed the plan, and the build's deadline shrinks to what
the remaining credits allow.

## First version

Included:

- Connect a private repository, start a build, follow its log, download packages
- Linux, Windows, Android and web targets from Linux machines
- macOS, iOS, tvOS and watchOS targets from [build hosts](build-hosts.md), behind a waiting list
- One disposable runner per build, through Docker for demonstrations, GCP, or a
  virtual machine on a build host
- Workspaces with members and roles
- Self-hosted build hosts for Enterprise workspaces
- Encrypted signing credentials per repository, notarization, refs that may sign, and the signer of each package
- Builds on push of a branch or tag, and commit statuses
- Email about failed builds, used credits, failed payments and expiring signing credentials
- Limits on package storage, downloads and egress, and a budget for build machines
- Metering, plan limits, concurrency, retention, cancellation and audit
- Plans, prepaid credits, invoices, tax, refunds and disputes through Stripe. Live
  payments need a separate switch, which is off
- Landing page, pricing page and user docs, behind a separate switch
- A closed beta: people [on a list](../README.md#who-may-sign-in), invited teammates, and nobody else
- An end-to-end test in CI that builds a real NSGo app in a disposable container

Docker containers share the host's kernel. They are for demonstrations and CI
and must not run builds from more than one customer.

**Several targets are several builds.** A request for more than one target makes one build for each from the same commit. All are reserved in one transaction or none is, because a release with a missing platform helps nobody and still costs credits. There is no release above them yet: each build keeps its own state, and the customer [merges the update lists](cloud/signing.md#sign-the-updates-of-your-app) with a key that the control plane never uses.

**Waiting.** [One scheduler](builds.md#who-gets-a-machine) shares the machines between workspaces. Strict turns inside a plan keep one workspace with many builds from holding up the others, and paid plans go before free ones, which can therefore wait the whole 6 hours when paying customers use all machines.

## API and phone app

Clients other than the web pages use a JSON API with bearer tokens. The contract is in [`cloud-api.md`](cloud-api.md) and the Go package `cloudapi`, which the server, the phone app and command line tools share. It exists only while builds are on. The operations check the member's role for the pages and the API alike, and the API checks the token's scope before them. Approvals and deleting an account are in the contract and not in the server yet.

- **One build per key.** The row of an idempotency key is taken in one statement and gets its build in the transaction that creates it, so two servers that receive the same key at once start one build, or one for each target of the request. A server that dies in between loses the key after a minute.
- **Waiting for a log** is a query every half second and holds no database connection in between.
- **The excerpt of a failure** is stored as the first and the last line id, so it is the masked text of the log and disappears with it.

The iOS and Android app is in [`app/`](../app) and described in [`phone-app.md`](phone-app.md).

## Before charging money

1. Publish a GitHub App with `contents: read` and test it on real private
   repositories.
2. Make the network with `deploy/gcp-network.sh` in the dedicated project, [publish the runner image](builds.md#image), and write down the time from a machine's start to its packages with and without the caches.
3. Create the [signing key](deploy.md#create-the-signing-key) in Cloud KMS, and the package bucket with encryption and lifecycle rules.
4. Replace assumed costs with measured ones.
5. Create the live Stripe account, prices, tax settings and refund policy. Check
   with a lawyer whether rules for prepaid payment instruments, such as Japan's
   Payment Services Act, apply to credits that do not expire.
6. Publish terms, a privacy policy and a data processing agreement. The site needs the addresses of the first two and their version from the preview on, and records who [accepted](builds.md#acceptance-of-the-terms) them.
7. Commission an external security review of runner isolation and secrets.
8. Watch the service from outside, run a restore drill, and name who answers alerts. [`deploy.md`](deploy.md) and [`runbook.md`](runbook.md) hold the rest.

## Roadmap

| Phase | Work |
|-------|------|
| 1. Private beta | Items 1 to 4 above, terms and a privacy policy, invited customers |
| 2. Paid launch | Items 5 to 8, build caches isolated per repository |
| 3. Apple | Contracted macOS hosts, TestFlight upload |
| 4. Teams | Approval of single builds before they sign |
| 5. Enterprise | SSO, SLA |
| 6. Distribution | Update feeds, release channels and install pages, bundled into plans |
