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
targets need a Mac, and the form lists them only when one can build them for your
workspace. The Pricing page says whether NSGo Cloud offers Macs.
**Package for: App store** runs `nsgo build -channel store`.

What a package contains, such as its name, icon and version, comes from your
`nsgo.yaml`.

**Choose several targets** under **New build** to start a build for each of them, all of the same commit. They are separate builds with a result and packages of their own. If one of them cannot start, for example because the plan has fewer builds or credits left, none does. To publish them as one version with updates, [merge their update lists](signing.md#sign-the-updates-of-your-app).

## NSGo version

A build uses the NSGo version that your `go.mod` requires, and the log names it. NSGo 0.6.0 is the oldest supported version. A build with an older one is refused before it starts. The machines have the newest release installed and most of the one before it compiled. Another version is compiled during the build, which takes some of your build minutes. A build's page shows the version.

If `go.mod` replaces `github.com/nsgo-dev/nsgo`, declare its tool, so that the build runs the version you replaced it with: `go get -tool github.com/nsgo-dev/nsgo/cmd/nsgo@<version>`, with the version that `go.mod` requires.

## Source and private code

The build gets its commit with Git, as a new clone has it: with submodules, files in Git LFS, and the files that GitHub's archives leave out. Hooks and filters of the repository do not run.

Public Go modules and submodules need nothing. A Go module or submodule in another private repository needs an admin, who allows it under **Workspace → Private code from other repositories**. The [rules](security.md#private-code-from-other-repositories) say which repositories that can be. Submodules can keep an address such as `git@github.com:acme/shared.git`.

All modules in `go.mod` are downloaded before your code runs, because access to private code ends then. Tools and modules that a build gets later, by itself, have to be public. For code that NSGo Cloud cannot read, for example on another Git server, run `go mod vendor` and commit the `vendor` directory: the build then uses it and downloads no modules.

## Find and repeat a build

**Builds** lists the newest builds first, with those of one commit together, and filters them by repository, target and state. A build that runs shows its time so far, and one in the queue its place.

A build's page shows when it started, how long each stop took and, for each package, its size, SHA-256 checksum and [signer](signing.md#see-what-was-signed). Above it are the other targets of the commit, and a build that succeeded also has their packages, so you can download a whole release from one page. **Build more targets** starts builds of the same commit, even when its branch has moved on.

When a build failed, its page starts at the first error of the log. **Copy error** takes the errors that belong to it.

**Build again** starts a new build of the same commit with the same options. It signs if the branch or tag of the earlier build [may sign](signing.md#decide-what-may-sign) now.

## Build on push

Under **Triggers**, choose a repository, a branch or tag, and one or more targets. A star matches any text without a slash: `v*` matches the tag `v1.2.0`.

- Each target gets a trigger of its own. The page shows those of one branch or tag in a row, and you can delete one or all of them. Each matching push starts one build for every trigger and uses the plan's credits.
- A trigger acts for the member who made it. It stops when that person leaves the workspace or loses access to the repository.
- **Pushes without a build**, on the same page, says why a push did not start a build.

## What a build waits for

The page of a build in the queue says what it waits for: another build of your workspace that has to end first, because the plan limits how many run at the same time, or a free machine, and how many builds start before this one.

When machines are scarce, workspaces take turns. Paid plans go first, then the workspace with the fewest builds under way, then the one that has waited the longest since its last build started. Within a workspace, the oldest build goes first. The number of builds before yours can grow when a workspace with fewer builds under way adds one.

## Results on GitHub

GitHub shows the result of a build next to its commit if the person who started it, or who made its trigger, can push to the repository. A person who is an admin both of the workspace and of the repository on GitHub can allow it for everyone's builds under **Workspace → Repositories**.

## Variables and files

Your `nsgo.yaml` can read values that do not belong in the repository. An admin saves them under **Signing → Variables and files**, for the [targets that need them](signing.md#decide-what-gets-a-variable-or-file). Names of variables start with `NSGO_`. The values are encrypted, and masked in logs. This needs a paid plan.

## Results

| State | Meaning | Uses credits |
|-------|---------|--------------|
| `awaiting_approval` | An owner or admin has to [approve it](signing.md#approve-builds-before-they-sign) | no |
| `queued` | Waits for a free slot or machine | no |
| `launching` | The machine is starting | no |
| `running` | Your build runs | counted when it ends |
| `succeeded` | Packages are ready | yes |
| `failed` | `nsgo build` failed, ran out of time, or stopped the machine from responding | yes |
| `cancelled` | Someone cancelled or rejected it, or nobody approved it in time | for the time it ran |
| `error` | A fault of NSGo Cloud, GitHub no longer gives it access to the repository, or the packages [must be signed](signing.md#when-a-build-cannot-be-signed) and cannot be | no |

Packages and logs are deleted when your plan's retention ends. Keep a copy of
every package that you release.

A build can upload 50 files of up to 1 GiB each, and 1 GiB in total on the free plan or 5 GiB on a paid one. The plan also limits what [all packages of a workspace](billing.md#packages) take and how much of them is downloaded in a month.

## When a build fails

A build does not start when its commit has no `nsgo.yaml` in the app directory. The form names the file it looked for: correct the directory, or commit the file.

- **A module is missing**: run `go mod tidy` and commit `go.sum`.
- **"does not exist, or is private and not open to builds of this repository"**: a Go module or submodule is in another private repository, or its address is wrong. An admin can [allow it](#source-and-private-code). When the log says that a build cannot read a repository that was allowed before, the person who allowed it has lost access to it, or is no admin any more: another admin allows it again.
- **"has no recognized license text"**: NSGo packages a Go module only with a license it knows, and private modules often have none. Name the module in `nsgo.yaml` under `licenses`, as in `allow: [github.com/acme/lib]`.
- **"transport not allowed"**: a submodule has an address that is not on GitHub and not https. Change it in `.gitmodules`, or put the files into the repository.
- **A file in Git LFS is missing**: check that it was pushed with `git lfs push --all origin`, and that the account on GitHub has Git LFS bandwidth left. `.lfsconfig` is ignored: the files come from the repository's own storage on GitHub.
- **The source is too large**: submodules, files in Git LFS and Git's own copy count, and may take 8 GiB together.
- **The machine ran out of disk space or memory**: the reason says so, and the log shows what was free at the start and at the end.
- **It works on your computer**: build from a new clone. The machine sees only
  committed files.
- **The packages are too large**: the reason names the limit. Leave out what users do not need.
- **The workspace has no room for the package**: see [Packages](billing.md#packages).
- **An upload is very slow at the end**: a machine that has sent more than 2 GiB on the free plan, or 10 GiB on a paid one, goes on at 1 Mbit/s. Do not upload from your build.
- **It ran out of time**: the limit depends on the plan, and gets shorter when few
  credits are left.
- **A download is refused**: Linux machines reach the internet on ports 80 and 443 only.
- **It waits for a long time**: the page of the build says [what it waits for](#what-a-build-waits-for). Builds that sign also wait while an admin [pauses signing](signing.md#pause-signing), and free builds when NSGo Cloud has reached its spending limit for them. A build that finds no machine within 6 hours ends without a charge; a pause does not count.
- **It goes from `launching` back to `queued`**: its machine did not start. It gets
  another one by itself.
