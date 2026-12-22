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

Without credentials, builds still work: Mac apps get an ad hoc signature, IPAs
are unsigned, Android packages get a debug key, and Windows packages are unsigned.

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

Anyone who can change the code of a ref can use its credentials. Under **Refs
that may sign**, list the branches and tags that you protect on GitHub, such as
`main v*`. Builds of other refs run without credentials and say so in the log. A
tag and a branch can have the same name, so protect both.

## How credentials are protected

1. An upload is checked: the password must open the file, the certificate must
   have the right type and must not have expired.
2. It is encrypted with AES-256-GCM. The workspace, repository and name are part
   of the encryption, so a copied row does not decrypt elsewhere.
3. A build machine receives only the credentials that its target needs, once.
4. The machine keeps them outside your source folder. On a Mac, certificates go
   into a new keychain that is deleted after the build. Then the whole machine is
   destroyed.
5. Passwords and key contents are masked in the log.

The page shows a credential's name and expiry, never its contents. Deleting it
takes effect for the next build that starts.

## Rotate the encryption key (operators)

1. Set `LABIC_BUILD_SECRETS_KEY` to a new key and `LABIC_BUILD_SECRETS_OLD_KEYS`
   to the previous one. Several old keys are separated by spaces. Restart.
2. Run `labic-server rotate-secrets` with the same environment.
3. Remove `LABIC_BUILD_SECRETS_OLD_KEYS` and restart. Backups made before the
   rotation still need the old key.

## What has been tested

Unit tests cover the checks, the choice of credentials per target, the refs, the
rotation, and the runner's commands against a stand-in for `security`. No build
has been signed with a real Apple, Windows or Android release certificate yet.
