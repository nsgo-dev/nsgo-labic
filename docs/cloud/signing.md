# Sign builds with your own certificates

NSGo Cloud signs with the certificates that you upload. It never signs with a certificate of its own, and does not issue any. Signing needs a paid plan, and the owner or admin role in the workspace.

Open **Signing**, choose the repository and save what your targets need. The page shows which systems are ready and what the others need. A missing credential has a button that adds it, and one that expires within 30 days has a button that replaces it:

| Target | Upload |
|--------|--------|
| iOS, tvOS, watchOS | Apple Distribution certificate, and a provisioning profile or an App Store Connect key |
| macOS, direct download | Developer ID Application certificate; an App Store Connect key also notarizes the app |
| macOS, App Store | Apple Distribution and Mac Installer Distribution certificates, and a profile or an App Store Connect key |
| Windows, direct download | Code signing certificate as `.pfx`, or [Azure Artifact Signing](#sign-windows-packages-with-azure) |
| Android | JKS or PKCS#12 keystore |

Linux and web packages need no signature. The Microsoft Store signs the apps it publishes, so a Windows package for it needs none either.

## When a build cannot be signed

**Signing** in the form of a build, and of a build on push, decides:

| Choice | A build without what it needs to sign |
|--------|----------------------------------------|
| Required for app stores | Does not start for an app store, which refuses unsigned packages. Goes on for a direct download |
| Required | Does not start |
| Not required | Goes on |

Only certificates, keystores and profiles that you save here count, and Azure Artifact Signing. If your `nsgo.yaml` signs with a command or variables of its own, choose **Not required**.

The refusal says what is missing, and costs nothing. A build is checked again when its machine is ready, because credentials, branches and plans change. If it can no longer be signed then, it ends without a charge.

A build that goes on without credentials makes packages that are not ready for users: Mac apps for direct download get an ad hoc signature, also when `nsgo.yaml` sets `sign.identity` or `sign.notarize`. IPAs are unsigned, Android packages get a debug key, and Windows packages are unsigned.

## See what was signed

The list of builds has a shield beside each one that had credentials to sign with, and says when they were missing or had expired. The page of a build names them, or says why there were none. Next to each package is the name and the SHA-256 fingerprint of the certificate in its signature. The build machine reads them from the finished file, so they also show a debug key or a certificate that your own command used. Compare the fingerprint with the one in the Play Console, or with your certificate. It is a report of the machine that ran your build, and no replacement for the checks of the stores.

DEB and RPM packages, AppImages, archives and the files of a web app have no such signature.

## Export the files

- **Apple certificates**: in Keychain Access, select the certificate together with its private key and export it as `.p12` with a password. Export one certificate per file.
- **Profiles**: download them from the Apple Developer website. The app's extensions each need their own.
- **App Store Connect key**: create a *team* key under **Users and Access → Integrations** with the App Manager role, or Admin to let builds create profiles. Apple lets you download the `.p8` file once.
- **Android keystore**: use the keystore that signs your releases. An expired certificate in it still works, because Android keeps accepting it.

Without a profile, a build runs `nsgo sign` with your App Store Connect key. It registers missing bundle IDs, turns on the capabilities in `nsgo.yaml` and creates App Store profiles in your Apple account. Upload profiles if you do not want that.

## Which Windows certificates work

Since June 2023, public certificate authorities issue code signing keys only on hardware or in a cloud service. These work here:

| Certificate | Works |
|-------------|-------|
| `.pfx` file, from before that change or from your company's own authority | yes, upload it |
| Azure Artifact Signing | yes, see [below](#sign-windows-packages-with-azure) |
| Another cloud service with a command for Linux | with `sign.sign_command` in your `nsgo.yaml`, if your repository brings the command. Save its password as a variable |
| USB token | no |

## Sign Windows packages with Azure

Azure Artifact Signing, earlier called Trusted Signing, keeps the key at Microsoft. The build machine sends it the hash of a file and gets the signature back.

1. Create an Artifact Signing account and a certificate profile in Azure. Microsoft checks your identity first.
2. In Microsoft Entra ID, register an app for these builds and create a client secret for it.
3. Give the app the role *Artifact Signing Certificate Profile Signer* on that certificate profile, and nothing else.
4. Under **Variables and files**, save these variables for Windows and direct download:

   | Variable | Value |
   |----------|-------|
   | `NSGO_AZURE_TENANT_ID` | Directory (tenant) ID |
   | `NSGO_AZURE_CLIENT_ID` | Application (client) ID |
   | `NSGO_AZURE_CLIENT_SECRET` | The client secret |
   | `NSGO_AZURE_SIGNING_ENDPOINT` | Address of the account's region, such as `weu.codesigning.azure.net` |
   | `NSGO_AZURE_SIGNING_ACCOUNT` | Name of the account |
   | `NSGO_AZURE_SIGNING_PROFILE` | Name of the certificate profile |

Builds of Windows packages for direct download then sign with it. Your `nsgo.yaml` needs no change, unless it sets `sign.certificate`: remove that, because NSGo refuses two ways to sign. A saved `.pfx` file is used instead of Azure if there is one. The secret can sign for you until it expires, so give it a short life and replace the variable in time.

## Decide what may sign

Nothing signs until you name a branch or tag. Saving a credential does not allow any: the page then offers the default branch of the repository. Under **May sign**, enter all the names that a repository needs, such as the branch `main` and the tags `v*`: saving replaces the earlier ones. A star matches any text without a slash.

Anyone who can change the code of such a branch or tag can use its credentials, so protect them on GitHub. A rule for a branch does not cover a tag of the same name, and the other way round. Other builds get no credentials, and the log says so.

When a branch and a tag share a name, start the build with the full name, `refs/heads/<name>` or `refs/tags/<name>`. A build that you start with a commit id never gets credentials.

## Decide what gets a variable or file

A build gets the certificates, profiles and keys that sign its target, and no others. The App Store Connect key can do more than sign, so only a build that notarizes, or that has no profile, gets it. For a variable or a file you choose the targets yourself, and whether packages for direct download, app stores or both need it.

Values from before this choice go to every target. The page shows **Every target** for them: open it and narrow them. `NSGO_UPDATES_KEY`, which signs the updates of your app, belongs to Linux, Windows, macOS and Android packages for direct download.

Variables that `nsgo` reads only to upload packages to a store, such as `NSGO_PLAY_SERVICE_ACCOUNT`, have no use in a build. The page marks them, so that you can delete them.

## Sign the updates of your app

Copies of your app that people downloaded directly update from `nsgo-update.yaml`, [a signed list of the packages](https://nsgo.dev/docs/building/publishing/). Run `nsgo keygen` on your computer, commit the public key as `updates.key`, and save the secret one under **Variables and files** as the variable `NSGO_UPDATES_KEY`.

Every build makes one target, so each has a `nsgo-update.yaml` that lists only its own packages. Merge them on your computer before you publish a version for several targets:

1. Download the packages of each build, with its `nsgo-update.yaml`, into a folder of their own: `release/linux_x64`, `release/windows_x64` and so on.
2. Write one list for all of them, with the same key:

   ```bash
   NSGO_UPDATES_KEY=... nsgo sign updates -o release/nsgo-update.yaml release/*/nsgo-update.yaml
   ```

3. Upload the folder `release` as it is to the address that your app reads updates from.

The command refuses lists of different versions, so use builds of the same commit.

## Approve builds before they sign

Everyone who may push to a signing branch or start a build decides what gets signed. To have an owner or admin look at each of these builds first, turn on **Approval** for the repository on the **Signing** page.

A build that would get any credential, variable or file then shows **Waiting for approval**. Its page lists the commit and what it would get, and owners and admins choose **Approve and build** or **Reject** there or in the phone app. They may approve builds they started themselves. An approval is for one build, so **Build again** asks for another, and automatic releases to a store wait too. After 7 days without a decision the build is cancelled. It costs nothing while it waits, but its credits stay reserved.

Builds that get no credentials go on as before. After you turn **Approval** off, builds that wait already still need their decision. The audit log shows each decision and who turned the setting on or off.

## Pause signing

When a branch, an account or a dependency may be compromised, choose **Pause signing** on the **Signing** page. No machine gets a credential from then on: builds that would sign wait in the queue, and other builds go on. A build whose machine already has the credentials goes on too, so cancel it if you do not trust it. **Resume signing** starts the waiting builds. The audit log shows both.

## How credentials are protected

1. An upload is checked: the password must open the file, the certificate must have the right type and must not have expired. A build does not use an Apple or Windows certificate or a profile that has expired since.
2. It is encrypted with AES-256-GCM and a random key of its own. Google Cloud KMS encrypts that key with one that never leaves the service. The workspace, repository and name are part of both encryptions, so a copied row does not decrypt elsewhere.
3. A build machine receives only the credentials that its target needs, once.
4. The machine keeps them outside your source folder. On a Mac, certificates go into a new keychain that is deleted after the build. Then the whole machine is destroyed.
5. Passwords, variables and key contents are replaced with `[masked]` in the log, also in the forms that URLs, JSON and Base64 give them. A value of fewer than 6 characters stays visible, because hiding it would tear holes into the rest of the log. The log says so, and for a variable or file the page does too. Masking protects from accidents, not from code that changes a value before it prints it.

The page shows a credential's name and expiry, never its contents. Deleting it takes effect for the next build that starts.

## If you run NSGo Cloud yourself

The operator provides the encryption key:

| Needed | Value |
|--------|-------|
| Key | A symmetric key of Google Cloud KMS, in a project apart from the build machines |
| Role | `roles/cloudkms.cryptoKeyEncrypterDecrypter` on that key only, for a service account of its own |
| Settings | `LABIC_BUILD_KMS_KEY`, the resource name of the key, and `GOOGLE_APPLICATION_CREDENTIALS`, the credential file of the service account |

Without them, one key in the settings encrypts all credentials. The [operator guide](https://github.com/nsgo-dev/nsgo-labic/blob/main/docs/deploy.md#create-the-signing-key) has the commands.
