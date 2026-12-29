# OpenDesign Go accounts

This plugin enrolls OpenDesign Go runtime API keys for code-mode accounts. The
operator opens the Cloud API keys page and pastes a runtime key, which starts
with `sk-amr-`. OLP stores it encrypted as the grant's access token and
identifies it by a profile-scoped fingerprint. Enrollment makes no upstream
call and performs no inference. The ordinary signing hook refuses probes and
ordinary routes, so the key serves only code-mode routes.

## Profile and protocol dispatch

| Profile | Upstream | Key page |
| --- | --- | --- |
| `opendesign-go` | `https://amr-link.open-design.ai` | `https://open-design.ai/cloud/api-keys` |

OpenDesign Go serves every model on Chat Completions (`v1/chat/completions`),
Anthropic Messages (`v1/messages`), and Responses (`v1/responses`). All three
paths use `Authorization: Bearer`. OpenDesign's official OpenCode guide uses
an OpenAI-compatible custom provider against `/v1`, while Claude Code uses
Messages and Codex CLI uses Responses. Generated OpenCode configuration uses
the `opendesign-go` provider over Chat Completions, and Codex CLI posts to the
route's `/responses` path, which maps to `v1/responses` upstream.

Because every model is served on all three native paths, each client is
available without protocol translation. Publishing the route with
[`translation`](../../../../docs/use/code-mode.md#cross-protocol-translation-and-identity-policies)
also keeps the route usable with translated clients.

## Upstream evidence

The [Cloud API help page](https://open-design.ai/help/cloud-api/) documents
the API key and coding-agent setup, the
[OpenDesign Go FAQ](https://go.open-design.ai/faq) describes the common
gateway and model catalog, and the
[OpenCode setup guide](https://go.open-design.ai/blog/use-opendesign-go-in-opencode)
documents the `https://amr-link.open-design.ai/v1` OpenAI-compatible root.
Model IDs keep their dotted versions, such as `deepseek-v4.1-flash` and
`claude-haiku-5.5`. Runtime keys start with `sk-amr-`. Control keys start with
`vela_ctrl_` and work only on the control plane at `https://amr-api.open-design.ai`,
so this plugin rejects them.

## Installation and enrollment

Build the confined plugin from the repository root:

```sh
GOOS=wasip1 GOARCH=wasm CGO_ENABLED=0 GOFLAGS= go build -mod=readonly -trimpath -buildvcs=false -buildmode=c-shared -o opendesign-go.wasm ./internal/code/plans/opendesign-go
```

Install it through `POST /api/v1/plugins` with `Content-Type: application/wasm`,
or the console's Plugins page, and approve its origins
`https://amr-link.open-design.ai` and `https://open-design.ai`.
Use the digest as `profile_revision` in the `configuration` of a project-owned provider.

```json
{
  "kind": "plugin",
  "auth_mode": "grant",
  "profile_id": "opendesign-go",
  "profile_revision": "<installed-plugin-digest>"
}
```

1. Call `POST /api/v1/providers/{provider_id}/grant-enrollments`. Optionally
   send the current provider draft ETag in `If-Match` to reject stale changes.
   The response gives the Cloud API
   keys page as `authorization_url` with `input` set to `"secret"`.
2. Create or copy a runtime key there, then call
   `POST /api/v1/providers/{provider_id}/grant-enrollments/{enrollment_id}/continue`
   with `{"input": "<key>"}`. Completion returns the credential ID and the
   principal `opendesign-go:<sha-256 hex>`.
3. Create the code account with that credential. Its health starts `unknown`.
   Do not invoke ordinary provider activation, certification or probing.

OLP records no expiry or refresh token for a pasted key. The issuer can
still revoke it. A replacement key has a different principal. Enroll it,
create an account for that credential and add it to the pool. Revoke the old
credential version when you retire it. Conversations pinned to the revoked
account must start again.

## Allowance observation

OpenDesign's Coding Plan allowance is readable only with a separate control
key on the control-plane host `https://amr-api.open-design.ai`. Runtime keys
cannot read quota, so this adapter has no active allowance read. Ordering uses
account weights plus cooldown. OpenDesign reports `allowance_signal` as `none`.

## Cooldowns

On HTTP 402 or 429 JSON error responses, recognized quota and balance codes
(`quota_exhausted`, `insufficient_quota`, `insufficient_balance`) set a
credential-scoped `quota` cooldown. HTTP 403 `tier_model_not_entitled` and
`tier_request_kind_not_entitled` set a model-scoped `entitlement` cooldown.
HTTP 400 or 429 `tier_limit_exceeded` responses for membership concurrency
limits set a credential-scoped `concurrency` cooldown, and membership RPM
limits set a credential-scoped `rate` cooldown, honoring the message's reset
time or `Retry-After`. HTTP 429 `model_limit_exceeded` sets a model-scoped
`quota` cooldown honoring reset timestamps after `resets at `, `resets `, or
`try again after ` (case-insensitive), `rate_limit_exceeded`,
`rate_limit_error`, and `too_many_requests` set a credential-scoped `rate`
cooldown, and HTTP 503 `upstream_rate_limited` sets a model-scoped `capacity`
cooldown. These envelopes do not prove nonexecution
and cannot authorize replay.

See [code mode](../../../../docs/use/code-mode.md) for routes and client
configuration, and [qualification](../../../../docs/develop/qualification.md)
for qualification lanes and release gates. OpenDesign's terms govern its use,
and OLP cannot guarantee that OpenDesign accepts pooled use through a gateway.
