# Workspaces and teams

Builds, signing credentials, the plan and the audit log belong to a workspace.
You have a personal workspace that only you can use. For a team, create a
workspace on the **Workspace** page. It needs its own paid plan.

## Roles

| Role | Can |
|------|-----|
| Viewer | Read builds and logs, download packages |
| Developer | Also start and cancel builds, and manage triggers |
| Admin | Also manage members, repositories and signing credentials, and read the audit log |
| Owner | Also manage billing, the workspace's name and other owners |

A workspace always has at least one owner.

## Invite people

An admin enters a GitHub user name and a role. The person signs in to NSGo Cloud
and accepts the invitation on the **Workspace** page. No email is sent. During the
beta, an open invitation is enough to sign in, and members of a team keep that right.

## Access to code

Being a member does not give access to a repository. To start a build, you also
need access to that repository on GitHub, and NSGo Cloud checks this for every
build. All members can read the logs and download the packages of every build in
the workspace, so invite only people who may see them.

## Email

Enter your email address under **Workspace → Your email** and confirm it with the code that you receive. You then get a message when a build that you started fails. Owners and admins also hear when 80% and 100% of the plan's credits are used, when a payment fails, and 30 and 7 days before a signing credential expires. Turn off what you do not want, or remove the address, in the same place.

## Audit log

The log records builds, downloads, and changes to members, credentials and the
plan. It never contains the value of a secret. Admins can export it as CSV.

## Your own build machines

On the Enterprise plan, builds can run on your own Macs or Linux hosts. Those
builds use no credits. Admins register a host on the **Workspace** page and then
[set it up](https://github.com/nsgo-dev/nsgo-labic/blob/main/docs/build-hosts.md).
