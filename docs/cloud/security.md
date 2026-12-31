# Security of private code

## What happens to your code

1. The build machine downloads the commit and its Go modules directly from GitHub. It uses a token for that repository and those that an admin [allowed](#private-code-from-other-repositories). The token can only read. Git and Go never get it: a part of the build runner adds it to requests to GitHub. It is revoked before anything from your repository runs.
2. Your code is never stored outside that machine. NSGo Cloud keeps the
   repository's name, the ref and the commit id.
3. After one build, the machine is destroyed. Machines are never reused, and never
   shared between customers.

A build machine has no credentials of NSGo Cloud or of other customers.

## Private code from other repositories

A build reads its own repository only. For private Go modules and submodules, an admin of the workspace names more repositories under **Workspace → Private code from other repositories**:

- The admin must be able to read the other repository with their own GitHub account. Every build checks this again, and that they still are an admin. If not, the build goes on without that repository.
- Both repositories belong to the same account or organization on GitHub, and NSGo Cloud is installed on both.
- Everyone who can start a build, or whose code runs in one, can read what that build reads. Allow a repository only when they may see all of it.
- The audit log records who allowed or removed a repository, and which builds read it.

## What the GitHub App may do

You install the App on the repositories you choose. It has these permissions:

| Permission | Why |
|------------|-----|
| Metadata: read | To list your repositories |
| Contents: read | To download the commit that a build needs |
| Commit statuses: read and write | To show the result of a build on its commit |

It cannot change code, settings, issues or workflows. GitHub tells it about pushes, for [builds on push](builds.md#build-on-push), and about renamed or deleted repositories.

## What is kept

| Data | Kept |
|------|------|
| Source code | Not stored |
| Packages and logs | Until your plan's retention ends |
| Signing credentials | Encrypted, until you delete them |
| Audit log | As long as the workspace exists |
| Names and push addresses of your signed-in devices | Until you sign them out, or 90 days after their last use |
| Your email address, if you enter one | Until you remove it or delete your account |
| Messages sent to you | Text until it is sent, and a note that it was sent for 90 days |
| Acceptance of the terms | Version, time and place, as long as the account exists; at a purchase, with the payment |

Logs can quote source code, for example in compiler errors. Only members of the
workspace can read them.

## What stays after a deletion

Deleting a [workspace](workspaces.md#delete-a-workspace) or an [account](workspaces.md#delete-your-account) ends all access and deletes signing credentials, triggers and waiting messages at once, and with an account your email address. Packages, logs, builds and the audit log follow within a few hours. A download link that was made before works for up to 5 more minutes. This stays:

- Invoices and payment data at Stripe, and here the reference to them, the amounts of credits, and the terms accepted at a purchase, without a name.
- On GitHub, the results next to commits. Builds that a deletion stopped show there as cancelled.
- In teams, the builds that you started and your actions in the audit log, with your GitHub user name.
- Until the month ends, a code computed from your GitHub account id if you used free builds, so that a new account does not get them again. If an operator blocked your account, that stays too.
- Database backups, until they expire.

NSGo Cloud also gives up its authorization for your GitHub account. The GitHub App stays installed, and the names of its repositories stay here, until you uninstall it in your GitHub settings.

## Signing credentials

You always sign with your own certificates. [Signing](signing.md) explains how they are encrypted and used. NSGo Cloud never signs your app with a certificate of its own. With Azure Artifact Signing, the build machine sends Microsoft the hashes of your Windows packages, not the packages.

## What you control

- Your build runs your code and its dependencies. They can read the credentials of that build. Review new dependencies, let only protected branches and tags sign, and save variables only for the targets that need them.
- Remove NSGo Cloud from a repository at any time in your GitHub settings. New
  builds then stop.
- Delete a credential on the **Signing** page. The next build no longer gets it.
- Sign out a phone or a command line tool on the **Devices** page. It loses access at once, so do this when you lose a phone.

## Open source

The control plane, the runner and the billing code are public under Apache-2.0 in
[nsgo-dev/nsgo-labic](https://github.com/nsgo-dev/nsgo-labic). You can check
everything on this page there, or host it yourself.
