# On-demand runners

The control plane can start a Compute Engine machine for each queued GitHub Actions job and delete it when the job ends. No host waits between jobs, and no job sees what another one left. The operator pays for the machines, so only the GitHub accounts on a list may use them.

A workflow asks for a machine with the label of a class, alone or beside `self-hosted`:

```yaml
runs-on: example-linux
```

## Set up

1. Give the GitHub App the repository permissions **Metadata: read**, **Administration: read and write** and **Actions: read**, and the events **Workflow job** and **Repository**. Administration registers and removes the runners. Every owner of an installation must accept a new permission. An App that also serves builds for customers would ask all of them for Administration, so run a second control plane with its own App and database for runners in that case.
2. In each Google Cloud project, create the closed network with `deploy/gcp-network.sh <project> <region> labic-runners`. Do not put anything else in these projects, and keep secrets out of their project metadata.
3. Create a service account for each project and give it these roles, then download its key:

   | Role | On | For |
   |------|----|-----|
   | `roles/compute.instanceAdmin.v1` | the project of the class | Creating, listing and deleting machines |
   | `roles/compute.imageUser` | the project of the image, when it is another one | Starting a machine from that image |

   It needs no `roles/iam.serviceAccountUser`, because the machines have no service account.
4. Write the runners file, set `LABIC_RUNNERS_FILE` to its path, and run `labic-server check`. It names a missing permission, machine type or image.
5. Someone who can read the repositories signs in to the control plane and connects the installation. Their account owns the jobs and sees the machines. New repositories appear after **Refresh repositories**.

A change of the file takes effect at the next start. Machines that run keep running over a restart.

## The runners file

`deploy/k8s/example/runners.json` has four classes: Linux in two projects, Windows, and Linux with nested virtualization for Android emulators. The server refuses to start when a field is wrong or unknown, and names it.

| Field | Meaning |
|-------|---------|
| `deployment` | Name of this control plane on its machines: up to 63 lowercase letters, digits, `-` and `_`. Two control planes must never share one in the same project, because each deletes the machines that it does not know |
| `accounts` | GitHub users and organizations whose repositories may use the machines. Nobody may when it is empty |
| `max_machines` | Most machines of all classes at once. No limit without it |
| `classes` | The kinds of machines |

A class has these fields:

| Field | Meaning |
|-------|---------|
| `label` | Unique `runs-on` label: lowercase letters, digits and `-` |
| `os`, `arch` | `linux` or `windows`, `x64` or `arm64` |
| `project`, `credentials_file` | Google Cloud project, and the path of the service account key |
| `zones`, `machine_types` | Tried in order: every type in the first zone, then in the next |
| `image` | `projects/<project>/global/images/<name>` or `…/images/family/<family>`, also of another project |
| `disk_gb`, `disk_type` | Boot disk, at least as large as the image. The type is `pd-balanced` without one |
| `spot` | Cheaper machines that Compute Engine can take back |
| `network`, `subnet` | The network of `deploy/gcp-network.sh`. The subnet needs the same name in the region of every zone |
| `public_address` | Gives each machine an address of its own for outgoing traffic, see [Internet access](#internet-access). Off without it |
| `nested_virtualization` | Lets a Linux job use `/dev/kvm`. The machine type must support it |
| `sudo` | Administrator rights for jobs, see [Isolation](#isolation) |
| `interactive` | Runs Windows jobs on a desktop, see [Images](#images) |
| `max_minutes` | Longest time from the start of the machine to the end of its job, up to 7200. The machine deletes itself 15 minutes later |
| `max_machines` | Most machines of the class at once |

Several classes can use one project, and several projects one image. To spread jobs over projects, give each project a class of its own.

## Isolation

Jobs of public repositories include code from forks. Everyone who can open a pull request can run code on these machines and use them up to the limits, unless the repository requires approval for workflows from forks. Set that under **Settings → Actions → General**.

- Each machine runs one job and is deleted. Its runner is registered for one repository and one job.
- Machines have no service account and no SSH keys of the project, and a public address only when their class asks for one. On the network of `deploy/gcp-network.sh` they cannot reach each other or other private addresses, and nothing can connect to them, whether they have a public address or not.
- The runner's configuration comes through the metadata server, which only root and SYSTEM can reach. The runner removes it from its environment before the job starts.
- The runner keeps its own credentials in its directory while it runs, as every self-hosted runner does, and a job can read them. They are worth nothing after the job, because GitHub removes the runner.

`sudo: true` gives jobs what GitHub's own machines give: `sudo` without a password on Linux, with membership in the `docker` group when the image has Docker, and an administrator on Windows. Such a job can open the way to the metadata server again, and a container reaches it without that. It finds the startup script with the configuration of its own runner, which is already used, and the metadata of the project. There is no token to find, because the machine has no service account. That is why the project metadata must hold no secrets. Leave `sudo` out for jobs that do not install packages.

## Internet access

Machines reach the internet through the Cloud NAT of the network, on ports 80 and 443. Cloud NAT costs $0.045 for each GiB in either direction and $0.0014 per hour for each machine (list prices of December 2026). A job that downloads tens of GiB can cost more in NAT than its Spot machine does.

With `public_address: true`, a machine gets an ephemeral IPv4 address instead, which costs $0.0025 per hour on a Spot machine and $0.005 on others, and nothing per GiB for downloads. The address goes with the machine. The firewall is the same: it refuses every incoming connection and all traffic to private addresses.

Without a public address, a wrong firewall rule alone exposes no machine to the internet. With one, the firewall is the only thing that closes it, so use it only on the network of `deploy/gcp-network.sh`, run the script again to put its rules back, and check that the list at its end has no other rule. Each region also has a quota for external addresses in use, which must cover `max_machines`, and an organization policy (`compute.vmExternalIpAccess`) can forbid them.

## Images

An image needs the guest agent of Google Cloud, which runs startup scripts, as all public images have it. The runner is downloaded from GitHub at each start and compared with GitHub's checksum. That takes a moment, and an image can have the unpacked runner in `/opt/actions-runner` or `C:\actions-runner` instead. GitHub refuses runners that are too old, so renew such an image every month.

- **Linux** needs `systemd`, `iptables`, `curl` and `tar`. Jobs run as the user `runner`, which the startup script creates when the image has none, with a login shell and `XDG_RUNTIME_DIR`.
- **Windows** jobs run as the user `runner` in a scheduled task without a desktop. With `interactive`, they run on the desktop of that user instead. The image must then create the user as an administrator and log it on automatically, and `sudo` must be `true`. The machine gets a virtual display, and the desktop has 1024 by 768 pixels, as on GitHub's own machines, when the image has [its driver](https://cloud.google.com/compute/docs/instances/enable-instance-virtual-display), which the public images have.

A machine that an image shuts down counts as lost and is deleted.

## What happens to a job

1. GitHub announces a queued job. When its label names a class, its account is on the list and its repository is connected and active, the job waits for a machine. Otherwise the job goes to [agents](jobs.md) if it has `self-hosted`, or appears under **Ignored jobs** with the reason.
2. The control plane compares the waiting jobs of each repository and class with the machines that have no job yet, and starts what is missing within the limits. GitHub chooses the runner for a job, so a machine is never tied to the job that it was started for. A job that names only general labels such as `[self-hosted, linux]` can take a machine too, and then another one starts.
3. When a zone has no room or a quota is used up, the next machine type and then the next zone follows. After all of them, the control plane tries again after one minute, then two, four and at most five, for as long as the job waits. GitHub cancels a job after a day in the queue.
4. The machine is deleted when its job ends, when no job needs it any more, or when its runner is not online after 15 minutes.
5. When Compute Engine takes back a Spot machine, a job that has not started gets a new one. GitHub fails a job that was running, and it does not start again by itself.

Every minute, the control plane compares its records with Compute Engine and GitHub. A machine with its labels and without a record is deleted, and it never touches a machine without them, so [build machines](builds.md#gcp-launcher) can be in the same project. Jobs and runners without an event for five minutes are looked up on GitHub, so a lost event holds nothing for long. When the control plane is gone, Compute Engine deletes each machine at its time limit.

Events that GitHub cannot deliver while the control plane is down, as in every update, [come again](jobs.md#lost-events) a minute or two after it is back.

## Watch

The Runners page lists the machines of the last day with their type, zone and why they ended, and the job page names the machine of a job. The log of a job is on GitHub. Machines cost no credits.

| Reason | Meaning |
|--------|---------|
| `finished`, `not needed` | The job ended, or it was cancelled or ran elsewhere |
| `preempted` | Compute Engine took the Spot machine back |
| `time limit` | The job ran longer than `max_minutes` |
| `never online` | The startup script or the image does not work. The serial port of the next machine shows why |
| `lost` | The machine stopped without the control plane |
| `interrupted` | The control plane stopped while it created the machine |
| `no capacity`, `launch failed` | Compute Engine refused every machine. The log has its answer |
| `github refused` | GitHub did not register a runner. An organization can forbid runners of its repositories |

[The runbook](runbook.md#jobs-wait-for-a-machine) is for jobs that wait.
