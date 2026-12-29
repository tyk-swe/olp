# Antigravity enrollment and controlled code mode

This plugin enrolls an existing Antigravity account through headless Google
OAuth. Enrollment does not prove subscription entitlement, live inference,
allowance, account health or a working live OpenCode tool session. No current
model or live subscription workflow is qualified.

## Installation and enrollment

Build the confined plugin from the repository root:

```sh
GOOS=wasip1 GOARCH=wasm CGO_ENABLED=0 GOFLAGS= go build -mod=readonly -trimpath -buildvcs=false -buildmode=c-shared -o antigravity.wasm ./internal/code/auth/antigravity/plugin
```

Install the module through `POST /api/v1/plugins` with
`Content-Type: application/wasm`, or the console's Plugins page, and approve
its four declared origins (`https://accounts.google.com`,
`https://oauth2.googleapis.com`, `https://openidconnect.googleapis.com` and
`https://daily-cloudcode-pa.googleapis.com`).

The operator must supply an authorized Google desktop OAuth client and configure
its public `client_id` provider option. Use the installed plugin digest as
`profile_revision` in a project-owned provider configuration:

```json
{
  "kind": "plugin",
  "auth_mode": "grant",
  "profile_id": "antigravity-subscription",
  "profile_revision": "<installed-plugin-digest>",
  "options": {
    "plugin_options": {
      "client_id": "<your-google-desktop-client-id>.apps.googleusercontent.com"
    }
  }
}
```

Start [grant enrollment](../../../../../docs/use/plugins.md#grant-enrollment)
and open the returned URL. Optionally send the provider draft ETag in
`If-Match` when starting enrollment to reject stale changes.
The flow uses PKCE S256 and offline authorization. OLP does not run a local
callback listener. After consent, copy the loopback callback URL even if the
browser reports a connection error.

Complete enrollment through the masked grant input with JSON containing
`callback_url` and `client_secret`. The secret comes from the operator's Google
OAuth client configuration, and you must not put it in provider options, URLs,
logs or shared configuration. Replace both placeholders in this format before
submitting:

```json
{
  "callback_url": "http://127.0.0.1:51121/oauth-callback?code=...&state=...",
  "client_secret": "..."
}
```

OLP stores the client secret and refresh token together in the encrypted
refresh grant. The PKCE session also uses encrypted enrollment storage.

OLP reads the stable subject from authenticated Google OpenID userinfo and
verifies an existing Cloud Code Assist project through
`https://daily-cloudcode-pa.googleapis.com/v1internal:loadCodeAssist`. Email
and unverified local token claims never establish the principal. Enrollment
refuses accounts without that project and does not call onboarding or
inference. Refresh verifies the subject and project again and rejects any
change while retaining the original account identity.

## Controlled translation target

The upstream base is `https://daily-cloudcode-pa.googleapis.com`. Unary
requests dispatch to `v1internal:generateContent` and streaming requests
dispatch to `v1internal:streamGenerateContent` with `alt=sse`, authorized with
bearer `Authorization`.

The controlled target requires the route administrator to enable
`translation` (**Translate between client protocols** in the route
editor) and publish the route. Generated OpenCode configuration declares
eligible models under `olp-antigravity`, using the existing Chat Completions
ingress (`v1/chat/completions`) with `@ai-sdk/openai-compatible`. The internal
target wraps canonical Gemini requests in the Cloud Code Assist
`project`, `model` and `request` envelope. Only explicitly configured `gemini-`
model IDs are eligible for this target, which is a routing restriction rather
than a current model inventory or live acceptance claim.

With `translation` published, Claude Code Messages, Codex CLI Responses and
OpenCode Chat Completions reach this target over HTTP unary or SSE with one
candidate. Requests translate through the shared Gemini codec, so text, images,
documents and function tools follow the gateway's transformed-route rules.
Request aliases require the independent model rewriting policy. WebSocket,
public Gemini ingress and server tools remain unsupported.
The gateway's Antigravity compatibility
profile shapes the Cloud Code Assist envelope and rewrites recognized phrases
that identify another coding client. The
gateway settles observed Gemini terminal usage independently of whether the
client requested usage disclosure. Cancellation stops upstream work, and a
partial response has unknown usage unless authoritative terminal counters were
observed.

The [response decoder](../../../../gateway/code/antigravity.go) accepts
`thought` and `thoughtSignature` alongside text and function calls. For
[reasoning across turns](../../../../../docs/use/compatibility.md#reasoning-across-turns),
return the complete assistant turn unchanged. Chat clients must opt in to
[stateless reasoning](../../../../../docs/use/clients.md#stateless-chat-reasoning)
to receive the opaque replay field. The gateway can restore signed parts
for the same account and model.

Grounding metadata, unexpected part fields and function-call fields other
than `id`, `name` and `args` still return `code_upstream_unsupported_state`.
Authoritative terminal usage already observed still settles. Fixture
coverage does not establish live tool or subscription support.

Authentication follows the
[Google native OAuth guide](https://developers.google.com/identity/protocols/oauth2/native-app),
[OpenID discovery](https://accounts.google.com/.well-known/openid-configuration),
[OpenID Connect guide](https://developers.google.com/identity/openid-connect/openid-connect)
and [Thinking guide](https://ai.google.dev/gemini-api/docs/thinking), checked on
2026-10-30. The private Cloud Code Assist envelope and project lookup are
source-observed behavior in CLIProxyAPI commit
`90c447d3a8727d115aa7552ec93ce023736ed492`, specifically
`internal/auth/antigravity/auth.go` and
`internal/runtime/executor/antigravity_executor.go`. This plugin does not copy
that project's client secret, rewrite reasoning signatures or probe inference.
Gateway compatibility shaping is documented in code mode.

## One-time credential import

The management import accepts a narrow Antigravity migration JSON envelope and
does not extract arbitrary IDE authentication stores. The envelope requires
`type` equal to `"antigravity"`, `access_token`, `refresh_token`, `client_id`
and `client_secret`. The `client_id` and `client_secret` must be the original
OAuth client authorization that issued the refresh token, and `client_id` must
match this provider's public `client_id` option. A raw token export without the
original client authorization cannot be refreshed. Re-enroll with an
operator-authorized OAuth client when that authorization is unavailable, and
never substitute another client's credentials.

The supported field names follow the flat token export in the pinned
CLIProxyAPI `sdk/auth/antigravity.go`, commit
`90c447d3a8727d115aa7552ec93ce023736ed492`, inspected on 2026-10-30. That
export omits client authorization, so the unmodified file alone is
insufficient. No vendor client secret is included in OLP. Optional export
metadata includes `expired` as RFC3339, positive integer `expires_in` and
`timestamp`, string `email` and string `project_id`. A supplied expiry must be
in the future and no more than ten years away. A supplied project must match
the authenticated project. Email and local timestamps do not establish
identity. Other fields, duplicate JSON members, service account credentials and
raw IDE stores are rejected.

In the console, open **Code mode -> Accounts**, select the provider connection
in the account editor and expand **Or import migration JSON once**.
Load or paste the envelope, choose **Import Antigravity credentials** and save
the account to associate the returned credential. Through the management API, call
`POST /api/v1/providers/{provider_id}/antigravity-import` with an optional
`If-Match` header and a JSON body with `credentials` containing the envelope as
JSON text, plus an optional `slot_id` to select an existing slot. This uses the
same configure authorization and CSRF requirements as enrollment.

OLP authenticates the original access token against the fixed Google userinfo
and Cloud Code Assist `loadCodeAssist` endpoints. It then refreshes through the
trusted subscription plugin using the original client authorization and requires
the same verified subject and project. Unverified local claims cannot establish
either identity. An occupied slot must retain its principal. Import uses the
shared encrypted grant storage, checks the provider revision again before
staging and returns no credential material. OLP owns refresh after import, so
stop using the old local credentials to avoid competing refreshes. Import does
not synchronize files, probe inference or add signed-state compatibility.

See [code mode](../../../../../docs/use/code-mode.md) for routes and client
configuration, and [qualification](../../../../../docs/develop/qualification.md)
for release gates and qualification scope.
