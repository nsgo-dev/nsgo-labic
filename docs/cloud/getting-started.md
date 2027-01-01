# Get started

NSGo Cloud builds, signs and packages [NSGo](https://github.com/nsgo-dev/nsgo)
apps from GitHub repositories. You need an app that builds with `nsgo build` and
a repository on GitHub with its `nsgo.yaml`, `go.mod` and `go.sum`.

## Your first package

1. Sign in with GitHub.
2. Open **Repositories**, connect GitHub, and choose the repositories that NSGo Cloud may read. GitHub suggests all repositories of the account: select **Only select repositories** there to share fewer. If you share all, turn on the ones that you build on the same page. You can change the choice later in your GitHub settings. In an organization, an owner may have to approve it first.
3. Choose **New build**, which is on every page. Choose the repository and one or more targets. The branch is the repository's default branch until you enter another branch, tag or commit. If the app is not at the top of the repository, enter its directory: the one that holds `nsgo.yaml`.
4. Choose **Start build**. Each target is a build of its own. Its log appears while it runs. From then on, **Builds** also starts one with a single sentence: a repository, a branch and its targets.
5. When the build has succeeded, download the packages. The page shows a SHA-256
   checksum for each one.

The free plan builds public repositories, and needs a GitHub account that is at
least 30 days old. Private repositories and signing need a paid plan, and so do
Apple targets where the Pricing page offers them.

If a repository is missing, choose **Refresh** on that page. The list shows what you can read on GitHub, so a colleague's list can differ.

## Next steps

- [Sign your packages](signing.md) with your own certificates.
- [Build on every push](builds.md#build-on-push) of a branch or tag.
- [Invite your team](workspaces.md).
- [How private code is protected](security.md).
