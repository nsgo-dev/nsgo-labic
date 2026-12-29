# Builds

Each build gets a new machine. The machine downloads one commit from GitHub, runs
`nsgo build` for one target, uploads the packages and is destroyed.

## Targets

| Target | Direct download | App store |
|--------|-----------------|-----------|
| Windows x64, ARM64 | yes | yes |
| Linux x64, ARM64 | yes | yes |
| Android ARM64 | yes | yes |
| Web | yes | no |
| macOS universal, Apple silicon, Intel | yes | yes |
| iOS, tvOS, watchOS | yes | yes |

Windows, Linux, Android and web packages are built on Linux machines. Apple
targets need a Mac, cost more credits per minute, and are listed only while Macs
are available. **Package for: App store** runs `nsgo build -channel store`.

What a package contains, such as its name, icon and version, comes from your
`nsgo.yaml`.

## Build on push

Under **Builds → Build on push**, choose a repository, a branch or tag, and a
target. A star matches any text without a slash: `v*` matches the tag `v1.2.0`.

- Each matching push starts a build and uses the plan's credits.
- A trigger acts for the member who made it. It stops when that person leaves the
  workspace or loses access to the repository.
- The workspace's audit log says why a push did not start a build.

## Variables and files

Your `nsgo.yaml` can read values that do not belong in the repository. An admin
saves them under **Builds → Signing → Other variable or file**. Names of variables
start with `NSGO_`. The values are encrypted, and masked in logs. This needs a paid
plan.

## Results

| State | Meaning | Uses credits |
|-------|---------|--------------|
| `queued` | Waits for a free slot or machine | no |
| `launching` | The machine is starting | no |
| `running` | Your build runs | counted when it ends |
| `succeeded` | Packages are ready | yes |
| `failed` | `nsgo build` failed, ran out of time, or stopped the machine from responding | yes |
| `cancelled` | Someone cancelled it | for the time it ran |
| `error` | A fault of NSGo Cloud | no |

Packages and logs are deleted when your plan's retention ends. Keep a copy of
every package that you release.

## When a build fails

- **A module is missing**: run `go mod tidy` and commit `go.sum`.
- **A private module cannot be fetched**: private Go modules and Git submodules
  are not supported yet.
- **It works on your computer**: build from a new clone. The machine sees only
  committed files.
- **It ran out of time**: the limit depends on the plan, and gets shorter when few
  credits are left.
- **A download is refused**: Linux machines reach the internet on ports 80 and 443 only.
- **It waits for a long time**: your plan's number of builds at one time is in
  use, all machines are busy, or builds are paused, which the Builds page then
  says. A build that finds no machine within 6 hours ends without a charge; a
  pause does not count.
- **It goes from `launching` back to `queued`**: its machine did not start. It gets
  another one by itself.
