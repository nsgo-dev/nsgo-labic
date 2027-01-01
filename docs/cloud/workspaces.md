# Workspaces and teams

Builds, signing credentials, the plan and the audit log belong to a workspace.
You have a personal workspace that only you can use. For a team, create a
workspace on the **Workspace** page. It needs its own paid plan.

## Make a team of your personal workspace

Under **Workspace → Convert to a team**, enter a name. The builds, packages, signing credentials, triggers, plan, credits and invoices stay in it, and you can invite people. You get a new, empty personal workspace. You cannot change this back.

A team needs a paid plan to build. A workspace on the Free plan can become a team only in a month in which it has no builds yet. If the workspace has builds this month on a paid plan, your new personal workspace gets free builds from next month on.

## Roles

| Role | Can |
|------|-----|
| Viewer | Read builds and logs, download packages |
| Developer | Also start and cancel builds, and manage triggers |
| Admin | Also manage members, repositories and signing credentials, approve builds that sign, and read the audit log |
| Owner | Also manage billing, the workspace's name and other owners, export its data and delete it |

A workspace always has at least one owner.

## Invite people

An admin enters a GitHub user name and a role. The person signs in to NSGo Cloud and accepts the invitation at the top of any page. No email is sent. During the beta, an open invitation is enough to sign in, and members of a team keep that right.

## Access to code

Being a member does not give access to a repository. To start a build, you also
need access to that repository on GitHub, and NSGo Cloud checks this for every
build. All members can read the logs and download the packages of every build in
the workspace, so invite only people who may see them.

## Email

Open **Account** in the menu under your name, enter your address under **Your email** and confirm it with the code that you receive. You then get a message when a build that you started fails. Owners and admins also hear when 80% and 100% of the plan's credits are used, when a payment fails, and 30 and 7 days before a signing credential expires. Turn off what you do not want, or remove the address, in the same place.

## Notifications on your phone

In the phone app, open **Settings** and choose under **Notifications** what your phone tells you: that a build you started has ended, and, for owners and admins, that a build needs an approval. Press a notification to open its build. It names the repository, the target and the branch, also on a locked screen. Apple's service can read it on the way to an iPhone, while an Android phone gets it encrypted.

## Audit log

The log records builds, downloads, and changes to members, credentials and the
plan. It never contains the value of a secret. Admins can export it as CSV.

## Your own build machines

On the Enterprise plan, builds can run on your own Macs or Linux hosts. Those
builds use no credits. Admins register a host on the **Workspace** page and then
[set it up](https://github.com/nsgo-dev/nsgo-labic/blob/main/docs/build-hosts.md).

## Export the data

Owners download a JSON file on the **Workspace** page. It has the members, repositories, the private ones that builds may read, triggers, builds, credits and the audit log, and the names of signing credentials without their values. Download packages and logs from each build's page.

## Delete a workspace

An owner opens **Workspace → Delete workspace**, reads what goes and what stays, and types the name of the workspace. It cannot be undone. A subscription must have ended first: cancel it under **Billing**, and delete the workspace after the end of the paid time. Prepaid credits are lost.

## Delete your account

Open **Account** in the menu under your name, and go to **Delete the account**, or in the phone app open **Settings → Delete account**. Your personal workspace goes with it. If you are the only owner of a team, make someone else an owner or delete the team first. Builds that you started in teams stay there, with your GitHub user name. The triggers that you made there stop, and builds there can no longer read the private repositories that you allowed. [Security](security.md#what-stays-after-a-deletion) lists what is kept.
