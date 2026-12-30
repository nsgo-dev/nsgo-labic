# Security of private code

## What happens to your code

1. The build machine downloads the commit directly from GitHub. It uses a token
   for that one repository, which can only read and is revoked before your build
   starts.
2. Your code is never stored outside that machine. NSGo Cloud keeps the
   repository's name, the ref and the commit id.
3. After one build, the machine is destroyed. Machines are never reused, and never
   shared between customers.

A build machine has no credentials of NSGo Cloud or of other customers.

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
| Your email address, if you enter one | Until you remove it |
| Messages sent to you | Text until it is sent, and a note that it was sent for 90 days |

Logs can quote source code, for example in compiler errors. Only members of the
workspace can read them.

## Signing credentials

You always sign with your own certificates. [Signing](signing.md) explains how they are encrypted and used. NSGo Cloud never signs your app with a certificate of its own. With Azure Artifact Signing, the build machine sends Microsoft the hashes of your Windows packages, not the packages.

## What you control

- Your build runs your code and its dependencies. They can read the credentials of that build. Review new dependencies, let only protected branches and tags sign, and save variables only for the targets that need them.
- Remove NSGo Cloud from a repository at any time in your GitHub settings. New
  builds then stop.
- Delete a credential on the **Builds** page. The next build no longer gets it.
- Sign out a phone or a command line tool on the **Devices** page. It loses access at once, so do this when you lose a phone.

## Open source

The control plane, the runner and the billing code are public under Apache-2.0 in
[nsgo-dev/nsgo-labic](https://github.com/nsgo-dev/nsgo-labic). You can check
everything on this page there, or host it yourself.
