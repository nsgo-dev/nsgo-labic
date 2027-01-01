# NSGo Cloud API

The contract between an NSGo Cloud server and its clients: the [phone app](phone-app.md), command line tools and other programs. The Go package [`cloudapi`](../cloudapi) holds its types, error codes and a client, on the standard library only.

The server answers it when it runs with builds, and has no such routes otherwise.

The clients run their tests and the demo against `cloudapi/sandbox`, a server in memory that speaks this contract for sign-in, workspaces, builds, logs and packages. One test runs the same steps against both, and [`app/contract_test.go`](../app/contract_test.go) runs the phone app against the server.

## Rules

| Topic | Rule |
|-------|------|
| Base | `/api/cloud/v1`. Additive changes stay in v1, so clients ignore fields they do not know |
| Sign-in | `Authorization: Bearer <token>`. Cookies are ignored |
| Rights | The smaller of the member's role and the token's scopes, checked per request |
| Tokens | 90 days, extended by use, revocable at once, no refresh token |
| Scopes | `read`, `build`, `approve`, `manage`, `account`, and `operator`, which is requested separately and lasts 12 hours |
| Errors | `{"error": {"code", "message", "field"?, "details"?, "request_id"}}`. Clients branch on `code` and show their own words. `message` is a fixed text per code and repeats nothing that somebody wrote |
| Lists | `{"items", "next"}`. Builds and the audit log come newest first in pages, `?limit=30&before=<cursor>`, with `limit` at most 100. Other lists come whole. An empty `next` is the end |
| Format | IDs are strings, times RFC 3339 in UTC, and a limit that does not apply is `null` |
| Repeats | Starting a build and building again need an `Idempotency-Key`. It has up to 200 printable ASCII characters without spaces, and the server keeps it for 24 hours per person, whatever device it came from. The same key and body return the builds that the first request made with status 201, another body `idempotency_conflict`. A repeat waits up to 10 seconds for a first request that still runs, and then gets status 503 with `Retry-After`. A refused request leaves its key free |
| Versions | `NSGo-Cloud-Client: ios/1.2.0` names the client. One older than [`LABIC_BUILD_MINIMUM_CLIENTS`](builds.md#settings) gets status 426 and `client_outdated`, except from `/meta`. A client without a name is served |
| Limits | Reads 120 a minute per token, changes 60 a minute per person, sign-in 10 a minute per IP address, and 2 waiting log requests per token. Beyond them, status 429 with `Retry-After` in seconds. When 200 log requests wait on one server, further ones are answered at once |

## Error codes

| Code | Status | Meaning |
|------|--------|---------|
| `unauthenticated` | 401 | No token, or one that expired or was revoked. Also a wrong sign-in or pairing code |
| `access_required` | 403 | The deployment is closed, and this GitHub account has no access |
| `forbidden_role`, `forbidden_scope` | 403 | The member's role, or the token's scopes, do not allow it |
| `workspace_suspended`, `account_too_new` | 403 | The workspace may not build now. A suspended one cannot be converted or deleted either |
| `terms_required` | 403 | The person has not accepted the current version of the terms and the privacy policy, which a sign-in on the web asks for. The routes of `/me`, the workspace, its members and declining an invitation work without, so a person can leave |
| `plan_required`, `apple_plan_required`, `private_plan_required` | 402 | The plan does not include this |
| `credits_exhausted`, `builds_exhausted` | 402 | The month's credits or builds are used up |
| `packages_exhausted` | 402 | The workspace's packages take all of the plan's storage, or the month's downloads are used up. Downloads still work |
| `free_builds_paused` | 403 | The deployment has spent what it sets aside for free builds. The message names the day when they start again |
| `not_found` | 404 | It does not exist, or not for this user |
| `invalid_field`, `target_unavailable`, `ref_not_found` | 400 | The request is wrong; `field` names the part |
| `already_ended`, `approval_mismatch`, `idempotency_conflict` | 409 | It changed in the meantime |
| `signing_required` | 409 | The packages could not be signed. The message says what is missing. `"signing": "optional"` in `StartBuild` builds without |
| `nsgo_outdated` | 400 | The app's `go.mod` requires a version of NSGo that is too old |
| `ref_ambiguous` | 409 | A branch and a tag have the name in `ref`. Send `refs/heads/<name>` or `refs/tags/<name>` |
| `already_exists` | 409 | The member or trigger is there already |
| `limit_reached` | 409 | The workspace has the most of these that the server allows on any plan |
| `last_owner` | 409 | The change would leave a workspace without an owner. When an account cannot be deleted for this reason, `details` lists the workspaces as `[{"id", "name"}]` |
| `subscription_active` | 409 | A subscription still pays for the workspace, so it cannot be deleted yet |
| `account_in_use` | 409 | The account still has agents, cloud accounts or jobs, so it cannot be deleted yet |
| `personal_workspace` | 409 | Personal workspaces have no other members, and go only with their account |
| `client_outdated` | 426 | Update the client |
| `rate_limited` | 429 | Wait for `Retry-After` |
| `internal` | 500, 503 | Report `request_id`. With 503, try again after `Retry-After` |
| `github_unconfirmed` | 502 | GitHub did not confirm access to the repository |
| `mail_unsent` | 502 | The mail server did not take a message. Only the web pages send mail |

## Sign-in

1. The client opens `/oauth/authorize` with `response_type=code`, `client_id` (`app` or `cli`), `redirect_uri`, `scope`, `state`, an S256 `code_challenge` and `device`, the name shown in the list of signed-in devices.
2. The person signs in with GitHub if needed and agrees on a page that names the device and the scopes.
3. The server redirects to `redirect_uri` with `state` and a code that works once within a minute, or with `error=access_denied`. The address must be exactly `dev.nsgo.cloud:/auth` for `app` and `http://127.0.0.1:<port>` for `cli`. A request with anything wrong gets a page with the reason and leads nowhere.
4. `POST /auth/token` exchanges the code and the PKCE verifier for a token. The first attempt uses the code up, whatever comes of it.

**Pairing:** the page `/devices` of a signed-in person shows a code such as `7K3M-9QXA-T2VD` to type and the address `https://<server>/pair#code=<code>`, as a QR code to scan and as text to paste. It works once within 5 minutes, and a new code replaces it. `POST /auth/pair` exchanges it and ignores case, dashes and spaces. The code follows a `#`, so a browser that opens the address does not send it.

The same page lists the signed-in devices and signs them out. A person keeps at most 50; one more signs out the one that was not used for the longest time. A token also stops while the server does not allow its person to sign in.

**The scope `operator`** goes only to the people in [`LABIC_OPERATOR_GITHUB_IDS`](builds.md#settings), whose `Me.operator` is true. A client asks for it alone, in a sign-in of its own, so the token that runs the server cannot read builds, and one that reads builds cannot run the server. It ends after 12 hours whatever its use, and at once when its person leaves the list. Customers see `operator` in their audit log, never a name.

## Routes

| Route | Role, scope | Request and answer |
|-------|-------------|--------------------|
| `GET /meta` | none | `Meta` |
| `POST /auth/token`, `/auth/pair` | none | `TokenRequest`, `PairRequest` → `Token` |
| `GET /me` | `read` | `Me` |
| `DELETE /me` | `account` | Deletes the account and the personal workspace, and cannot be undone, so ask the person first. 409 `last_owner` while workspaces need a new owner; `details` lists them. Also 409 `subscription_active` and `account_in_use` |
| `GET /me/tokens`, `DELETE /me/tokens/{id}` | `account` | `TokenInfo` list. The id `current` is the token of the request, which any scope may end |
| `PUT`, `DELETE /me/devices/{id}` | `read` | `Device`, for [messages to phones](builds.md#messages-to-phones). A token has one, and it ends with the token. `Me.push_platforms` says which platforms the server sends to |
| `POST /invitations/{id}/accept`, `/decline` | `account` | → `WorkspaceRef` |
| `GET /workspaces/{w}` | viewer, `read` | `Workspace` |
| `GET /workspaces/{w}/repositories`, `/targets` | viewer, `read` | `Repository`, `Target` lists |
| `GET /workspaces/{w}/builds` | viewer, `read` | `status` (repeatable), `repository`, `target`, `mine=true` → `Build` list |
| `POST /workspaces/{w}/builds` | developer, `build` | `StartBuild` → 201 `BuildDetail` |
| `POST /workspaces/{w}/builds/batch` | developer, `build` | `StartBuilds` → 201 `Build` list, see [several targets](#several-targets) |
| `GET /builds/{id}` | viewer, `read` | `BuildDetail` |
| `POST /builds/{id}/cancel` | developer, `build` | → `BuildDetail` |
| `POST /builds/{id}/retry` | developer, `build` | `RetryBuild` → 201 `BuildDetail` |
| `POST /builds/{id}/approve`, `/reject` | admin, `approve` | `Approval` → `BuildDetail`, see [approval](#approval) |
| `GET /builds/{id}/logs` | viewer, `read` | [Logs](#logs) |
| `POST /builds/{id}/packages/{p}/link` | viewer, `read` | `{"purpose": "download" or "install"}` → `PackageLink` |
| `GET /workspaces/{w}/members` | viewer, `read` | `Member` list |
| `PATCH`, `DELETE /workspaces/{w}/members/{id}` | admin, `manage` | `{"role"}` → `Member` |
| `POST /workspaces/{w}/invitations` | admin, `manage` | `Invite` → `Invitation` |
| `GET /workspaces/{w}/hosts` | viewer, `read` | `Host` list |
| `GET /workspaces/{w}/audit` | admin, `read` | `Event` list |
| `PATCH /workspaces/{w}/signing` | admin, `manage` | `Signing`. While paused, builds that sign wait in the queue, also one whose machine is on its way, and `Workspace.signing_paused` is true |
| `GET /operator/health`, `/queue`, `/hosts`, `/activity` | `operator` | `OperatorHealth`, `OperatorQueue`, `Host` list, `OperatorActivity` |
| `POST /operator/workspaces/{w}/suspend`, `/resume` | `operator` | `{"reason"}` |
| `PUT /operator/launches` | `operator` | `Launches` |

The types are in [`cloudapi/api.go`](../cloudapi/api.go). Some parts of `BuildDetail` need a word:

- `rights` is what this token may do now, from the role, the scopes and the state of the build.
- `reason` says why a build ended, or what a queued one waits for: an approval, a stop, paused signing, the budget, the plan's builds at one time, a next try, or a free machine with the number of builds before it. It is a text for people and changes while the build waits. It is empty when the build starts at this moment.
- `cancelled_by` is the login of who cancelled the build, and `rejection` has who rejected it with what they wrote, for apps that say it in their own language. `reason` says it in English.
- `signed_with` names what signs the packages. While the build waits for an approval, it names all that the build would get, its own variables and files included.
- `failure_excerpt` has up to 20 lines around the last error of a failed build, with the ids and the masked text of the log. It is empty for other builds and after the log is deleted.

### Approval

In a repository that [asks for it](cloud/signing.md#approve-builds-before-they-sign), a build that would get signing credentials has the status `awaiting_approval` and no machine, until an owner or admin decides. After 7 days it is `cancelled`. A build can also come back to this status from `launching`, when a credential or the setting was added after it started.

`Approval` repeats `commit_sha`, `target` and `channel` of the build that the person saw, and `reason` may explain a rejection in up to 300 characters. Anything else than the build's own values gets `approval_mismatch`, as does a decision about a build that does not wait or that someone else approved. The same decision of the same person again returns the build as it is, so it needs no `Idempotency-Key`. An approved build continues in the queue with `approved_by`, and a rejected one is `cancelled` with `rejection`.

### Several targets

`StartBuilds` is `StartBuild` with `targets` in place of `target`. It makes one build for each, in the order of the request and all of the commit that `ref` points at then. A server that has the route lists `build_batch` in `Meta.features`.

- **All or none.** The limits of the plan are checked for all builds in one transaction. When one of them is refused, none exists, and the answer is the error of that one. If it is about a single target, `details` is `{"target": "<id>"}`.
- **One idempotency key** covers the request. A repeat gets the same builds, in the state they have by then.
- An empty list, or a target twice, is `invalid_field`.

The older route with one target stays as it is.

## Logs

`GET /builds/{id}/logs` answers `{"lines": [{"id", "text"}], "status", "next", "done"}`, oldest line first.

| Parameter | Lines |
|-----------|-------|
| `tail=300` | The last 300 |
| `before=<id>` | The ones before a line |
| `after=<id>&wait=20` | The ones after it. Without any, the answer waits until a line arrives, the status changes or 20 seconds pass |

`next` is the `after` of the next request. `done` says that the build ended and no line follows.

A page has at most 1,000 lines, 500 with `before`, and about 1 MB of text, so `tail` can return fewer lines than it asked for. A server that stops answers the waiting requests at once, with what it has.

## Package links

A link's `url` needs no token, works for 5 minutes for whoever has it, and supports `Range`. It leads to the package bucket, or to the server when packages are in a directory. Clients must not send the token to it, which both refuse, and check the file against `sha256` before using it. The audit log records that a member asked for a link.

## The Go client

`cloudapi.Client` has one method per route. Each attempt ends after 15 seconds, plus the time a log request waits. Reads, and changes with an idempotency key, are tried up to three times after a lost connection, a gateway error or a rate limit of at most 5 seconds. Other changes are sent once. It follows no redirects.

- `Unknown(err)` says that a change may have happened.
- `KeySettled(err)` says that the next change needs a new key. Until then, repeat the change with the same one.
- `Unreachable(err)` says that no NSGo Cloud server answered.
- `All` goes through a list, and `FollowLogs` through a growing log across lost connections.
