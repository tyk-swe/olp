# OpenCode Go accounts

This plugin enrolls OpenCode Go API keys for code-mode accounts. The operator
pastes a key from the OpenCode console, and OLP stores it encrypted as the
grant's access token while identifying it by a profile-scoped fingerprint.
Enrollment makes no upstream call and performs no inference. The ordinary
signing hook refuses probes and ordinary routes, so the key serves only
code-mode routes.

## Profile and protocol dispatch

| Profile | Enrolled address | Key page |
| --- | --- | --- |
| `opencode-go` | `https://opencode.ai/zen/go/v1` | `https://opencode.ai/auth` |

OLP retains the enrolled address for plugin validation and dispatches on the same
origin under `/inference/go`. The [Go harness guide](https://opencode.ai/docs/console/harnesses)
documents Chat Completions (`openai/v1/chat/completions`), Messages
(`anthropic/v1/messages`) and Responses (`openai/v1/responses`) for all Go text
models. OLP sends the account key as a bearer token on all three HTTP paths.

OpenCode and Pi setup uses Chat Completions. Claude Code uses Messages and
Codex CLI uses Responses over HTTP. A supported native request keeps its client
headers. See [Go session requirements](https://opencode.ai/docs/console/go)
and [automatic request handling](../../../../docs/use/code-mode.md#automatic-request-handling).

## Installation and enrollment

Build the confined plugin from the repository root:

```sh
GOOS=wasip1 GOARCH=wasm CGO_ENABLED=0 GOFLAGS= go build -mod=readonly -trimpath -buildvcs=false -buildmode=c-shared -o opencode-go.wasm ./internal/code/plans/opencode-go
```

Install it through `POST /api/v1/plugins` with `Content-Type: application/wasm`,
or the console's Plugins page, and approve its origin `https://opencode.ai`.
Use the digest as `profile_revision` in the `configuration` of a project-owned provider.

```json
{
  "kind": "plugin",
  "auth_mode": "grant",
  "profile_id": "opencode-go",
  "profile_revision": "<installed-plugin-digest>"
}
```

1. Call `POST /api/v1/providers/{provider_id}/grant-enrollments`. Optionally
   send the current provider draft ETag in `If-Match` to reject stale changes.
   The response gives the OpenCode
   console as `authorization_url` with `input` set to `"secret"`.
2. Subscribe to Go there and copy the key, then call
   `POST /api/v1/providers/{provider_id}/grant-enrollments/{enrollment_id}/continue`
   with `{"input": "<key>"}`. Completion returns the credential ID and the
   principal `opencode-go:<sha-256 hex>`.
3. Create the code account with that credential. Its health starts `unknown`.
   Do not invoke ordinary provider activation, certification or probing.

OLP records no expiry or refresh token for a pasted key. The issuer can
still revoke it. A replacement key has a different principal. Enroll it,
create an account for that credential and add it to the pool. Revoke the old
credential version when you retire it. Conversations pinned to the revoked
account must start again.

## Allowance charge observation

When upstream usage includes a `usage.opencode` object, OLP records
`allowance_charge` on attempt diagnostics, capturing recognized `billing_source`
values (`free`, `balance`, `go`, `go-plus` or `byok`), optional `list_cost`,
`allowance` and `cost` amounts, and reported token counts (`input`, `output`,
`reasoning`, `cache_read`, `cache_write_5m` and `cache_write_1h`). This field
is an observation only and never influences account admission or ordering.
OpenCode Go reports `allowance_signal` as `none` and has no qualified replay
proof.

## Cooldowns

On HTTP 429 and 403 JSON error responses, OLP classifies recognized error codes
and types into typed cooldowns using `Retry-After` or the default backoff.
Quota errors (`insufficient_quota`, `quota_exceeded`, `plan_limit_exceeded`,
`allowance_exceeded`) set a credential-scoped `quota` cooldown, rate errors
(`rate_limit_error`, `rate_limit_exceeded`, `too_many_requests`) set a
credential-scoped `rate` cooldown, overload errors (`overloaded_error`,
`server_overloaded`, `service_unavailable`) set a model-scoped `capacity`
cooldown, and HTTP 403 entitlement denials (`forbidden`, `permission_error`,
`invalid_session`, `client_unsupported`) set a credential-scoped `entitlement`
cooldown. These envelopes do not prove nonexecution and cannot authorize
replay.

See [code mode](../../../../docs/use/code-mode.md) for routes and client
configuration, and [qualification](../../../../docs/develop/qualification.md)
for qualification lanes and release gates. OpenCode Go's terms govern its use,
and while OLP applies OpenCode compatibility shaping, it cannot guarantee
that OpenCode accepts their use through a gateway.
