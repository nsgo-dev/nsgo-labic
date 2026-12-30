# NSGo Cloud API

The contract between an NSGo Cloud server and its clients: the [phone app](phone-app.md), command line tools and other programs. The Go package [`cloudapi`](../cloudapi) holds its types, error codes and a client, on the standard library only.

**The server answers only the first part so far:** `/meta`, `/auth/token`, `/auth/pair`, `GET /me`, `/me/tokens` and `/me/devices`, when it runs with builds. It answers every other route with `not_found`, does not give the scope `operator`, and serves every version of a client. The clients run their tests and the demo against `cloudapi/sandbox`, a server in memory that speaks this contract.

## Rules

| Topic | Rule |
|-------|------|
| Base | `/api/cloud/v1`. Additive changes stay in v1, so clients ignore fields they do not know |
| Sign-in | `Authorization: Bearer <token>`. Cookies are ignored |
| Rights | The smaller of the member's role and the token's scopes, checked per request |
| Tokens | 90 days, extended by use, revocable at once, no refresh token |
| Scopes | `read`, `build`, `approve`, `manage`, `account`, and `operator`, which is requested separately and lasts 12 hours |
| Errors | `{"error": {"code", "message", "field"?, "details"?, "request_id"}}`. Clients branch on `code` and show their own words |
| Lists | `?limit=30&before=<cursor>` returns `{"items", "next"}`, newest first. An empty `next` is the end. `limit` is at most 100 |
| Format | IDs are strings, times RFC 3339 in UTC, and a limit that does not apply is `null` |
| Repeats | Starting a build, building again and approving need an `Idempotency-Key`. The server keeps a key for 24 hours per user. The same key and body return the build that the first request made, another body `idempotency_conflict`. A refused request leaves its key free |
| Versions | `NSGo-Cloud-Client: ios/1.2.0` names the client. One that is too old gets status 426 and `client_outdated`, except from `/meta` |
| Limits | Reads 120 a minute per token, changes 60 a minute per person, sign-in 10 a minute per IP address, and 2 waiting log requests per token. Beyond them, status 429 with `Retry-After` in seconds |

## Error codes

| Code | Status | Meaning |
|------|--------|---------|
| `unauthenticated` | 401 | No token, or one that expired or was revoked. Also a wrong sign-in or pairing code |
| `access_required` | 403 | The deployment is closed, and this GitHub account has no access |
| `forbidden_role`, `forbidden_scope` | 403 | The member's role, or the token's scopes, do not allow it |
| `workspace_suspended`, `account_too_new` | 403 | The workspace may not build now |
| `plan_required`, `apple_plan_required`, `private_plan_required` | 402 | The plan does not include this |
| `credits_exhausted`, `builds_exhausted` | 402 | The month's credits or builds are used up |
| `not_found` | 404 | It does not exist, or not for this user |
| `invalid_field`, `target_unavailable`, `ref_not_found` | 400 | The request is wrong; `field` names the part |
| `already_ended`, `approval_mismatch`, `idempotency_conflict` | 409 | It changed in the meantime |
| `signing_required` | 409 | The packages could not be signed. The message says what is missing. `"signing": "optional"` in `StartBuild` builds without |
| `ref_ambiguous` | 409 | A branch and a tag have the name in `ref`. Send `refs/heads/<name>` or `refs/tags/<name>` |
| `already_exists` | 409 | The member or trigger is there already |
| `limit_reached` | 409 | The workspace has the most of these that the server allows on any plan |
| `last_owner` | 409 | The change would leave a workspace without an owner |
| `personal_workspace` | 409 | Personal workspaces have no other members |
| `client_outdated` | 426 | Update the client |
| `rate_limited` | 429 | Wait for `Retry-After` |
| `internal` | 500 | Report `request_id` |
| `github_unconfirmed` | 502 | GitHub did not confirm access to the repository |
| `mail_unsent` | 502 | The mail server did not take a message. Only the web pages send mail |

## Sign-in

1. The client opens `/oauth/authorize` with `response_type=code`, `client_id` (`app` or `cli`), `redirect_uri`, `scope`, `state`, an S256 `code_challenge` and `device`, the name shown in the list of signed-in devices.
2. The person signs in with GitHub if needed and agrees on a page that names the device and the scopes.
3. The server redirects to `redirect_uri` with `state` and a code that works once within a minute, or with `error=access_denied`. The address must be exactly `dev.nsgo.cloud:/auth` for `app` and `http://127.0.0.1:<port>` for `cli`. A request with anything wrong gets a page with the reason and leads nowhere.
4. `POST /auth/token` exchanges the code and the PKCE verifier for a token. The first attempt uses the code up, whatever comes of it.

**Pairing:** the page `/devices` of a signed-in person shows a code such as `7K3M-9QXA-T2VD` to type and the address `https://<server>/pair#code=<code>`, as a QR code to scan and as text to paste. It works once within 5 minutes, and a new code replaces it. `POST /auth/pair` exchanges it and ignores case, dashes and spaces. The code follows a `#`, so a browser that opens the address does not send it.

The same page lists the signed-in devices and signs them out. A person keeps at most 50; one more signs out the one that was not used for the longest time. A token also stops while the server does not allow its person to sign in.

## Routes

| Route | Role, scope | Request and answer |
|-------|-------------|--------------------|
| `GET /meta` | none | `Meta` |
| `POST /auth/token`, `/auth/pair` | none | `TokenRequest`, `PairRequest` → `Token` |
| `GET /me` | `read` | `Me` |
| `DELETE /me` | `account` | 409 while workspaces need a new owner; `details` lists them |
| `GET /me/tokens`, `DELETE /me/tokens/{id}` | `account` | `TokenInfo` list. The id `current` is the token of the request, which any scope may end |
| `PUT`, `DELETE /me/devices/{id}` | `read` | `Device`. A token has one, and it ends with the token |
| `POST /invitations/{id}/accept`, `/decline` | `account` | → `WorkspaceRef` |
| `GET /workspaces/{w}` | viewer, `read` | `Workspace` |
| `GET /workspaces/{w}/repositories`, `/targets` | viewer, `read` | `Repository`, `Target` lists |
| `GET /workspaces/{w}/builds` | viewer, `read` | `status` (repeatable), `repository`, `target`, `mine=true` → `Build` list |
| `POST /workspaces/{w}/builds` | developer, `build` | `StartBuild` → 201 `BuildDetail` |
| `GET /builds/{id}` | viewer, `read` | `BuildDetail` |
| `POST /builds/{id}/cancel` | developer, `build` | → `BuildDetail` |
| `POST /builds/{id}/retry` | developer, `build` | `RetryBuild` → 201 `BuildDetail` |
| `POST /builds/{id}/approve`, `/reject` | per repository, `approve` | `Approval` → `BuildDetail` |
| `GET /builds/{id}/logs` | viewer, `read` | [Logs](#logs) |
| `POST /builds/{id}/packages/{p}/link` | viewer, `read` | `{"purpose": "download" or "install"}` → `PackageLink` |
| `GET /workspaces/{w}/members` | viewer, `read` | `Member` list |
| `PATCH`, `DELETE /workspaces/{w}/members/{id}` | admin, `manage` | `{"role"}` → `Member` |
| `POST /workspaces/{w}/invitations` | admin, `manage` | `Invite` → `Invitation` |
| `GET /workspaces/{w}/hosts` | viewer, `read` | `Host` list |
| `GET /workspaces/{w}/audit` | admin, `read` | `Event` list |
| `PATCH /workspaces/{w}/signing` | admin, `manage` | `Signing`; while paused, builds that sign wait |
| `GET /operator/health`, `/queue`, `/hosts`, `/activity` | `operator` | `OperatorHealth`, `OperatorQueue`, `Host` list, `OperatorActivity` |
| `POST /operator/workspaces/{w}/suspend`, `/resume` | `operator` | `{"reason"}` |
| `PUT /operator/launches` | `operator` | `Launches` |

The types are in [`cloudapi/api.go`](../cloudapi/api.go).

## Logs

`GET /builds/{id}/logs` answers `{"lines": [{"id", "text"}], "status", "next", "done"}`, oldest line first.

| Parameter | Lines |
|-----------|-------|
| `tail=300` | The last 300 |
| `before=<id>` | The ones before a line |
| `after=<id>&wait=20` | The ones after it. Without any, the answer waits until a line arrives, the status changes or 20 seconds pass |

`next` is the `after` of the next request. `done` says that the build ended and no line follows.

## Package links

A link's `url` needs no token, works for a few minutes and supports `Range`. Clients must not send the token to it, and check the file against `sha256` before using it.

## The Go client

`cloudapi.Client` has one method per route. Each attempt ends after 15 seconds, plus the time a log request waits. Reads, and changes with an idempotency key, are tried up to three times after a lost connection, a gateway error or a rate limit of at most 5 seconds. Other changes are sent once. It follows no redirects.

- `Unknown(err)` says that a change may have happened.
- `KeySettled(err)` says that the next change needs a new key. Until then, repeat the change with the same one.
- `Unreachable(err)` says that no NSGo Cloud server answered.
- `All` goes through a list, and `FollowLogs` through a growing log across lost connections.
