# Build hosts

A build host is a computer that asks the control plane for hosted builds and
runs each one in a new disposable machine. Use build hosts for:

- Apple targets, which need macOS. The platform's operator adds Macs.
- Builds on a customer's own hardware, on the Enterprise plan. Those builds use
  no credits.

The host only makes outgoing HTTPS requests. It needs no open port, holds no
platform credentials, and gets one token per build, which works only for the first machine that uses it.

## Add a host

Operators add a host for the whole platform:

```bash
labic-server build-host --add mac-1 --os macos   # prints the token once
labic-server build-host                          # lists hosts
labic-server build-host --revoke <id>
```

Admins of an Enterprise workspace add their own hosts under
**Workspace → Build hosts**. Such a host only runs builds of that workspace that
were started with **Runs on: Your build hosts**.

Save the token in a file that only the host's user can read, then start the
host:

```bash
labic-build-host -url https://cloud.example.com -token-file host-token \
  -driver tart -image nsgo-build -slots 2
```

| Flag | Default | Purpose |
|------|---------|---------|
| `-url` | - | Address of the control plane; https unless it is this computer |
| `-token-file` | - | File that holds the host token |
| `-driver` | - | `tart`, `docker` or `process` |
| `-image` | - | Image that holds the build runner |
| `-slots` | `1` | Machines at one time; at most 2 with Tart |
| `-run-args` | - | Extra arguments for `tart run` or `docker run` |
| `-runner` | `labic-build-runner` | Runner executable for the process driver |

Run it under launchd or systemd so that it restarts. Stopping it ends the
running builds, which are then not charged. Machines left behind by a crash are
deleted at the next start. The host deletes only machines whose names start with
`labic-build-`.

## Drivers

| Driver | Isolation | Use for |
|--------|-----------|---------|
| `tart` | A virtual machine per build | Macs, for any customer |
| `docker` | A container per build; the kernel is shared | Linux hosts that serve one customer |
| `process` | None | Trusted code on a machine that is itself disposable, such as a CI job |

Never add a host with the `docker` or `process` driver to the platform's pool:
builds of different customers would share a kernel or a user account.

## Mac image

[Tart](https://tart.run) runs macOS virtual machines on Apple silicon. Its
license has a limit for free commercial use, so read it first. Apple's license
allows two macOS virtual machines at one time on one Mac.

Start from a macOS image with Xcode and the Tart guest agent, which `tart exec`
needs. Then install, inside the machine:

1. Go, `nsgo` and `git-lfs`, at the versions in `deploy/versions.env`, on the login shell's `PATH`, and the `git` of Xcode
2. The Xcode platforms you offer: iOS, tvOS, watchOS
3. `labic-build-runner` from `cmd/build-runner` at `/usr/local/bin/labic-build-runner`, of the same release as the control plane. One that speaks another version of the runner protocol is [refused](deploy.md#upgrade)
4. `export GOFLAGS=-modcacherw` in `~/.zprofile`, so the runner can delete its
   module cache
5. Optionally `/opt/labic/cache` with the directories `mod`, `build` and `nsgo`, which the user of the builds can write to. Builds take Go modules, compiled packages and nsgo's downloads from there. Fill it with the builds of `deploy/try-builds.sh`

Shut the machine down and keep it as the image. Leave no account, key or
certificate in it: every build can read it. A machine is cloned from the image
for each build and deleted after it.

By default a virtual machine can reach the host's network. On a host for more
than one customer, isolate it with `-run-args --net-softnet` and block the local
network at the router too.

A machine that cannot be deleted keeps its slot, and the host tries again every
minute at the latest. Watch the host's log for `destroy machine failed`: the
machine still holds a customer's code.

## What has been tested

Unit tests cover the protocol, the drivers against stand-in `tart` and `docker`
commands, and revocation. `scripts/ci-e2e-macos.sh` builds a new NSGo app for
macOS and iOS on a GitHub-hosted Mac with the process driver. The Tart driver has
not run against a real virtual machine yet.
