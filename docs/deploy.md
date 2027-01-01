# Deploy NSGo Cloud

Operator guide for a production control plane on Kubernetes. The manifests in `deploy/k8s/base` are the same for everyone. Everything that belongs to one deployment (accounts, addresses, credentials, invited people) stays in a private overlay, which starts as a copy of `deploy/k8s/example`.

| Part | Provided by |
|------|-------------|
| Control plane | `ghcr.io/nsgo-dev/nsgo-labic`, one pod |
| Database | PostgreSQL, for example from CloudNativePG |
| Packages | A private bucket with the S3 API |
| Build machines | A dedicated GCP project, see [`builds.md`](builds.md#gcp-launcher) |
| HTTPS | A tunnel or ingress controller in the cluster |

## One process

One control plane process owns a database. It holds a PostgreSQL session lock for as long as it runs. A second process waits for the lock and serves nothing, and a process that loses the lock ends at once.

- `LABIC_DATABASE_URL` must be a direct connection, such as the `-rw` service of CloudNativePG. A pooler in transaction mode breaks the lock.
- The Deployment uses `Recreate`, so every update is a short pause. Builds go on: a machine that asks for its build tries again for 5 minutes, and one that sends logs, packages or its result for 10 minutes. Before it stops, the server also waits up to `LABIC_BUILD_DRAIN_TIMEOUT` for packages that it is receiving or checking. For a longer pause, or before a release that changes the [runner protocol](#upgrade), run `labic-server pause --reason "<text>"`, wait until this is 0, and run `labic-server resume` afterwards:

  ```sql
  select count(*) from builds where status in ('launching', 'running');
  ```

## Register the GitHub App

Register an App for builds only, in the organization that runs the service. Do not reuse an App that serves Labic runners, because that one can administer repositories.

| Setting | Value |
|---------|-------|
| Callback URL | `<base-url>/auth/callback` |
| Setup URL | `<base-url>/setup`, with **Redirect on update** |
| Webhook URL | `<base-url>/api/v1/github/webhook`, with SSL verification |
| Webhook secret | `openssl rand -hex 32` |
| Repository permissions | **Metadata: read**, **Contents: read**, **Commit statuses: read and write** |
| Events | **Push**, **Repository** |
| Installable by | Any account |

Commit statuses are the only thing the App writes. Leave the permission out if `LABIC_BUILD_COMMIT_STATUS` is off.

## Create the signing key

Signing credentials are encrypted with a key of Google Cloud KMS. Whoever has the settings and a copy of the database still needs the service to open one. The service can log each use, and access to it can be taken away. Use a project apart from the build machines, because their launcher must not reach the key. A key cannot move to another location or project, so choose both first, with a location near the control plane: a build that signs makes one call for each of its credentials before it starts.

```bash
gcloud config set project <key-project>
gcloud services enable cloudkms.googleapis.com
gcloud kms keyrings create nsgo-cloud --location=<location>
gcloud kms keys create signing --keyring=nsgo-cloud --location=<location> --purpose=encryption \
  --rotation-period=90d --next-rotation-time=<date>
gcloud iam service-accounts create nsgo-cloud-signing
gcloud kms keys add-iam-policy-binding signing --keyring=nsgo-cloud --location=<location> \
  --member=serviceAccount:nsgo-cloud-signing@<key-project>.iam.gserviceaccount.com \
  --role=roles/cloudkms.cryptoKeyEncrypterDecrypter
gcloud iam service-accounts keys create kms.json \
  --iam-account=nsgo-cloud-signing@<key-project>.iam.gserviceaccount.com
```

| Setting | Value |
|---------|-------|
| `LABIC_BUILD_KMS_KEY` | `projects/<key-project>/locations/<location>/keyRings/nsgo-cloud/cryptoKeys/signing` |
| `GOOGLE_APPLICATION_CREDENTIALS` | `/run/secrets/labic/kms.json`. A configuration for workload identity federation works too and holds no private key. On a virtual machine of Google Cloud, leave it out and give the machine the service account: then no key exists that can leak |

- The role on this one key is all that the account needs. Never give it to the launcher's account.
- Turn on Data Access audit logs of Cloud KMS in the project, for reads and writes. They are off by default, and without them nothing records who opened a credential.
- Never destroy a version of the key while a credential or a backup that you keep needs it.
- While KMS does not answer, uploads of credentials fail, and builds that sign do not start: their machines ask again, and the build ends without a charge after the third one. Everything else works, and the control plane starts.

With the gcp launcher, the server refuses to start without the key unless `LABIC_BUILD_ALLOW_LOCAL_KEY=true`, which leaves `LABIC_BUILD_SECRETS_KEY` as the only protection. A control plane without builds, such as one for on-demand runners, needs neither. An existing deployment [moves to KMS](builds.md#move-to-kms) without losing credentials.

## Prepare the overlay

1. Copy `deploy/k8s/example` to a private repository. Point it at the base of a release, and pin the image by the digest that the **Image** workflow prints for the same tag:

   ```yaml
   resources:
     - https://github.com/nsgo-dev/nsgo-labic//deploy/k8s/base?ref=v0.1.0
     - database.yaml
   images:
     - name: ghcr.io/nsgo-dev/nsgo-labic
       digest: sha256:<digest>
   ```

   GitHub creates the package as private. Make it public once in the package settings, or give the cluster a pull secret.
2. Set your values in `settings.env`. Every setting is described in [`builds.md`](builds.md#settings) and the [README](../README.md#configuration). The site needs a support address, and the addresses and the version of your terms and privacy policy.
3. Create the Secrets. Keep them out of Git, or encrypt them with a tool such as Sealed Secrets or SOPS.

   | Secret | Keys |
   |--------|------|
   | `labic` | The names in `deploy/k8s/example/secret.env`, the [Stripe settings](builds.md#payments-through-stripe) if plans are sold, the [mail settings](builds.md#notifications) if members get notifications, and the [keys for phones](builds.md#messages-to-phones) if the phone app gets them |
   | `labic-files` | `github-app.pem`, the App's private key, `gcp.json`, the launcher's service account key, and `kms.json`, the credential for the [signing key](#create-the-signing-key) |
   | `labic-db-app` | `uri`. CloudNativePG creates it; for any other database, create it yourself |
   | `labic-db-backup` | `ACCESS_KEY_ID` and `SECRET_ACCESS_KEY` of the backup bucket |

   ```bash
   kubectl -n nsgo-cloud create secret generic labic --from-env-file=secret.env
   kubectl -n nsgo-cloud create secret generic labic-files --from-file=github-app.pem --from-file=gcp.json --from-file=kms.json
   ```

   A changed Secret does not restart the pod: run `kubectl -n nsgo-cloud rollout restart deployment/labic`. A changed setting does.
4. Store `LABIC_SECRET_KEY` in a place of its own as well, apart from the database backups. Do the same with `LABIC_BUILD_SECRETS_KEY` if you ever used one: a backup with credentials that it encrypts has lost them without the key, and both together expose them all.
5. Label the namespace of the tunnel or ingress controller. The NetworkPolicy lets nothing else reach the server:

   ```bash
   kubectl label namespace <proxy-namespace> labic.nsgo.dev/proxy=true
   ```

   The component `deploy/k8s/metrics` in the example opens a second port to the namespace of Prometheus, with the label `labic.nsgo.dev/monitoring=true`. Pin it to the same tag as the base, or remove it if you have no Prometheus.

6. Apply the overlay, for example as an Argo CD `Application` with the option `CreateNamespace=true`.

The policy only opens port 443 to public addresses and port 5432 to the pods of `labic-db`. A database outside the cluster needs one more egress rule, and so does a mail server. Policies add up, so the overlay gets one of its own:

```yaml
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata:
  name: labic-mail
spec:
  podSelector:
    matchLabels: {app.kubernetes.io/name: labic}
  policyTypes: [Egress]
  egress:
    - to:
        - ipBlock:
            cidr: 0.0.0.0/0
            except: [10.0.0.0/8, 100.64.0.0/10, 169.254.0.0/16, 172.16.0.0/12, 192.168.0.0/16]
      ports:
        - port: 587
```

To run [on-demand runners](on-demand-runners.md), add `runners.json` and the keys that it names to the Secret `labic-files`, and set `LABIC_RUNNERS_FILE=/run/secrets/labic/runners.json`. They need an App with other permissions than builds, so give them an overlay of their own with another namespace, database and address, and `LABIC_BUILDS_ENABLED=false`. Remove `LABIC_JOBS_ENABLED=false` from that copy. It needs no support address, terms or privacy policy.

## Connect the public address

Point the public host name at the Service `labic`, port 80. For a Cloudflare tunnel, the service of the host name is `http://labic.nsgo-cloud.svc.cluster.local:80`.

- **Client addresses.** `LABIC_TRUSTED_PROXIES` names the network of the proxies, usually the pod network of the cluster. From these peers, the server takes the last address in `X-Forwarded-For` that is not a proxy. It ignores the header from everyone else. An ingress controller between the tunnel and the server must keep the header that it receives from the tunnel.
- **Size of packages.** With a bucket, build machines send packages straight to it, and only small requests pass the proxy. Without one, each package of up to 1 GiB passes the public address, where Cloudflare allows 100 MB on its Free and Pro plans. A larger package then fails unless `LABIC_BUILD_RUNNER_URL` names an https address without that limit.
- **No challenges.** GitHub, Stripe and the runners cannot pass a login page or a browser check. Exempt `/api/`.

The server sends `Strict-Transport-Security` when `LABIC_BASE_URL` is https.

## Check the deployment

```bash
kubectl -n nsgo-cloud exec deployment/labic -- labic-server check
```

The command uses the settings of the pod and prints one line for each result. `FAIL` makes it exit with an error, and `warn` is for you to judge. It never prints a secret.

| Line | What it tries |
|------|---------------|
| `public address` | `<base-url>/healthz` answers |
| `database` | TLS, and a schema that this version knows |
| `signing key` | KMS encrypts a value and decrypts it again |
| `signing credentials` | The keys open every stored credential. Warns while `LABIC_BUILD_SECRETS_KEY` still protects some next to KMS |
| `session key`, `GitHub webhook` | Warns while the settings hold an old key, see [replace a key](runbook.md#replace-a-key) |
| `GitHub App`, `GitHub webhook` | Names each missing permission and event, and compares the App and the webhook address with the settings |
| `package directory`, `package store` | Stores a small file the way a build machine does, links and deletes it. Warns when the bucket takes a file with a wrong SHA-256, because the control plane then [reads every package](builds.md#package-storage) |
| `build machines` | The service account works, and the machine type and the image exist. It does not create a machine |
| `runners <label>` | For each class of on-demand machines: the service account works, and every machine type and the image exist |
| `Stripe prices`, `Stripe webhook` | The prices are active and charge the amount, currency and period that the pages show, and each needed event reaches the endpoint |
| `mail` | The mail server offers TLS and accepts the sign-in. It sends nothing. Warns when no server is set |

Then start a build of a small app on every target that you offer.

If the server does not start, its log names the wrong setting. With `LABIC_BUILD_SITE` it refuses the docker launcher, addresses without https, and a missing support address, address of the terms or the privacy policy, or version of them.

## Invite people to the beta

The base sets `LABIC_EDITION=official`, which keeps the service closed. With `community`, every GitHub account can sign in and use the free plan. Put yourself in `LABIC_SIGNUP_ALLOWLIST` and admit others without a new rollout:

```bash
kubectl -n nsgo-cloud exec deployment/labic -- labic-server allow --login <github-login> --note "<why>"
```

People whom a customer invites to a team can sign in as well. `--revoke` keeps an account out, see [who may sign in](../README.md#who-may-sign-in).

## Back up

The example archives the write-ahead log all the time and takes a full backup every day, kept for 14 days, in a bucket that the control plane has no key for. `labic-server export` is not a backup: it has no workspaces, plans, builds, credits or signing credentials.

Run a restore drill before the first customer, and after each PostgreSQL upgrade:

1. Create a second Cluster `labic-db-drill` from the backup, as in [the runbook](runbook.md#restore-the-database), without a WAL archive of its own.
2. Run the check against it. The Job gets the pod's settings and the restored database:

   ```yaml
   apiVersion: batch/v1
   kind: Job
   metadata:
     name: labic-restore-drill
   spec:
     backoffLimit: 0
     template:
       spec:
         restartPolicy: Never
         enableServiceLinks: false
         securityContext: {runAsNonRoot: true, runAsUser: 65532, fsGroup: 65532}
         containers:
           - name: check
             image: ghcr.io/nsgo-dev/nsgo-labic@sha256:<digest>
             args: [check]
             envFrom:
               - configMapRef: {name: labic-<hash>}
               - secretRef: {name: labic}
             env:
               - name: LABIC_DATABASE_URL
                 valueFrom: {secretKeyRef: {name: labic-db-drill-app, key: uri}}
             volumeMounts:
               - {name: packages, mountPath: /var/lib/labic/packages}
               - {name: files, mountPath: /run/secrets/labic, readOnly: true}
         volumes:
           - {name: packages, emptyDir: {}}
           - {name: files, secret: {secretName: labic-files}}
   ```

3. `database` and `signing credentials` must be `ok`. Compare the newest rows of `builds` with production, write down how long the restore took, and delete the Job and the second Cluster.

## Watch

- Let a service outside the cluster request `<base-url>/healthz` every minute. It answers `ok` only while the database works. This is the only alert that still arrives when the cluster is down.
- `deploy/k8s/base/alerts.yaml` holds alert rules for Loki, on log messages of the container `labic-server`. They are in the ConfigMap `labic-alerts` with the label `loki_rule`, which the rule sidecar of Loki's Helm chart looks for. By default it looks only in its own namespace: set `sidecar.rules.searchNamespace: ALL`, and `sidecar.rules.folder` to the folder of the tenant, `/rules/fake` when Loki has no tenants. For another log system, copy the messages.
- **Metrics.** With `LABIC_METRICS_LISTEN=:9090`, the control plane answers Prometheus at `/metrics` on that port, without a sign-in. It must not be the port of `LABIC_LISTEN`, and the public address must not lead to it. [`deploy/prometheus`](../deploy/prometheus) holds alert rules and an example of the scrape configuration. The numbers name systems, plans, states and parts of the service, and never a workspace, a repository or a person.
- **Structured logs.** `LABIC_LOG_FORMAT=json` writes one JSON object for each line, and `text` the same as `key=value`. Both add a line for every request with its route, status and time, but not its address, and an id that the answer has in `X-Request-Id` and API errors in `request_id`. Lines about a build have its number in `build`. Query strings, tokens, cookies and signatures are cut out of every line, also inside the errors of GitHub, the bucket and Google Cloud. Without the setting, the log has its old format and no lines for requests.
- Each alert links to its section of [the runbook](runbook.md).

The Deployment has three probes:

| Probe | Path | It fails |
|-------|------|----------|
| Startup | `/healthz` | Until the previous process has given up the database and this one has migrated it |
| Readiness | `/readyz` | Until the database has answered once, while the process stops, and after the database was away for two minutes. A shorter failure changes nothing: this process is the only one, and its error pages say more than those of a proxy without a server |
| Liveness | `/static/favicon.svg` | Only when the process does not answer at all. A restart brings no database back |

An image from before `/readyz` never becomes ready with this base, so take the base and the image from the same release.

## Upgrade

1. Compare `internal/store/migrations` of both tags to see which migrations the new version brings.
2. If there are any, take a backup first: `kubectl cnpg backup labic-db --method plugin --plugin-name barman-cloud.cloudnative-pg.io`.
3. Change the tag of the base and the digest of the image in the overlay.
4. If the release changes the runner protocol, `Protocol` in `internal/buildrunner/protocol.go`, publish the [machine image](builds.md#image) and make the images of [build hosts](build-hosts.md#mac-image) from the same tag first. The machine image gets a family of its own, so change `LABIC_BUILD_GCP_IMAGE` in the overlay too: the server does not start with the family of another protocol. Pause builds and wait until none runs, as [above](#one-process), change the images of the hosts together with the server, and resume. A machine of another version is refused, and its build ends without a charge after the third one. If only the contents of the image change, such as `deploy/versions.env`, publish a new one too: the control plane counts on what it holds, for example to sign with Azure.
5. Run `labic-server check` again.

The new version migrates when it starts. The old version then refuses the database, so going back means [restoring the backup](runbook.md#restore-the-database); fix forward when you can.

For contributors: a migration first adds what the new version needs. A later release removes what no version uses any more.

## Publish an image

Push a version tag on a commit of `main`:

```bash
git tag v0.1.0 && git push origin v0.1.0
```

`.github/workflows/image.yml` builds the image for amd64 and arm64, pushes it to GHCR, and prints the digest in the summary of the run. Deploy the digest, because a tag can be moved.
