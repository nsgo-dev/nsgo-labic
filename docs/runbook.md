# Runbook

What to do when NSGo Cloud fails. Commands assume the namespace `nsgo-cloud`; account names, contacts and who is on call belong in the private operations repository. Begin with these two:

```bash
kubectl -n nsgo-cloud logs deployment/labic --since=30m
kubectl -n nsgo-cloud exec deployment/labic -- labic-server check
```

`labic-server <command>` below means the second form. SQL runs with `kubectl cnpg psql -n nsgo-cloud labic-db -- labic`.

## The control plane is down

1. `kubectl -n nsgo-cloud get pods` and the log of the last pod (`logs --previous`) show the reason.

   | Log | Meaning |
   |-----|---------|
   | `LABIC_… is required` or `must …` | A setting is wrong. Fix the overlay |
   | `failed to connect` | The database is down, or the NetworkPolicy blocks it. See `kubectl cnpg status labic-db` |
   | `lost the database lock` | The connection to the database broke, for example in a failover. The next pod takes over by itself |
   | `waiting for another control plane to stop` | A second process uses the database. Find it by the query below |
   | `the database schema is newer` | An old image started after an upgrade. Deploy the newer one |

   ```sql
   select a.pid, a.client_addr, a.backend_start from pg_locks l join pg_stat_activity a using (pid)
   where l.locktype = 'advisory' and l.objid = 727002 and l.granted;
   ```

   A process that is gone loses the lock after 25 seconds. `select pg_terminate_backend(<pid>)` takes it away at once, which ends that process if it still runs.
2. Builds on machines go on without the control plane, and their machines repeat each request for 10 minutes. A build whose machine gave up in a longer outage counts as failed; give its credits back with `labic-server build-credits`.
3. A push that arrived during the outage started nothing. Redeliver the events under **Advanced** in the GitHub App. Pushes from before it start their builds by themselves. Events of GitHub Actions jobs [come again](jobs.md#lost-events) by themselves for six hours. Stripe sends its events again by itself.

## Builds do not start

1. The log names the cause after `launch build runner failed`, and `build machine has no place` the answer of each zone. `configuration refused` means a wrong setting or a project that is not ready: `403` a missing role or a disabled API, `404` a wrong zone, image or network. `quota exceeded` names one of the project's limits, and `out of capacity` a full zone; more zones in `LABIC_BUILD_GCP_ZONE` help. `labic-server check` tries the account, the machine type and the image.
2. Without errors, look for a pause, for a [used up budget](#the-build-budget-is-used-up) if only free builds wait, and compare the machines that still exist with `LABIC_BUILD_MAX_RUNNERS`:

   ```sql
   select reason, changed_at from build_pause where reason <> '';
   select m.name, m.zone, m.created_at, m.launched_at, b.status from build_machines m join builds b on b.id = m.build_id where m.deleted_at is null;
   ```

3. macOS builds wait for a [build host](build-hosts.md). `labic-server build-host` lists when each was last seen.
4. `a build machine did not claim its build` means that machines start but do not reach the control plane: a broken image, a closed network or a wrong `LABIC_BUILD_RUNNER_URL`. Read `gcloud compute instances get-serial-port-output <name> --zone=<zone>` while the next one boots. After three such machines, a build ends without a charge, and its owner has to start it again. `a build machine speaks another protocol` means that the machine image and the control plane are of different releases: [update both](deploy.md#upgrade). When a new machine image is to blame, [go back to the previous one](builds.md#image). `prepare build failed` names what the control plane could not get for a build, such as a repository token or a signing credential.
5. `maintenance builds failed` names in `pass` what stands still: `check` ends builds that take too long and replaces machines, `release` and `sweep` delete machines, `retention` deletes old packages and logs, and `exits` deletes what is left of deleted workspaces and accounts. The error is almost always from the database or the package store. New builds start without them.
6. A build that waits says on its page what it waits for. Builds of workspaces that use all of their plan, and those that wait for paused signing, need nothing from you.

Builds wait through an outage and start by themselves afterwards. A queued build ends without a charge after 6 hours. For a longer repair, or to stop all new machines at once, use `labic-server pause --reason "<text>"`: the wait then has no end until `labic-server resume`. Builds that have a machine go on.

## Background work panics

`background work panicked` is a bug. The process goes on, and the log holds the place in `stack`; `work` names what broke off. The next run of that work starts as usual, and a build whose launch broke off gets another machine after 10 minutes.

1. Report the stack with the version of the server.
2. If it comes back at every run, find what is special about the build or workspace that the lines before it name, and suspend that workspace or cancel the build until the fix is there.

## The build budget is used up

The log names the day or month, what the machines cost and the budget. New free builds are refused with the day when they start again, and queued ones wait. Paid builds go on, also beyond the budget.

1. Find who and what used the machines: `labic-server cost` for the month, which leaves out deleted workspaces, and `labic-server build-activity --days 1`.
2. Suspend a workspace that abuses the service, see [below](#a-workspace-is-abused). Builds that are stuck show up as machines that are not deleted: `select m.name, m.created_at from build_machines m where m.deleted_at is null order by m.created_at;`.
3. If the use is real, raise `LABIC_BUILD_DAILY_BUDGET_USD` or `LABIC_BUILD_MONTHLY_BUDGET_USD` and restart, or wait for the next day or month in UTC.

After a restart, the control plane reports the same day or month once more.

## Pushes start no builds

1. **Triggers** in the workspace lists refused pushes with the reason. For all workspaces, and for pushes that wait for GitHub:

   ```sql
   select created_at, workspace_id, repository, ref, target, reason from trigger_runs where build_id is null order by created_at desc limit 20;
   select delivery_id, full_name, ref, received_at, attempts, next_attempt_at from push_events;
   ```

2. A push that is in neither list did not arrive or matched no trigger. Look for it under **Advanced** in the GitHub App, and redeliver it if it failed.
3. `build on push failed and will be tried again` names the cause. It is tried for 6 hours.
4. `outbox failed` names the step that stands still: pushes, commit statuses, notifications or mail. The error is almost always from the database.
5. `set commit status failed` with `given_up=true` and a 403 or 404 means that an installation has not accepted the permission **Commit statuses: read and write**.

## Members get no mail

1. `labic-server check` signs in to the mail server. A timeout there means that the NetworkPolicy blocks the port; see [`deploy.md`](deploy.md#prepare-the-overlay).
2. `send notification failed` holds the server's answer and the id of the message, never the address. Messages are tried for 24 hours, and not again after an answer of 5xx.

   ```sql
   select id, event, attempts, created_at, next_attempt_at, sent_at from notifications order by id desc limit 20;
   ```

3. `send email code failed` means that a member could not confirm an address.
4. A provider that reports complaints or bounces for an address: delete it with `delete from user_emails where address = '<address>'`. The member can enter another one.

## A machine is not destroyed

Compute Engine deletes every running machine by itself, 30 minutes after the limit of its build or 15 minutes after that of its job, so a leak is bounded. Until then it costs money and can run a customer's code.

1. Find the machines and compare them with the open builds. The name holds the build's id: `labic-build-<id>-<suffix>`.

   ```bash
   gcloud compute instances list --project=<project> --filter='labels.managed-by=labic-builds'
   ```

   [On-demand machines](on-demand-runners.md) have the label `managed-by=labic-runners` and are in the table `runner_machines`, where `instance_deleted_at` is null while the instance exists.
2. In `build_machines`, `deleted_at` is null while a machine can exist. `deleting a build machine that nothing needs` in the log is a leftover that the control plane found by its labels, and needs no action when it happens once.
3. Fix the cause that the log names after `destroy build runner failed` or `delete runner machine failed`. The control plane tries again every minute.
4. Delete a machine whose build or job has ended by hand if the cause takes longer: `gcloud compute instances delete <name> --zone=<zone>`. The control plane accepts that it is gone.

## Jobs wait for a machine

1. The log names the cause after `launch runner machine failed`. `out of capacity` and `quota exceeded` pass by themselves or need another zone or machine type in the class. `configuration refused` is a wrong setting or a missing role. `labic-server check` tries the account, the machine types and the images. `reason=github_refused` is about the App: a permission that the owner has not accepted, or an organization that forbids runners of its repositories.
2. After `a runner did not come online`, read the output of the startup script while the next machine boots: `gcloud compute instances get-serial-port-output <name> --zone=<zone>`.
3. Without errors, the machines may be at their limit. Compare them with `max_machines`:

   ```sql
   select class, state, count(*) from runner_machines where instance_deleted_at is null group by class, state;
   ```

4. A job that is not on the Jobs page was never announced. Lost events [come again](jobs.md#lost-events) by themselves for six hours, and `maintenance webhook redelivery failed` in the log says why they do not. For an older job, redeliver its event under **Advanced** in the GitHub App, or start it again. Under **Ignored jobs**, the dashboard gives the reason why nothing runs a job.

To stop all on-demand machines, remove the accounts from the runners file and restart. Jobs that run go on.

## Packages cannot be stored

A machine tries to store its package for 10 minutes. After that the build ends as a platform fault and costs nothing, but its owner has to start it again. The log has the cause after `store package failed`.

1. `labic-server check` stores a file in the bucket the way a machine does and names the answer: `403` for a wrong key or one that may not write, read, delete and list, `404` for a wrong address.
2. If the check passes and packages still do not arrive, the machines do not reach the bucket. They need its address on port 443.
3. Without a bucket, packages pass the control plane. `no space left on device`, or a pod that was evicted, means that the volume `packages` is full. If only large packages fail, the proxy in front refuses their size; see [`deploy.md`](deploy.md#connect-the-public-address).

## A charge is wrong

1. Compare the workspace's **Billing** page with the customer in Stripe.
2. Fix the cause that the log names, then send the event again from Stripe's Dashboard. That is safe: the control plane reads the current state from Stripe, and never adds the same credits twice.

   | Log | Cause |
   |-----|-------|
   | `has no known price` | The price is missing in `LABIC_STRIPE_PRICE_…` |
   | `unknown customer` | The customer belongs to another deployment or database |
   | `several subscriptions` | Cancel all but one in Stripe |
   | `possibly fraudulent payment` | A person decides: a refund now can prevent a dispute |

3. Correct credits with `labic-server build-credits --workspace <id> --credits <n> --reason "<text>"`. The customer sees the text. Refund money in Stripe; that takes purchased credits back by itself.

## A workspace is abused

```bash
labic-server build-activity --days 1
labic-server suspend --workspace <id> --reason "<text>"
```

A suspension ends open builds within a minute and destroys their machines. The customer sees the text. Members can still read builds and download packages. `--lift` undoes it.

## A customer asks to delete their data

Owners delete a workspace on its page, and people delete their account under **Account**. Send them there first: signing in proves who they are. Do it for them only when they cannot sign in or the workspace is suspended, and make sure that the request comes from the owner of the GitHub account, for example with a comment on an issue.

1. If the workspace has a subscription, cancel it in Stripe immediately, not at the end of the period, and decide about a refund. Stripe keeps the invoices and the card data.
2. Look at what would go. Without `--confirm`, nothing is deleted:

   ```bash
   labic-server delete --login <login>       # the account with its personal workspace
   labic-server delete --workspace <id>      # a team
   ```

   The command refuses an account that is the only owner of a team, and names the team. Delete that team too, or let the customer make someone else an owner.
3. Run it again with `--confirm <login>` or `--confirm "<name of the team>"`. It ends all access and deletes credentials and triggers at once. The running control plane stops the builds within a minute.
4. The control plane deletes packages, logs, builds and the audit log about an hour later, and gives the authorization on GitHub back. This lists what it still has to finish, and is empty after a few hours:

   ```sql
   select 'workspace' as kind, id, deleted_at from workspaces where deleted_at is not null and purged_at is null
   union all
   select 'account', id, deleted_at from users where deleted_at is not null and purged_at is null
   order by deleted_at;
   ```

   A deletion that does not end logs `delete the rest of a workspace failed` with its reason in every pass. It goes on by itself when the reason is gone.
5. Take the login out of `LABIC_SIGNUP_ALLOWLIST`, and ask the customer to uninstall the GitHub App, which removes its repositories here.

[What stays](cloud/security.md#what-stays-after-a-deletion) is written for customers. Backups hold the data until their retention ends, 14 days in the example. After a restore, delete everything again that was deleted since the backup. The log of the control plane has a line `a workspace was deleted` or `an account was deleted` with the id of the workspace for each deletion on the pages, and `labic-server delete --workspace <id>` names the login of a personal one. Add the requests that you handled yourself.

**A payment after a deletion.** A checkout that was open during the deletion can still complete. The control plane cancels its subscription and logs `cancelled a subscription of a deleted workspace`. Prepaid credits that were paid that way log `credits were bought for a deleted workspace`. Nothing is paid back automatically: refund the payment in Stripe.

## Replace a key

Do this at intervals, when someone leaves who knew a key, and at once after a leak. After changing a Secret, restart the server: `kubectl -n nsgo-cloud rollout restart deployment/labic`. With these steps nobody is signed out and no event is lost.

| Key | Steps |
|-----|-------|
| `LABIC_SECRET_KEY` | 1. Set a new one, put the previous one into `LABIC_SECRET_OLD_KEYS`, and restart. 2. Run `labic-server rotate-secrets`. 3. Remove `LABIC_SECRET_OLD_KEYS` and restart. New values use only the new key from step 1 on. People who used their free builds and deleted their account this month can have free builds again, because that record is a hash made with the old key |
| GitHub webhook secret | 1. Set `LABIC_GITHUB_WEBHOOK_SECRET` to a new one, put the previous one into `LABIC_GITHUB_WEBHOOK_OLD_SECRETS`, and restart. 2. Enter the new one in the App's settings. 3. When **Advanced** there shows new deliveries with an answer of 202, remove `LABIC_GITHUB_WEBHOOK_OLD_SECRETS` and restart |
| GitHub App private key | Generate a second one in the App's settings, deploy it, then delete the first. Both work until then |
| GitHub client secret | The same: generate, deploy, delete |
| Bucket key | Create a second one with the same rights, deploy it, run `labic-server check`, then delete the first |
| Stripe key | Roll it in the Dashboard and let the previous one live for a day. Deploy the new one and run `labic-server check` |
| Stripe webhook secret | Roll it in the Dashboard and let the previous one live for a day. Stripe signs with both, so deploy the new one within that day |
| Password of the mail server | Create a second one at the provider, deploy it, run `labic-server check`, then delete the first |
| Launcher's service account key, and those of [on-demand runners](on-demand-runners.md) | `gcloud iam service-accounts keys create`, deploy it, run `labic-server check`, then `gcloud iam service-accounts keys delete` with the first |
| Credential for the signing key, `kms.json` | The same. A control plane on a virtual machine of Google Cloud, or with workload identity federation, [needs no such key](deploy.md#create-the-signing-key): prefer that |
| Signing key in KMS, or `LABIC_BUILD_SECRETS_KEY` | [Move to another KMS key](builds.md#move-to-kms), or [rotate the encryption key](builds.md#rotate-the-encryption-key) |

`labic-server rotate-secrets` can run while the server does, and again after a failure. Backups from before a rotation need the old key, so keep it with them.

## A key leaked

Replace the key first, with the [steps above](#replace-a-key) but without a pause between them: make the old key useless at its issuer at once, and leave an old webhook secret out of the settings. Then look for damage.

| Key | Replace it | Damage |
|-----|------------|--------|
| GitHub App private key | Generate a new one in the App's settings, deploy it, then delete the old one | It can read every connected repository. Tell the customers |
| GitHub client or webhook secret | Generate a new one in the App's settings and deploy it | A webhook secret can start builds of configured triggers |
| Launcher's service account key | Create a new key, deploy it, then delete the old one with `gcloud iam service-accounts keys delete` | It can create and read machines in the build project |
| Bucket key | Create a new one, deploy it, then delete the old one | It can read every package |
| Stripe key | Roll it in the Dashboard | Review the account's log |
| `LABIC_SECRET_KEY` | [Replace it](#replace-a-key), with the old one in `LABIC_SECRET_OLD_KEYS` until `labic-server rotate-secrets` has run. Then sign everyone out with `delete from sessions`, which gives them new GitHub tokens | With a copy of the database, it opens users' GitHub tokens |
| Credential for the signing key, `kms.json` | Create a new key of the service account, deploy it, then delete the old one with `gcloud iam service-accounts keys delete`. Compare the audit log of Cloud KMS with the builds that signed | With a copy of the database, it opens every signing credential until it is deleted. If the log shows foreign use, customers must revoke their certificates and keys: tell them at once |
| `LABIC_BUILD_SECRETS_KEY` | [Rotate it](builds.md#rotate-the-encryption-key) | With a copy of the database, it opens every signing credential. Customers must then revoke their certificates and keys: tell them at once |
| Password of the mail server | Create a new one at the provider, deploy it, then delete the old one | It can send mail in your name. Review the provider's log |
| Database password | Change it with `alter role`, and update the Secret `labic-db-app` | Everything in the database |

If a customer's own credential appears in a build log, ask the customer to revoke it: logs stay until the plan's retention ends.

## Restore the database

A restore puts back the state of a moment. Builds, credits and settings after it are lost.

1. Stop the control plane: pause automated sync in Argo CD, then `kubectl -n nsgo-cloud scale deployment/labic --replicas=0`.
2. Keep what is left. If the old database still answers, take a last backup.
3. Delete the Cluster `labic-db`, and create it again from the archive. Leave `targetTime` out for the newest state. The new archive needs a name of its own, because PostgreSQL refuses to write into an old one:

   ```yaml
   apiVersion: postgresql.cnpg.io/v1
   kind: Cluster
   metadata:
     name: labic-db
   spec:
     instances: 2
     imageName: ghcr.io/cloudnative-pg/postgresql:18
     storage:
       size: 20Gi
     bootstrap:
       recovery:
         source: origin
         database: labic
         owner: labic
         recoveryTarget:
           targetTime: "2027-01-31 12:00:00+00"
     externalClusters:
       - name: origin
         plugin:
           name: barman-cloud.cloudnative-pg.io
           parameters:
             barmanObjectName: labic-db
             serverName: labic-db
     plugins:
       - name: barman-cloud.cloudnative-pg.io
         isWALArchiver: true
         parameters:
           barmanObjectName: labic-db
           serverName: labic-db-2
   ```

4. Start the control plane with the version that made the backup, or a newer one, and run `labic-server check`. `signing credentials` must be `ok`; after a rotation, an old backup also needs the old key in `LABIC_BUILD_SECRETS_OLD_KEYS`, and one from before the move to KMS needs `LABIC_BUILD_SECRETS_KEY`.
5. Delete the build machines that the restored database does not know; see [above](#a-machine-is-not-destroyed).
6. Send the Stripe events since the backup again, so that plans and purchased credits are right.
7. Tell customers which hours are missing.
