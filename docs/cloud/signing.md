# Sign builds with your own certificates

NSGo Cloud signs with the certificates that you upload. It never signs with a
certificate of its own, and does not issue any. Signing needs a paid plan, and
the owner or admin role in the workspace.

Open **Builds → Signing** and save what your targets need:

| Target | Upload |
|--------|--------|
| iOS, tvOS, watchOS | Apple Distribution certificate, and a provisioning profile or an App Store Connect key |
| macOS, direct download | Developer ID Application certificate; an App Store Connect key also notarizes the app |
| macOS, App Store | Apple Distribution and Mac Installer Distribution certificates, and a profile or an App Store Connect key |
| Windows | Code signing certificate as `.pfx` |
| Android | JKS or PKCS#12 keystore |

Without credentials, builds still work: Mac apps for direct download get an ad hoc signature, also when `nsgo.yaml` sets `sign.identity` or `sign.notarize`. IPAs are unsigned, Android packages get a debug key, and Windows packages are unsigned.

## Export the files

- **Apple certificates**: in Keychain Access, select the certificate together with
  its private key and export it as `.p12` with a password. Export one certificate
  per file.
- **Profiles**: download them from the Apple Developer website. The app's
  extensions each need their own.
- **App Store Connect key**: create a *team* key under **Users and Access →
  Integrations** with the App Manager role, or Admin to let builds create
  profiles. Apple lets you download the `.p8` file once.
- **Windows**: since June 2023, public certificate authorities issue code signing
  keys only on hardware or in a cloud service. Those keys cannot be exported.
  Use the authority's command in `sign.sign_command` of `nsgo.yaml` and put its
  password in a variable.

Without a profile, a build runs `nsgo sign` with your App Store Connect key. It
registers missing bundle IDs, turns on the capabilities in `nsgo.yaml` and creates
App Store profiles in your Apple account. Upload profiles if you do not want that.

## Decide what may sign

Nothing signs until you name a branch or tag. Saving a credential does not allow any: the page then offers the default branch of the repository. Under **Branches and tags that may sign**, enter all the names that a repository needs, such as the branch `main` and the tags `v*`: saving replaces the earlier ones. A star matches any text without a slash.

Anyone who can change the code of such a branch or tag can use its credentials, so protect them on GitHub. A rule for a branch does not cover a tag of the same name, and the other way round. Other builds run without credentials and say so in the log.

When a branch and a tag share a name, start the build with the full name, `refs/heads/<name>` or `refs/tags/<name>`. A build that you start with a commit id never gets credentials.

## How credentials are protected

1. An upload is checked: the password must open the file, the certificate must
   have the right type and must not have expired.
2. It is encrypted with AES-256-GCM and a random key of its own. Google Cloud KMS encrypts that key with one that never leaves the service. The workspace, repository and name are part of both encryptions, so a copied row does not decrypt elsewhere.
3. A build machine receives only the credentials that its target needs, once.
4. The machine keeps them outside your source folder. On a Mac, certificates go
   into a new keychain that is deleted after the build. Then the whole machine is
   destroyed.
5. Passwords and key contents are masked in the log.

The page shows a credential's name and expiry, never its contents. Deleting it
takes effect for the next build that starts.

## If you run NSGo Cloud yourself

The operator provides the encryption key:

| Needed | Value |
|--------|-------|
| Key | A symmetric key of Google Cloud KMS, in a project apart from the build machines |
| Role | `roles/cloudkms.cryptoKeyEncrypterDecrypter` on that key only, for a service account of its own |
| Settings | `LABIC_BUILD_KMS_KEY`, the resource name of the key, and `GOOGLE_APPLICATION_CREDENTIALS`, the credential file of the service account |

Without them, one key in the settings encrypts all credentials. The [operator guide](https://github.com/nsgo-dev/nsgo-labic/blob/main/docs/deploy.md#create-the-signing-key) has the commands.
