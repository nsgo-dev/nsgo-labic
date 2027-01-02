# Run NSGo Cloud builds

Operator guide for hosted NSGo app builds. The design, plans and security model
are in [`nsgo-cloud.md`](nsgo-cloud.md). Builds are off by default.

## Set up

1. Give the GitHub App the repository permission **Contents: read**. An App only for builds needs the permissions in [`deploy.md`](deploy.md#register-the-github-app) and none of the README's runner permissions. Existing installations must accept a change.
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

5. Choose **New build**, then the repository, ref and target, and start a build.

Keep `LABIC_BUILD_SECRETS_KEY` safe and backed up. Without it, stored signing secrets cannot be read. A public service uses [a key of Cloud KMS](deploy.md#create-the-signing-key) instead. Encrypt the disk that holds the package directory.

The Docker launcher is for demonstrations and CI: containers share the host's
kernel. Do not use it for builds from more than one customer.

[`deploy.md`](deploy.md) describes the production deployment on Kubernetes, and [`runbook.md`](runbook.md) what to do when something fails.

## Settings

| Variable | Default | Purpose |
|----------|---------|---------|
| `LABIC_BUILDS_ENABLED` | `false` | Turns builds on |
| `LABIC_BUILD_KMS_KEY` | - | The [Cloud KMS key](deploy.md#create-the-signing-key) that protects signing credentials. Required for `gcp`. `GOOGLE_APPLICATION_CREDENTIALS` names the credential file for it |
| `LABIC_BUILD_KMS_OLD_KEYS` | - | Earlier KMS keys, during a [move to another key](#move-to-kms) |
| `LABIC_BUILD_ALLOW_LOCAL_KEY` | `false` | `true` lets the `gcp` launcher run without a KMS key |
| `LABIC_BUILD_SECRETS_KEY` | - | 32 or more characters, different from `LABIC_SECRET_KEY`. Not needed with a KMS key, except for credentials from before it |
| `LABIC_BUILD_SECRETS_OLD_KEYS` | - | Earlier keys, during a [rotation](#rotate-the-encryption-key) |
| `LABIC_BUILD_ARTIFACT_DIR` | - | Directory for packages. Required, but unused, with [object storage](#package-storage) |
| `LABIC_BUILD_SITE` | - | `preview` or `public` shows the [product site](#product-site) |
| `LABIC_BUILD_APPLE` | `waitlist` | Whether you build for Apple systems: `off`, `waitlist` or `on`, see [Apple targets](#apple-targets) |
| `LABIC_BUILD_APPLE_ON_LINUX` | | IDs of the workspaces whose Apple targets build [on Linux](#apple-targets-on-linux), separated by spaces |
| `LABIC_BUILD_DEMO` | `false` | `true` lets a `preview` site run with the docker launcher, over http, or without support address, terms and privacy policy |
| `LABIC_BUILD_COMMIT_STATUS` | `false` | Shows build results on GitHub commits |
| `LABIC_SMTP_ADDRESS`, `LABIC_SMTP_USERNAME`, `LABIC_SMTP_PASSWORD`, `LABIC_MAIL_FROM` | - | The mail server and the sender of [notifications](#notifications). All four or none |
| `LABIC_APNS_KEY`, `LABIC_APNS_KEY_ID`, `LABIC_APNS_TEAM_ID`, `LABIC_APNS_TOPIC` | - | The key for [messages to iPhones](#messages-to-phones). All four or none |
| `LABIC_WEB_PUSH_KEY` | - | The key for [messages to Android phones](#messages-to-phones) |
| `LABIC_BUILD_RUNNER_URL` | `LABIC_BASE_URL` | Control plane address that runners use |
| `LABIC_BUILD_FREE_ACCOUNT_DAYS` | `30` | Age a GitHub account needs for free builds; `0` turns the check off |
| `LABIC_BUILD_MINIMUM_CLIENTS` | - | Oldest clients that the [API](cloud-api.md) serves, such as `ios/1.2.0 android/1.2.0`. Older ones are told to update |
| `LABIC_OPERATOR_GITHUB_IDS` | - | GitHub ids, with spaces between them, of the people who may use the [operator routes](cloud-api.md#routes) of the API |
| `LABIC_BUILD_MAX_RUNNERS` | `10` | Machines of the platform at one time across all accounts, counted for Linux and macOS apart. A machine counts until it is gone. [Workspaces take turns](#who-gets-a-machine) |
| `LABIC_LOG_FORMAT`, `LABIC_METRICS_LISTEN` | - | [Structured logs and metrics](deploy.md#watch) |
| `LABIC_BUILD_DAILY_BUDGET_USD`, `LABIC_BUILD_MONTHLY_BUDGET_USD` | - | What build machines may cost in a day and a month before [free builds stop](#limit-what-machines-cost). Without them, nothing stops |
| `LABIC_BUILD_MACHINE_HOUR_USD` | `0.15` | What a machine costs in an hour, with its disk and network. The default fits `e2-standard-4` |
| `LABIC_BUILD_DRAIN_TIMEOUT` | `60s` | How long a control plane that stops waits for packages on their way. Keep it 20 seconds below the pod's grace period |
| `LABIC_BUILD_LAUNCHER` | - | `docker`, `gcp`, or `hosts` when only [build hosts](build-hosts.md) run builds |
| `LABIC_BUILD_DOCKER_IMAGE` | - | Runner image |
| `LABIC_BUILD_DOCKER_NETWORK` | - | Docker network |
| `LABIC_BUILD_GCP_CREDENTIALS_FILE` | - | Service account key that creates instances |
| `LABIC_BUILD_GCP_PROJECT` | - | Where instances run |
| `LABIC_BUILD_GCP_ZONE` | - | One zone, or several with spaces between them. The next one is tried when a zone has no room |
| `LABIC_BUILD_GCP_IMAGE` | - | `projects/<project>/global/images/family/nsgo-runner-p<protocol>` for the newest [published image](#image) of this release's runner protocol, or `projects/<project>/global/images/<name>` for one image. A family for another protocol is refused at the start |
| `LABIC_BUILD_GCP_MACHINE_TYPE` | `e2-standard-4` | Machine type |
| `LABIC_BUILD_GCP_NETWORK`, `LABIC_BUILD_GCP_SUBNET` | - | The network that [`deploy/gcp-network.sh`](#network) made. The default network is refused |
| `LABIC_BUILD_GCP_DISK_GB`, `LABIC_BUILD_GCP_DISK_TYPE` | `60`, `pd-balanced` | Disk of each machine; source, module and build caches and packages share it |
| `LABIC_BUILD_DEPLOYMENT` | - | Required for `gcp`. A name of this control plane that no other one in the project has, such as `cloud-nsgo-dev`; it labels the machines. A control plane deletes the machines with its name that it does not know. The docker launcher deletes such leftovers only when this is set |

`LABIC_CREDITS_PER_MINUTE_LINUX` and `LABIC_CREDITS_PER_MINUTE_MACOS` set the
rates of a build minute. With `LABIC_BUILD_SITE`, the Linux rate must be 1, because
the site says that a credit is one Linux minute.

## Builds on push

Members add triggers under **Triggers**: a repository, a branch or tag pattern, and one or more targets. Each target becomes a trigger of its own, and either all of them are added or none. To use them:

1. Subscribe the GitHub App to the **Push** event and set
   `LABIC_GITHUB_WEBHOOK_SECRET`.
2. To show results next to commits, also give the App **Commit statuses: read and write** and set `LABIC_BUILD_COMMIT_STATUS=true`. The status names the target, says whether the packages are signed and links to the build; it never contains log text.

For every push, the control plane checks that the member who made the trigger is still a developer in the workspace and can still read the repository on GitHub. Plan limits apply as for other builds. **Triggers** lists the pushes of the last 90 days that started no build with the reason, and the audit log records them.

| What happens | Result |
|--------------|--------|
| The control plane stops after it accepted a push | The build starts after the restart. GitHub can send a delivery again: the database lets each trigger run once for it |
| The control plane is down | GitHub does not send the push again. Start that build by hand, or redeliver the event in the App's settings |
| GitHub does not answer, answers with 5xx or limits the App | The push is tried again for 6 hours, after one minute, then two, four and five |
| GitHub refuses, for example because the App was removed | The push starts no build and is not tried again |

### Commit statuses

- A status appears for builds of people who can push to the repository on GitHub. For everyone else's builds, an admin of the workspace who is also an admin of the repository on GitHub allows it on the **Repositories** page. Otherwise anyone who can read a public repository could mark its commits.
- Each target of a commit has one status, with the state of its newest build. A push that is refused gets the state `error` with the text "No build was started. Open NSGo Cloud for the reason.", because everyone who sees the repository can read it. A push that was given up after 6 hours gets none.
- A status that GitHub does not take is sent again for 24 hours. What is sent is the state at that moment, and one status is never on its way twice, so an older state cannot replace a newer one.

## Notifications

With a mail server, the control plane sends plain text messages:

| Message | To | Once for |
|---------|----|----------|
| A build failed or could not run | The member who started it or made its trigger | Each build |
| 80% and 100% of the plan's credits are used | Owners and admins | Each month and plan |
| A payment failed | Owners and admins | Each time the subscription becomes past due |
| A build waits for an [approval](cloud/signing.md#approve-builds-before-they-sign) | Owners and admins | Each build |
| A signing credential expires in 30 and in 7 days | Owners and admins | Each date |

- The GitHub App gives the control plane no email addresses. A member enters one under **Account → Your email** and confirms it with a code; nothing else goes to it before. Members choose what they get, and can remove the address. To use the addresses that GitHub has verified instead, the App would need the account permission **Email addresses: read**, which it does not have.
- Use a provider for transactional mail, and a sender whose domain has its SPF and DKIM records. Port 465 begins with TLS; any other port must offer STARTTLS. The server never sends without TLS or without a sign-in.
- Messages are in the language that the person chose on the pages. They hold names of repositories, branches and workspaces, and links to pages that need a sign-in. They hold no log text and no secrets.
- Every message is recorded once for each person and event before it is sent, and tried again for 24 hours. If the process stops after the mail server took a message and before that is recorded, the message is sent a second time with the same `Message-ID`.

### Messages to phones

The [phone app](phone-app.md) asks for messages when a build that the person started has ended, unless someone cancelled it, and, for owners and admins, when a build waits for an approval. `GET /me` names the platforms that the server has a key for, and the app offers the setting only there.

- **iPhone:** make a key for the Apple Push Notifications service in the developer account that signs the app. `LABIC_APNS_KEY` is the text of its `.p8` file, `LABIC_APNS_KEY_ID` and `LABIC_APNS_TEAM_ID` are the two ids, and `LABIC_APNS_TOPIC` is the bundle ID of the app.
- **Android:** `LABIC_WEB_PUSH_KEY` is the private half of a VAPID key, 32 bytes in unpadded base64url. The public half is `android.fcm.vapid` in the `nsgo.yaml` of the app. A new pair needs a new version of the app.
- A message holds the number of the build, how it ended, and the names of the repository, target and branch. It holds no log text and no reason of a failure. Apple can read it on its way. Web Push encrypts it for the phone.
- A message is recorded before it is sent and tried again for 24 hours. A phone that no longer has the app is forgotten when the push service says so, and with its sign-in.
- `labic-server check` reads the keys. Whether a push service accepts them shows only with a message, and the log says `message to phone failed` when it does not.

## Links that open the app

With an app set, iOS and Android open the pages of builds and the address of a pairing code in the [phone app](phone-app.md) where it is installed. The app names the host in `app_links` of its `nsgo.yaml`.

| Variable | Serves |
|----------|--------|
| `LABIC_APPLE_APP` | `/.well-known/apple-app-site-association`. The team ID and the bundle ID, such as `A1B2C3D4E5.com.example.app` |
| `LABIC_ANDROID_APP`, `LABIC_ANDROID_CERTIFICATES` | `/.well-known/assetlinks.json`. The application ID, and the SHA-256 fingerprints of the certificates that sign the app, separated by spaces. An app from Google Play is signed with Play's key, not with that of the upload |

The systems fetch the files when the app is installed, and Apple keeps a copy for up to a day.

## Package storage

Packages are kept in `LABIC_BUILD_ARTIFACT_DIR` unless a bucket is set. For a public service, use a private bucket of any store with the S3 API:

| Variable | Purpose |
|----------|---------|
| `LABIC_BUILD_S3_BUCKET_URL` | Address of the bucket: `https://<bucket>.s3.<region>.amazonaws.com` or `https://<host>/<bucket>` |
| `LABIC_BUILD_S3_REGION` | Signing region; `auto` for stores without regions |
| `LABIC_BUILD_S3_ACCESS_KEY_ID`, `LABIC_BUILD_S3_SECRET_ACCESS_KEY` | A key that can only put, get, delete and list objects of this bucket. Without the right to list, S3 answers 403 for a file that is missing |

Build machines send packages to the bucket themselves, so no proxy in front of the control plane limits their size, and a restart of the control plane does not stop them:

1. The machine announces the name, size and SHA-256 of a package.
2. The control plane reserves its place in the plan's limits for the build and the workspace, and answers signed headers for one `PUT` of one key with that size and SHA-256. They work for 15 minutes. The machine never gets the key of the bucket.
3. After the upload, the machine asks the control plane to check it. The package can be downloaded once the check has passed.

| Checked | By |
|---------|----|
| Key, size and SHA-256 are the signed ones | The bucket, if it follows the S3 API |
| The package exists and has the announced size | The control plane, always |
| The content has the announced SHA-256 | The control plane reads the package back and hashes it, unless the bucket refuses wrong content itself. It tries that once after each start, with a file whose signed SHA-256 is wrong |

Until its headers expire, a machine can send a package again. A bucket that checks the SHA-256 takes only the same content. In one that does not, a build could replace its own package after the check, and the page would show the SHA-256 of the first one. `labic-server check` warns about such a bucket.

Without a bucket, packages go through the control plane, which hashes them on arrival.

A package that cannot be stored because of the bucket or the disk is a fault of the platform: the machine tries again for 10 minutes, and a build that fails after such a fault is not charged. A bucket that sends nothing for a minute during a check counts as one. Wrong content, or an upload that the machine stops, is the build's own failure.

A download checks membership, records the event and redirects to an address that works for five minutes. Anyone who has that address can use it during that time.

The plan limits what the packages of a workspace take and how much of them is downloaded in a month. Both limits refuse new packages only.

- The place of a package is reserved before the upload, one build after another, so two uploads at the same time cannot both take the last bytes. A repeated announcement reserves nothing more. The place is free again when the package is deleted, or when the build ends without having stored it. What such a build has already sent to the bucket stays there for up to a day, and does not count.
- A download through the control plane counts the bytes that it sent. A link to the bucket counts the size of the package once, because the control plane does not see what the bucket sends. A link that is used twice costs twice and counts once; one that nobody opens counts as well.
- For exact numbers, use the reports of the bucket's provider.

- Block public access, and turn on encryption at rest.
- Packages are deleted when the plan's retention ends, and those that were announced and never finished after one day. Add a lifecycle rule that deletes objects after 400 days, for objects that a crash left behind.
- Changing the store does not move existing packages.

The signing is tested against the example in the S3 documentation, a stand-in bucket that checks signatures, and Cloudflare R2, which refuses content without the signed SHA-256. Other storage may not, which is why the control plane finds out by itself.

## Who gets a machine

One scheduler decides which queued build starts. It wakes up when a build is added, ends or is cancelled, when a machine is gone, and when a plan, a pause or signing changes. Every 10 seconds it also looks by itself, for changes that `labic-server` makes in the database.

| Step | Rule |
|------|------|
| Who may start | Workspaces below the builds at one time of their plan. A build that waits for paused signing, for its next try or for the [budget](#limit-what-machines-cost) lets others pass |
| Who goes first | Paid plans, then the workspace with the fewest builds under way, then the one whose last start is the longest ago, then the older build |
| How many | Up to `LABIC_BUILD_MAX_RUNNERS` machines for each system. Free builds start only while fewer than half of them exist |
| Build hosts | Each host asks for work, and gets builds by the same rules. A customer's own host gets only builds of its workspace |

The choice and the launch are one transaction in the database under one lock, so a build never starts twice, also not while the process of a new version takes over. The control plane asks for up to 8 machines at once. Launches, deletions, checks and retention each run on their own with a time limit, so one that hangs holds up no other.

A queued build says on its page and in the API what it waits for, and how many builds go before it.

## GCP launcher

Each build gets an instance with no service account and no public address. The control plane deletes it when the build ends, and Compute Engine itself 30 minutes after the build's limit, which leaves time to boot and to wait for a control plane that restarts. A machine never shuts itself down, because Compute Engine drops that time limit when an instance stops. The image needs what `deploy/build-runner.Dockerfile` installs, `iptables`, `iproute2`, the runner at `/usr/local/bin/labic-build-runner` and a `builder` user.

### When a machine does not start

A build does not end because Google Cloud refuses a machine or does not answer. It waits in the queue for up to 6 hours:

| What happens | Result |
|--------------|--------|
| A zone has no room, a quota is used up or a setting is wrong | The next zone is tried |
| All zones refuse, or Google Cloud does not answer | The build returns to the queue, and no build starts for one minute, then two, four and at most five. Then a single one tries, and when it works, the others follow |
| A machine starts but does not claim its build within 10 minutes | The build gets another machine after a minute or two, and ends without a charge after the third |
| The control plane restarts during a launch | The build returns to the queue about a minute after the restart |
| The control plane is away, or cannot prepare the build, when the machine asks for it | The machine asks again for 5 minutes |

A build belongs to the first machine that asks for it. That machine can ask again and gets the same build, and no other one can. The clock starts when the machine has everything it needs, and until then nothing is charged. A machine that was given up on is refused.

The table `build_machines` has every machine with its zone, type and times. A machine counts as gone only when Compute Engine says that it does not exist. When a launch got no answer, the machine can appear late, so it keeps its slot for 10 minutes even if it does not exist. Every 5 minutes the control plane also lists the instances with its labels, and deletes those that no build needs. It never touches [on-demand machines](on-demand-runners.md), which have other labels, nor those of another deployment, so all of them can share a project.

The subnet needs the same name in the region of every zone.

### Network

Use a dedicated project, and make its network before the image:

```bash
deploy/gcp-network.sh <project> <region>
```

The script makes a network with one subnet, both named `nsgo-builds`, and prints the settings for the control plane. Run it again to put changed rules back. Delete the project's `default` network.

| Traffic | Rule |
|---------|------|
| From anywhere to a machine | Blocked |
| To other machines and private addresses | Blocked |
| To the internet, TCP ports 80 and 443 | Open, through Cloud NAT |
| To any other port, mail included | Blocked |
| To the metadata server of Compute Engine | Name resolution only, for every user but root |

The startup script also limits what a machine sends: 200 Mbit/s, and 1 Mbit/s after 2 GiB for a free build or 10 GiB for a paid one. That is enough to report the end of the build. It counts everything that leaves the machine, packages included. A machine whose limit cannot be set starts no build. What a machine receives is not limited, and Cloud NAT charges for it. Containers of the docker launcher and machines of [build hosts](build-hosts.md) have no such limit.

Firewall rules of a network never apply to the metadata server. The machine's startup script closes it before the build starts, and starts no build when that fails. Flow logs keep a sample of the connections, with machine names. Cloud NAT and flow logs cost extra, by traffic.

Runners must reach the control plane at a public address on port 443.

### Image

`deploy/runner-image.sh` is the one recipe of a build machine. The Dockerfile runs it, and so does a new Debian machine on Compute Engine. `deploy/versions.env` holds the versions of Go, NSGo, jsign, its Java runtime and git-lfs with their checksums, and CI reads it too. For a new version, change it there, and change the base image of the Dockerfile when Go changes. The recipe also builds new apps for Linux, Windows, Android and web with two versions of NSGo, so the image has the Go modules, compiled packages and downloads that most builds need.

```bash
scripts/gcp-publish-image.sh <project> <zone>
```

The script publishes the commit that is checked out, which has to be on GitHub:

1. A machine without a service account makes the disk with `deploy/gcp-runner-image.sh`, and stops. Its disk becomes an image without a family. The labels of the image name the commit, the protocol, the versions and the Debian image it began with.
2. A machine from the image starts as the launcher starts it. It builds Linux, Windows and Android packages with NSGo's current version and a Linux package with the earlier one, and one more without the caches for comparison.
3. `scripts/gcp-probe.sh` [checks the isolation](#check-the-isolation).
4. Only then the image joins the family `nsgo-runner-p<protocol>`, and the next build uses it. The family keeps three images.

When a step fails, the script deletes what it made and the family stays as it is. The Actions workflow **Runner image** does the same for a release tag, or when you start it by hand on `main`. It never runs for pull requests, and does nothing until these repository variables exist:

| Variable | Value |
|----------|-------|
| `LABIC_IMAGE_GCP_PROJECT`, `LABIC_IMAGE_GCP_ZONE` | Where the machines and images are |
| `LABIC_IMAGE_WORKLOAD_PROVIDER` | `projects/<number>/locations/global/workloadIdentityPools/<pool>/providers/<provider>` |
| `LABIC_IMAGE_SERVICE_ACCOUNT` | A service account of its own with `roles/compute.instanceAdmin.v1` in that project, and no key |

GitHub signs in with [workload identity](https://github.com/google-github-actions/auth#workload-identity-federation-through-a-service-account), so no key is stored. The provider's condition must name this repository by its id and allow `main` and version tags only, such as `assertion.repository_id == '<id>' && (assertion.ref == 'refs/heads/main' || assertion.ref.startsWith('refs/tags/v'))`. In a project of its own, this account cannot reach the machines that run builds. The service account of the launcher then also needs `roles/compute.imageUser` there. It needs `roles/compute.instanceAdmin.v1` where the builds run, and nothing else.

To go back to the previous image, take the newest one out of its family. Builds that already run are not affected:

```bash
gcloud compute images list --no-standard-images --filter="family=nsgo-runner-p<protocol>" --sort-by=~creationTimestamp
gcloud compute images deprecate <newest> --state=DEPRECATED
```

The log of each build names the commit of its image.

### Time to a package

The build log says how long the source, the modules and `nsgo` took, and on Compute Engine how many seconds after the start of the machine the packages were ready. For all builds, the database has the times from the request for a machine on:

```sql
select b.nsgo_version, b.target, count(*),
  percentile_cont(0.5) within group (order by extract(epoch from b.claimed_at - m.created_at)) as seconds_to_claim,
  percentile_cont(0.5) within group (order by extract(epoch from b.finished_at - m.created_at)) as seconds_to_packages
from builds b join build_machines m on m.build_id = b.id
where b.status = 'succeeded' and b.created_at > now() - interval '7 days'
group by 1, 2 order by 1, 2;
```

`scripts/gcp-publish-image.sh` prints the seconds of its trial builds with and without the caches, and CI does the same for the container. No numbers from Compute Engine exist yet for an image with caches.

### Check the isolation

```bash
scripts/gcp-probe.sh <project> <zone> projects/<project>/global/images/<name>
```

It starts two machines as the launcher does, and tries from one of them to reach the metadata server, the other machine and mail ports. It exits with an error when one of them answers, or when the limit on what the machine sends, name resolution, the module proxy or the larger disk is missing. It deletes both machines. Run it after every change of the image or the network, and before the first customer.

### What was tested

The launcher was tested in a real project in December 2026 with a stand-in for GitHub: Linux, Windows and Android builds of a small app, up to three at once. A machine took about 50 seconds from creation until it claimed its build. It had no service account token, and could not reach the control plane's internal address or a mail port.

That test came before the present network, disk and startup script, and before the limit on what a machine sends. `deploy/gcp-network.sh` and `scripts/gcp-probe.sh` are checked with a stand-in for `gcloud` only and have not run against a real project yet.

## Payments through Stripe

Without Stripe, an operator sets plans with `labic-server plan` and gives credits
with `labic-server build-credits --workspace <id> --credits <n> --reason <text>`.
With Stripe, owners buy plans and packs of 1,000 prepaid credits on the
**Billing** page. They change or cancel the plan, update the card and read
invoices in Stripe's customer portal.

`scripts/stripe-setup.sh KEY_FILE BASE_URL` does steps 1, 2 and 4, in a sandbox or, with `LIVE=yes`, in the live account.

1. Create a Stripe sandbox with three products and one price each: Starter and
   Team (monthly), and Build credits (one-time, for one pack).
2. Turn on the customer portal: payment methods, invoices, cancellation at the
   end of the period, and switching between the two plans. An upgrade gives the
   larger plan's credits at once, so charge the difference immediately and let
   downgrades wait for the end of the period.
3. In the subscription settings, limit customers to one subscription, and cancel
   a subscription when all retries of a payment fail. The plan stays active
   during the retries, so keep them within about a week.
4. Send these events to `<base-url>/api/v1/stripe/webhook`, with the API version
   in `internal/stripe`: `checkout.session.completed`,
   `checkout.session.async_payment_succeeded`, `customer.subscription.created`,
   `customer.subscription.updated`, `customer.subscription.deleted`,
   `invoice.paid`, `invoice.payment_failed`, `charge.refunded`,
   `charge.dispute.created`, `charge.dispute.closed`,
   `radar.early_fraud_warning.created`.
5. Set:

| Variable | Purpose |
|----------|---------|
| `LABIC_STRIPE_KEY` | Restricted key that can write customers, Checkout sessions, portal sessions and subscriptions, and read PaymentIntents, charges and disputes. It writes subscriptions only to cancel one that was bought while its workspace was deleted. `labic-server check` also reads prices, portal configurations and webhook endpoints |
| `LABIC_STRIPE_WEBHOOK_SECRET` | Signing secret of the webhook endpoint |
| `LABIC_STRIPE_PRICE_STARTER`, `LABIC_STRIPE_PRICE_TEAM`, `LABIC_STRIPE_PRICE_CREDITS` | Price ids. To change a price, put the new id first and keep the old ones after it, separated by spaces: subscriptions keep the price they started with |
| `LABIC_STRIPE_PORTAL` | Id of the customer portal configuration (`bpc_…`). Without it, customers get the account's default portal, so set it when the Stripe account sells other products too |
| `LABIC_STRIPE_TAX` | `true` lets Stripe Tax add tax, and collects addresses and tax ids |
| `LABIC_STRIPE_LIVE` | `true` accepts a restricted live key and charges real cards. Leave it unset until launch |

`labic-server check` fails when a price charges another amount, currency or period than the pages show, which take the numbers from `internal/plans`. It is the only place that compares them, so run it after every change of a price and before going live.

**Go live.** Run `labic-server check` with the live settings first. The first start with `LABIC_STRIPE_LIVE=true` removes the customers,
plans and credits that came from test mode. Plans and credits that an operator gave
stay. After that, the control plane refuses to start with a test key on the same
database. Events take turns inside the control plane, which is one reason why only one process can [use a database](deploy.md#one-process).

An event only tells the control plane what changed. It then reads the current
state from Stripe, so repeated or late events cannot set a wrong plan or add
credits again.

| What happens | Result |
|--------------|--------|
| A payment for a plan fails | The plan stays while Stripe retries; the Billing page shows a notice |
| A subscription has an unknown price | The plan stays and an error is logged. Add the price id to the settings |
| A subscription ends | The workspace returns to the free plan, or to no plan for a team |
| An owner deletes a workspace with a subscription | Refused until the subscription has ended |
| A checkout completes after its workspace was deleted | The subscription is cancelled and an error is logged. [Refund the payment](runbook.md#a-customer-asks-to-delete-their-data) |
| A credit purchase is refunded | The same share of its credits is taken back |
| A credit purchase is disputed | All its credits are taken back, and returned if the dispute is won |
| A payment for a plan is refunded or disputed | It is logged and audited. Cancel the subscription in Stripe if the plan should end |
| Stripe warns of fraud | It is logged; a person decides about a refund |

A refund of credits that were already used makes the balance negative. The next
purchase fills it first.

**Tax.** Stripe Tax collects nothing until the account has a head office address
and an active registration for the customer's location, and it gives no error.
Set a tax code on each product and the tax behavior on each price, then check a
test purchase. Where to register is a question for a tax advisor.

The flow was tested in a real Stripe sandbox in December 2026: a declined card, a
subscription, prepaid credits, partial and full refunds, an upgrade, a failed and a
recovered payment, and cancellation. Disputes and Stripe Tax are tested against a
stand-in only.

## Prevent abuse

| Control | How it works |
|---------|--------------|
| Free allowance per person | Only personal workspaces get free credits, and the GitHub account must be 30 days old. Deleting the account or converting the workspace does not give new free builds in the same month: a keyed hash of the GitHub account id stays until the month ends |
| Capacity | Free builds start only while less than half of `LABIC_BUILD_MAX_RUNNERS` is in use, and paid ones [go first](#who-gets-a-machine) |
| Machines | Apple targets need a paid plan, because Macs cost the most |
| Time | Every build has a hard limit; free builds end after 15 minutes |
| Request rate | A person can send 60 forms per minute |
| Traffic | A machine slows down after what the plan lets it [send](#network), and downloads of packages have a monthly limit |
| Spending | A [budget](#limit-what-machines-cost) stops free builds first |
| Disputed payment | Suspends the workspace automatically |
| Suspension | Stops new, queued and running builds. Members can still read builds and download packages |

```bash
labic-server build-activity --days 7                          # who builds the most
labic-server suspend --workspace <id> --reason "<text>"       # customers see the text
labic-server suspend --workspace <id> --lift
```

Look at `build-activity` daily while the free plan is open. Many failed builds
that use all their minutes are typical of mining. On GCP, the [network](#network) blocks mail ports and other internal hosts.

## Limit what machines cost

Set `LABIC_BUILD_DAILY_BUDGET_USD`, `LABIC_BUILD_MONTHLY_BUDGET_USD` or both. The control plane multiplies the time of its machines by `LABIC_BUILD_MACHINE_HOUR_USD`. The time of all machines counts, those of paid builds too, and only free builds stop:

| State | Result |
|-------|--------|
| 80% of a budget is used | The log says so once for the day or month, and the example alerts pick it up |
| Another free build could go over it | New free builds are refused and queued ones wait, and the message names the day when they start again |
| Machines that still run may need the rest | Free builds wait in the queue, with the reason on their page. One that waits 6 hours ends without a charge |

- A free build starts only if its longest possible time fits beside the longest possible time of every machine that exists. The check and the launch are one step, so parallel launches cannot go over the budget together. Paid builds can. Time after midnight counts for the next day, so machines that run into it can take part of that day's budget, or in the worst case more than a very small one.
- Builds of a workspace without a paid plan are free builds here, also when prepaid credits pay for them.
- Days and months are in UTC.
- The budget covers machine time only: not packages, traffic, Macs of [build hosts](build-hosts.md) or the control plane. Set a budget with alerts at the provider as well.
- A machine counts from the moment that the control plane asks for it until it is seen to be gone. It still counts after its workspace was deleted.

```bash
labic-server cost --month 2026-12    # by plan, target and workspace
```

`cost` adds packages and traffic, with prices that its options change; `-h` lists them. It counts a workspace under the plan that it has now, and leaves out builds of workspaces that were deleted. Stored packages are estimated from their size and retention, and traffic as [described](nsgo-cloud.md#usage-beside-credits). What Cloud NAT charges for each GiB is not included.

## Pause all builds

```bash
labic-server pause --reason "<text>"    # customers see the text on the pages for builds and billing
labic-server resume
```

During a pause, new builds wait in the queue, also those for customers' own build hosts, and builds that have a machine go on. The time of the pause does not count towards the 6 hours that a build may wait. On-demand machines for GitHub Actions jobs are not affected.

## Product site

`LABIC_BUILD_SITE` adds a landing page, a pricing page and the user docs in
[`cloud/`](cloud/getting-started.md) at `/`, `/pricing` and `/docs`:

| Value | Result |
|-------|--------|
| unset | No site; `/` leads to the sign-in page |
| `preview` | The pages say that nothing is on sale, and ask search engines not to list them |
| `public` | The pages invite people to sign up. Set it at launch |

With a site, the control plane refuses to start with the docker launcher, with an address that is not https, or without `LABIC_SUPPORT_EMAIL`, `LABIC_TERMS_VERSION`, and either `LABIC_LEGAL_DIR` or both `LABIC_TERMS_URL` and `LABIC_PRIVACY_URL`. `LABIC_BUILD_DEMO=true` allows all of that for a `preview` site on your own computer.

The three addresses appear in the footer of every page. The pages also name the support address to people without access, on stopped workspaces, on failed builds, and next to the Enterprise plan. This program holds no legal text: write your terms and privacy policy, and give their addresses.

### Acceptance of the terms

`LABIC_TERMS_VERSION` names the present version of the terms and the privacy policy together, with up to 40 letters, digits, dots, hyphens and underscores. People accept it after their first sign-in, before they can use builds, and again with every purchase. The control plane records who accepted which version, when, and at sign-in or at the checkout of which workspace, in `terms_acceptances`.

When you publish a new text, change the version too. People are then asked again at their next sign-in, and before they open the builds or change anything, also in an app. Builds on push that are set up go on. A person who does not agree can still see the workspace and billing pages, end a subscription, hand a team over, export the data, and delete workspaces and the account. Without the setting, nobody is asked. Sites that run only GitHub Actions jobs never ask.

Plan limits come from `internal/plans`, and credit rates from the settings of the
control plane, so the pages cannot differ from what builds are charged.

## Apple targets

`LABIC_BUILD_APPLE` decides what the site, the billing page and the page for a new build say about Apple targets, and whether they can be built:

| Value | Pages | Builds |
|-------|-------|--------|
| `off` | Do not mention them | Refused |
| `waitlist` | Name a waiting list, with the support address | Refused, with the same words |
| `on` | Sell Mac minutes in the paid plans | Need a paid plan, and a [build host](build-hosts.md) of yours with macOS |

A Mac that an Enterprise customer connects builds that customer's Apple targets with every value.

### Apple targets on Linux

NSGo from [nsgo#7692](https://github.com/nsgo-dev/nsgo/issues/7692) on builds and signs macOS, iOS and tvOS packages without a Mac. `LABIC_BUILD_APPLE_ON_LINUX` tries this for single workspaces: their Apple targets, except watchOS, run on the platform's Linux machines, at the price of Linux, with every value of `LABIC_BUILD_APPLE`. An app that requires an older NSGo fails there, as does one with widgets or other parts that only Xcode compiles. Apple's stores refuse iOS and tvOS packages made this way, so they are for direct downloads: an IPA needs an ad hoc profile that lists the devices.

## A server for packages only

`LABIC_JOBS_ENABLED=false` turns off everything for GitHub Actions jobs: the pages for runners, jobs and agents, their balance, and the API of agents. These addresses answer 404. Sign-in then leads to **Builds**, which shows three steps until the workspace has its first package. A server like this refuses to start with `LABIC_RUNNERS_FILE` or `LABIC_CLOUD_ENABLED`.

## Workspaces

The **Workspace** page creates team workspaces, invites members by GitHub user
name, sets roles and shows the audit log, which admins can export as CSV. Roles
are described in [`nsgo-cloud.md`](nsgo-cloud.md#workspaces-and-roles).

The database migration that adds workspaces moves builds and plans to each user's
personal workspace. It deletes signing secrets saved before it, because their
encryption is tied to the old owner; enter them again.

## Signing

Customers upload the credentials that [`cloud/signing.md`](cloud/signing.md) describes. The control plane records for each build whether it could sign and with what, and the machine reports the certificate that it reads from each package. The audit log lists the credentials that each build got.

Both images hold [jsign](https://ebourg.github.io/jsign/) and a Java runtime for it. They sign Windows packages with [Azure Artifact Signing](cloud/signing.md#sign-windows-packages-with-azure), through the command `nsgo-cloud-sign`. It takes the customer's access from the environment, so that no secret is in the arguments of a process. The machine must reach `login.microsoftonline.com`, the endpoint of the customer's region, both on port 443, and `timestamp.acs.microsoft.com` on port 80.

Unit tests cover the checks, the credentials that each target and channel gets, the branches and tags that may sign, the rotation, a stand-in for Cloud KMS, and the runner's commands against a stand-in for `security`. `scripts/ci-jsign.sh` signs a Windows program with the real jsign, against a stand-in for Azure. The end-to-end test uploads a generated Android keystore and Windows certificate through the form and compares them with the signers of the APK, the app bundle and the Windows installer. On a Mac it checks the ad hoc signature of an app without a certificate. No build has been signed with a real Apple certificate yet, with a Windows or Android certificate of a customer, or with a real Azure account, and no real KMS key has been used.

### Move to KMS

1. [Create the key](deploy.md#create-the-signing-key), set `LABIC_BUILD_KMS_KEY` and `GOOGLE_APPLICATION_CREDENTIALS`, and keep `LABIC_BUILD_SECRETS_KEY`. Restart. New credentials use KMS, and the old ones still open.
2. Run `labic-server rotate-secrets` with the same environment. It replaces each credential in one step, after it has opened the new form again. If it stops, every credential is still readable: run it again.
3. When `labic-server check` no longer warns about `signing credentials`, remove `LABIC_BUILD_SECRETS_KEY` and restart. Backups made before the move still need it.

KMS rotates its key by itself, and older versions of the key still open what they encrypted. Run `labic-server rotate-secrets` before you disable an old version. To move to another KMS key, set `LABIC_BUILD_KMS_KEY` to the new one and `LABIC_BUILD_KMS_OLD_KEYS` to the previous one, and do the same steps.

### Rotate the encryption key

Without KMS:

1. Set `LABIC_BUILD_SECRETS_KEY` to a new key and `LABIC_BUILD_SECRETS_OLD_KEYS` to the previous one. Several old keys are separated by spaces. Restart.
2. Run `labic-server rotate-secrets` with the same environment.
3. Remove `LABIC_BUILD_SECRETS_OLD_KEYS` and restart. Backups made before the rotation still need the old key.

The [runbook](runbook.md#replace-a-key) has the steps for the other keys.

## Limits

- Linux machines build `linux_x64`, `linux_arm64`, `windows_x64`,
  `windows_arm64`, `android_arm64` and `web`.
- macOS [build hosts](build-hosts.md) build `macos_universal`, `macos_arm64`,
  `macos_x64`, `ios`, `tvos` and `watchos`. These targets are offered once a
  macOS host is registered.
- **Package for: App store** runs `nsgo build -channel store`. Web has no store
  package.
- A build that finds no free machine within 6 hours ends without a charge.
- A build gets its commit with Git, with submodules and files in Git LFS, up to 8 GiB together with Git's own copy. It reads other private repositories only when an [admin allowed them](cloud/security.md#private-code-from-other-repositories), up to 20 for each repository. Repositories on other servers than GitHub are read only when they are public and use https.
- The machine runs the NSGo version that the app's `go.mod` requires. When the image has another one, the build compiles it first, from the caches of the image if that is `NSGO_EARLIER_VERSION` of `deploy/versions.env`. NSGo 0.6.0 is the oldest supported version, the first with `nsgo sign`, and the control plane refuses a build with an older one. An example in NSGo's own repository is built with the nsgo of the same commit.
- A build may upload 50 files of up to 1 GiB each, and 1 GiB in total on the free plan or 5 GiB on a paid one. The packages of a workspace and their downloads have [limits](#package-storage) too.
- The control plane and the build runner speak one version of their protocol. A runner of another version is refused with a message, so [update both together](deploy.md#upgrade).
- The newest 20,000 log lines are kept.
- Plans follow calendar months in UTC.

## Test

`scripts/ci-e2e.sh OUTPUT_DIR` creates an NSGo app, serves it from a stand-in for a private GitHub repository, builds it for Linux, Windows and Android in disposable containers, and downloads and checks the packages and their signers. The app needs a private Go module, a private submodule and a Go file in Git LFS. A second app requires an earlier NSGo, and a third one fails because nobody allowed its private submodule. The control plane restarts while the machine claims the build, uploads, and reports the end, and the build must succeed and be charged once. The packages go to a stand-in for the bucket. Tests with files in Git LFS need `git-lfs` and are skipped without it, except in CI. CI runs the script as `build-e2e` and keeps the packages and build pages as an artifact.
