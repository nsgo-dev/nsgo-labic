# Phone app

NSGo Cloud on iOS and Android, in [`app/`](../app): follow builds, read their logs, start, approve, cancel and repeat them, and install packages on Android. It is a module of its own on NSGo v0.8.0, with the app ID `dev.nsgo.cloud`.

The app speaks the contract in [`cloud-api.md`](cloud-api.md), which a server with builds answers. Its demo and most of its tests run against `cloudapi/sandbox`, a server in memory. `contract_test.go` runs it against the server and the build runner themselves, over HTTPS, with stand-ins only for GitHub, the build machine and `nsgo`. It signs in through the browser or with a code from the **Devices** page.

## Running it

In `app/`, with Go alone for Android and with Xcode for iOS:

```sh
go tool nsgo dev -target ios_simulator
go tool nsgo dev -target android
go tool nsgo check
go tool nsgo test
```

**Try a demo** on the first page needs no server, account or network. Builds started there run through their states in half a minute. It has everything an account has except what opens the website: its notifications come from the app itself, and turning on those for approvals has someone else start a release. The stores review the app with it.

Run on a phone or emulator, with `-timeout 10m`, `TestScreenshots` saves the main screens in every language, light and dark, to `.nsgo/test/screenshots/`. On Android with NSGo 0.8.0 it stops at the builds list: presses in a list under the system header land one header too high there. Without a device it checks the same walk and saves nothing. After a change of `locales/*.yaml`, `go tool nsgo i18n` writes the catalog again.

`contract_test.go` needs `git` and a shell, so it runs on macOS and Linux only. `go tool nsgo test -run WithTheServer` runs it alone, which CI does for every change of the server. It makes the server's modules part of `app/go.mod`, though not of the app: after a change of the root `go.mod`, run `go mod tidy` in `app/` too.

### Against a server on the local network

`scripts/cloud-dev.sh [ADDRESS [APP_DIR]]` runs the control plane with a temporary PostgreSQL and a stand-in for GitHub that signs everyone in as Alice. It needs Go, OpenSSL, and PostgreSQL's `initdb` or Docker. It serves only a private IPv4 address and refuses any other.

1. Start it and open the address that it prints on the computer.
2. Sign in, open **Devices** and create a code.
3. In a development build of the app, enter the address of the server, choose **Use a code**, and scan the QR code or type the code.

## Releasing it

Raise `version` in `app/nsgo.yaml` first: neither store takes the same one twice. Run everything in `app/`, and keep keys and passwords out of the repository.

- **TestFlight**: `go tool nsgo build -target ios -channel store`, then `go tool nsgo publish ios -group Internal -uses-non-exempt-encryption=false PACKAGE`. Both take an App Store Connect API key from `NSGO_APP_STORE_KEY`, `NSGO_APP_STORE_KEY_ID` and `NSGO_APP_STORE_ISSUER`. The server's APNs key is for production, so only these builds get notifications. `store/` holds what testers read and the groups. Once the build was tried, `go tool nsgo publish ios -uploaded -testflight store/testflight.yaml -group "Public beta" PACKAGE` sends the same one to Beta App Review. Pass the reviewer's contact in a private copy of `store/` with `-listings`, never in the repository.
- **Google Play**: `go tool nsgo build -target android -channel store -keystore FILE` writes the App Bundle, with the upload key's passwords in `NSGO_KEYSTORE_PASSWORD` and `NSGO_KEY_PASSWORD`. Google signs what people install, so the certificate the server names for the site's links is the one in the Play Console, not the upload key's.

## Files

| File | Holds |
|------|-------|
| `app.go`, `home.go` | The session, what every answer may end, the workspace and the tabs |
| `load.go` | Values of the server: loading, saved copies and repeating requests |
| `welcome.go` | Server address, sign-in through the browser and pairing |
| `builds.go`, `build.go`, `logpage.go`, `start.go`, `usage.go`, `settings.go` | One page each |
| `links.go` | Addresses of the server that the system opens with the app |
| `messages.go` | Notifications: the setting, the push service and what the server is told |
| `account.go` | Deleting the account |
| `install.go` | Download, checksum and Android's installer |
| `words.go`, `locales/` | What codes and states are called |
| `demo.go` | The demo's server |

## Rules it keeps

- The token is only in the system's secure store, together with its server, and never goes to another one.
- A refusal shows in the app's own words by its code, never in the server's, and no page names a price or an offer, as store rules demand. A build's `reason` is the exception: it shows as the server wrote it, so the server must not write about plans or prices there.
- A new build proposes the repository's default branch. It runs on NSGo Cloud's machines, and on the workspace's own only for a target NSGo Cloud does not offer.
- Nothing is queued offline. Buttons that change something are off, and the last lists stay readable with their age.
- When the answer to a new or repeated build is lost, every press sends the same `Idempotency-Key` until the server answers it, so a second build cannot start while the page is open.
- What the app saves belongs to one account. Signing out erases it, and signing in as someone else does too. Logs stay in memory.
- A package reaches Android's installer only when its size and SHA-256 are what the server described. iOS opens the build in the browser, and so does the copy from Google Play: `REQUEST_INSTALL_PACKAGES` is under `direct_permissions` in `nsgo.yaml`, which a build for the store leaves out.
- The server hears where messages go only after the person turned one on and the system allowed notifications. The keys that open messages on Android are in the system's secure store. Signing out ends the registration and deletes them.
- Deleting the account says first what goes and what stays, then asks. When the answer is lost, a sign-in that no longer works means that the account is gone.
- Status 401 leads to the sign-in and back to the same build. Status 426 leaves only the saved builds to read.
- A link to a build of the app's server opens it, after a sign-in if need be. The address of a pairing code fills in the code, and the person presses the button, because whoever made the link chose the account behind it. Every other link goes to the browser.
- Plain `http` works only for private addresses and only in development builds.

## Missing

- On Android with NSGo 0.8.0 the system tab bar follows the phone's light or dark mode, not the app's own setting.
- The app has no pages yet for members, invitations, the audit log, the signing pause and operators, which the server answers.
