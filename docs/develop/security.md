# Security architecture

This guide describes the security architecture that protects an OpenLLMProxy
installation. It covers trust boundaries, principals, authorization, secret
handling, plugin confinement, database roles, network egress and the contract
for public responses. The sections name the module that owns each rule, and
tests connect the implemented rule to the behavior described here.

Report suspected vulnerabilities privately through the
[security policy](../../SECURITY.md).

## Trust boundaries

| Boundary | What crosses it | How it is protected |
| --- | --- | --- |
| Edge to public listener | Console, management API and inference traffic | The edge terminates TLS. OLP classifies each path's surface (`internal/domain/surface`), admits it from that surface's pool and sets the [perimeter headers](#public-perimeter). Forwarded client addresses are trusted only through `OLP_TRUSTED_PROXY_CIDRS`. `OLP_MANAGEMENT_ALLOWED_CIDRS` optionally restricts management and console clients before admission and authentication. |
| Private listener | Health probes and metrics | Unauthenticated by design. Bind it to a private interface and restrict it with the chart's NetworkPolicy. |
| OLP to PostgreSQL | All durable state | Bearer credentials are stored only as digests and other secrets only sealed by the master key ring. See [secrets](#secrets) and [database role separation](#database-role-separation). |
| OLP to coordination Valkey | Limits, routing hints and accounting events | Carries metadata and never credentials or content. Installations sharing one Valkey stay isolated by namespace. The optional [response cache](#response-cache-content) uses a separate instance. |
| OLP to providers | Inference and management calls | [Provider egress](#egress) validates destinations according to the configured policy. OLP scrubs applied credentials from provider errors. |
| OLP to identity provider | OIDC discovery, tokens and keys, plus declared SAML metadata | [Identity egress](#egress) shares the provider policy and its exceptions. |
| Operator to CLI | [Remote administration](../operate/automation.md), recovery, key rotation and `doctor` | Use a scoped management token and HTTPS for remote commands. Local maintenance needs database access and the relevant installation secrets. |

## Principals

| Principal | Credential | Verified by | Reaches |
| --- | --- | --- | --- |
| Member | The `__Host-olp_session` cookie, with a CSRF proof on unsafe methods and an allowed `Origin` | `access.Server.Authenticate` | The management operations of its role within its [access scope](#project-boundaries) |
| Management token | `Authorization: Bearer olpm_...` | `access.Server.Authenticate` | Its delegated operations that its creator can still perform |
| API key | The location its SDK uses, described in [gateway keys](#gateway-keys) | `gateway/ingress/credentials.go` and surface-specific handlers | [Consumer scopes](../use/access.md#api-key-scopes-policies-and-task-capabilities) control inference, model reads, guardrails, tools, agents, trace ingestion and delegation within the key’s resource grants |
| Bootstrap token | `X-OLP-Setup-Token` | `accountService.setup` in `internal/identity/identity.go` | Creating the first owner, once |

## Management authorization

The [management contract](../../management/management.json) declares every
operation's security requirement, specifying the management operations a session
or management token needs and whether an installation-wide scope is required.
The `Route`, `Stream` and `Public` methods on `*access.Server` mount each route
with that requirement, so the caller is admitted before any handler code runs,
and a route missing from the contract cannot be mounted. Handlers may demand
more with `Principal.Authorize`, such as the operation a record's project
implies, never less. Mutation helpers automatically call the unexported
`(*access.Server).reauthorize` method inside their transaction after acquiring
the [planned scopes](management.md#write-coordination), so changes commit only under authority that is still
current.

`internal/access/authz/policy.go` decides who holds each operation.

<!-- operations -->
| Operation | Owner | Operator | Developer | Viewer | Installation-wide | Management tokens |
| --- | --- | --- | --- | --- | --- | --- |
| `read` | yes | yes | yes | yes |  | yes |
| `usage` | yes | yes | yes | yes |  | yes |
| `read_payloads` | yes | yes | yes |  |  | yes |
| `keys` | yes | yes | yes |  |  | yes |
| `playground` | yes | yes | yes |  |  | yes |
| `configure` | yes | yes |  |  |  | yes |
| `settings` | yes | yes |  |  | yes | yes |
| `access_read` | yes | yes |  |  | yes | yes |
| `access` | yes |  |  |  | yes | yes |
| `self` | yes | yes | yes | yes |  |  |
| `self_keys` | yes | yes | yes | yes |  |  |
| `manage_sessions` | yes |  |  |  | yes |  |
| `manage_tokens` | yes |  |  |  | yes |  |
| `manage_projects` | yes |  |  |  | yes | yes |
| `local_login` | yes |  |  |  | yes |  |
| `manage_plugins` | yes |  |  |  | yes |  |
| `manage_organization` | yes | yes | yes |  |  | yes |
<!-- /operations -->

`self_keys` lets signed-in members manage their own [personal API keys](../use/access.md#personal-api-keys)
within their project access. Creation and editing also require the project's
self-service policy to be enabled.

`internal/access/testdata/authorization.golden.json` records which caller
archetypes the management authorization policy admits for every route, including
anonymous callers and callers with an inference key. In the unit tier,
`TestManagementAuthorizationGoldenMatrix` verifies that the matrix covers exactly
the routes in the contract and matches their admission rules. Against a real
process, `tests/e2e/sweep_test.go` runs the owner read sweep
(`TestManagementReadsAnswerWithoutServerErrors`) and the cross-project isolation
sweep (`TestManagementIsolationSweep`) across every secured `GET` route.

## Project boundaries

Providers, routes, API keys, budget groups, export sinks and notification
destinations and rules belong to a project or to the unassigned boundary.
Guardrails and upstream MCP registrations require a project. Media jobs and
retained resources inherit their API key's boundary. An installation-wide
principal reaches everything, an assigned member reaches its member projects,
and a management token reaches its listed projects that its creator also
reaches. `Principal.Project` is the only decision. A resource beyond the
caller's reach answers 404 exactly as if it did not exist, and a visible
resource the caller may not change answers 403. Lists include only reachable
resources, and only installation-wide principals place resources in the
unassigned boundary. `TestManagementIsolationSweep` reads every secured route as
an assigned member and a project-scoped token of another project and fails on
any disclosure of a canary project.

Organization membership adds project scope without adding installation
operations. One organization level contains projects, and manager and viewer
membership combines with direct project membership using manager precedence.
Explicitly project-scoped tokens do not inherit organization administration.
Nested operations recheck the organization and owning project, and writes use
the current principal inside the management transaction. See
[organizations](../use/access.md#organizations).

| Organization context | Read organization | Change organization or members | Project scope |
| --- | --- | --- | --- |
| Global owner | Yes | `manage_organization`, plus `access` for tokens relying on global authority | Existing global scope |
| Organization manager | `read` | `manage_organization`, subject to installation role | Manager in contained projects |
| Organization viewer | `read` | No | Viewer, plus independent direct grants |
| Explicit project-scoped token | No parent grant | No | Its project list intersected with current creator authority |

## Gateway keys

Gateways authenticate API keys against a snapshot of key digests and policy.
They poll for changes every five seconds, independently of runtime release
installation. Database availability and replica lag affect when a change
reaches each gateway. Workload identity, delegated and task capability tokens
depend on the same authority. When that snapshot is more than 60 seconds
old, new requests using those credentials fail with HTTP 503. Ordinary
inference reports `authority_unavailable`. Code mode maps authentication
failures to `code_authentication_refused` and preserves the HTTP status.
Session and management authentication use other paths. Realtime sessions
reauthorize every five seconds.

| Surface | Where the key is read |
| --- | --- |
| OpenAI and native routes | `Authorization: Bearer`, then `Api-Key`. Paths under `/v1/` also accept `X-Api-Key` when `Authorization` is absent and `Api-Key` is empty. |
| OTLP traces (`POST /v1/traces`) | `Authorization: Bearer`, otherwise `X-Api-Key`. Requires a project key with `traces_write`. |
| Anthropic | `Authorization: Bearer`, otherwise `X-Api-Key` |
| Gemini | `Authorization: Bearer`, otherwise `X-Goog-Api-Key`, otherwise the `key` query parameter |
| Bedrock | `X-OLP-API-Key`, otherwise a non-SigV4 bearer token, because OLP never verifies AWS signatures |

`gateway/ingress/credentials.go` owns the OpenAI, Anthropic, Gemini HTTP and
Bedrock locations and their precedence. `ingress.GeminiClientKey` in the same
file checks Gemini Live and Interactions requests. It rejects malformed query
strings and, when using the query as the credential source, repeated `key`
parameters.

A retained resource, such as a stored response, file, batch, continuation or
video job, is usable only by the key that created it, through a route that key
may still use. `gateway/refs` scopes lookups to the owner. `gateway/pinned` rechecks the current route and credential, hides inaccessible resources with 404 and
answers 409 when the provider revision, slot or credential that serves the
resource is gone.

The `native-responses-v2` retained-response contract stores the serving receipt,
model binding and optional prior-response provider ID under
`provider_continuation`. It does not retain the caller's source request,
including native user identifiers. The earlier internal v1 storage format is no
longer readable, so callers must recreate those short-lived response handles
after upgrading. Other retained native contracts keep only the encrypted
dependencies their documented continuation protocol requires.

## Secrets

Batch tables (`batch_settlements`, `batch_settlement_results` and
`attempt_usage_facts`) contain lifecycle and accounting metadata only.
`custom_id_digest` is an HMAC rather than the custom ID or request and result
lines. Gemini resumable upload URLs are sealed under the upload-session resource
and are never returned from management metadata.

OLP accepts the authentication key and master key ring inline or from files.
Prefer private mounts through `OLP_AUTH_HMAC_KEY_FILE` and `OLP_MASTER_KEY_FILE`.
The authentication key computes HMAC-SHA256 digests, each bound to the installation
and to one digest purpose. Sessions, API keys, management tokens and invitations
are stored only as digests, and CSRF, recent-authentication and OIDC state
proofs are digests of their session or flow. The master key ring seals every
other secret with AES-256-GCM, binding the ciphertext to the installation, one
seal purpose and the record it belongs to. Startup and `olp doctor` open every
stored record before anything else runs, and
[rotation](../operate/operations.md#master-key-rotation-and-recovery) re-seals
records in bounded batches.

OLP unwraps data keys at startup using workload identity. The
[store clients](../../internal/platform/secrets/store/client.go) use the
default HTTP transport for AWS and Google Cloud calls and for Azure token
requests.
HashiCorp Vault and Azure Key Vault data requests use provider egress and
refuse redirects. The resolver checks the configured HashiCorp origin or
[Azure vault hostname](../operate/external-secrets.md#azure-key-vault-urls)
before requesting a token. The Azure hostname also selects its cloud scope.

External provider credentials store a reference. Pin a specific store version
to preserve the same secret across lookups. An empty version, `latest` or
`AWSCURRENT` [selects the current value](../../internal/platform/secrets/store/reference.go),
which can change when the cache refreshes. Expired values and sealed credentials
cannot substitute for an unavailable reference. See
[external secrets](../operate/external-secrets.md) for identity, rotation and
recovery.

[MCP registration](../../internal/mcp/registration/) and
[configuration promotion](../../internal/promotion/mcp/) share the rules for
reusing write-only secrets. A saved bearer stays bound to its endpoint.
A delegation signing key also binds to the issuer and audience. See
[delegated tool identity](../use/agents.md#delegated-tool-identity) before
moving a server.

`internal/platform/secrets/purpose.go` declares every purpose, and only that
package can construct one, so no digest or ciphertext names an ad hoc purpose.
Purpose names are bound into stored data and never change.

| Kind | Purposes |
| --- | --- |
| Digest | `cache_key`, `saml_state`, `saml_cookie`, `saml_assertion`, `mfa_challenge`, `mfa_recovery`, `api_key`, `workload_identity`, `workload_agent_identity`, `end_user`, `management_token`, `session`, `recent_auth`, `csrf`, `oidc_state`, `oidc_cookie`, `invitation`, `admission`, `mutation`, `installation`, `batch_submission`, `batch_line`, `agent_approval`, `agent_principal`, `delegation_token`, `delegation_consent`, `delegation_pair`, `a2a_task_capability`, `retained_submission`, `retained_list_cursor`, `code_reasoning_carrier`, `tool_input`, `tool_call`, `mcp_enrollment` |
| Seal | `saml_key`, `saml_flow`, `mfa_totp`, `mfa_webauthn`, `provider_credential`, `provider_continuation`, `notification_secret`, `mutation_replay`, `oidc_client`, `oidc_flow`, `provider_grant_refresh`, `grant_enrollment`, `sink_credential`, `mcp_credential`, `mcp_grant_access`, `mcp_grant_refresh`, `mcp_grant_enrollment`, `mcp_entra_client`, `mcp_delegation_signing`, `billing_credential`, `guardrail_credential`, `response_cache`, `provider_upload_session`, `agent_credential`, `workflow_continuation` |

Reasoning envelopes are sealed values that clients return with translated
assistant turns. Each `olpr2.` envelope carries one candidate's native replay
data, including its ordered assistant blocks and a fingerprint of its visible
answer and tool calls. The payload limit is 256 KiB. Gemini carries the envelope
as base64. OLP opens its own envelope only. Provider ciphertext stays opaque.

The gateway uses AES-256-GCM with a random nonce and a versioned key derived
using the existing `code_reasoning_carrier` digest purpose. The scope includes
the route, caller, end user, wire formats, model and serving identity. When
the provider principal is unknown, the selected credential slot and version
determine the account. The ordinary gateway disables replay for caller-supplied
credentials and internal child requests. The effective conversation prefix
is authenticated as associated data. The gateway discards the affected
state if the prefix or sealing key changes or the envelope is damaged.
No reasoning is written to diagnostics.

Passwords are hashed with Argon2id, with at most four concurrent hashes per
process.

## Plugin confinement

All provider, guardrail and route predicate plugins (`internal/plugins/runtime.go`)
run as WASI preview 1 WebAssembly reactors on wazero with WebAssembly reference
types and DWARF debug decoding disabled. Each module is bounded to 64 MiB of
linear memory, an 8 MiB call stack, four concurrent instances, 1 MiB ABI replies
and a 10-second per-call timeout (250 milliseconds for route predicates). Modules
receive no preopened directories, arguments or environment variables. Only clock,
cryptographic randomness and redacted logging are exposed by default, and HTTP
fetch is granted only to grant enrollment and refresh calls targeting
owner-approved origins over provider egress.

Native stdio MCP executables (`internal/mcp/stdio/`) are a separate,
experimental Linux-only feature that stays disabled unless the deployment sets
`OLP_MCP_EXECUTABLE_DIR` to an absolute path. Before launching a permitted MCP
executable, OLP copies it into an executable memory file (`memfd_create`),
applies write, shrink, grow and seal locks (`F_ADD_SEALS`), verifies the SHA-256
digest of the copied bytes against the approved digest, and executes
`/proc/self/fd/3` in its own process group (`Setpgid: true`). Because the
subprocess still runs with the operating system privileges of the `olp` process
rather than a sandbox, only an owner with recent `mcp_executable_permit`
authentication can permit each digest.

## Database role separation

Production deployments separate schema migrations from runtime database access.
`scripts/grant-runtime-database-role.sql` revokes `CREATE` on schema `public`
and all privileges on schema `olp` from `PUBLIC`, then grants the runtime role
`USAGE` on `olp`, `SELECT`, `INSERT`, `UPDATE` and `DELETE` on all tables in
`olp`, and `USAGE` and `SELECT` on all sequences. The script then revokes write
access on `olp.migrations` and grants `SELECT` only so runtime processes can
verify schema readiness without altering tables or migration history.
`TestServiceRunsUnderRuntimeRole` in `tests/e2e/runtime_role_test.go` verifies
that a service operates under this restricted role.

## Egress

The [egress policy](../../internal/platform/egress/egress.go) permits HTTP and
private addresses by default. Standard HTTP clients can use environment proxies.
[Startup](../../cmd/olp/run.go) applies the same policy to identity requests.

With `OLP_EGRESS_STRICT=true`, the policy requires HTTPS for hosts outside
`OLP_PROVIDER_EGRESS_ALLOW_HTTP_HOSTS` and blocks non-public addresses outside
`OLP_PROVIDER_EGRESS_ALLOW_CIDRS`. The resolver filters out disallowed
addresses and fails if none remain. Standard clients ignore environment proxies
in this mode and revalidate redirect destinations. Explicit provider proxies
reject `socks5h://` URLs and pin HTTP CONNECT and SOCKS5 tunnel targets to
locally resolved IP literals to prevent remote DNS bypass, while TLS still
verifies the original hostname via SNI. Processes log a warning when strict
mode has exceptions.
The shared HTTP client stops at the tenth redirect. Raw provider connections
return the redirect response to their caller.

For credential redaction, every credential OLP applies to a provider request is
recorded for that request, and every provider-derived error message, type and
code is scrubbed of those values, including their JSON-escaped forms, before a
client, log or request record sees it. This includes native failed Response and
Interaction documents and Bedrock error payloads. A native error whose object
member name contains an applied credential is refused before delivery.

For [paid HTTP targets](../use/code-mode.md#paid-api-targets-and-paid-fallback)
in code mode, the gateway decompresses event streams before inspecting native
failure frames. A decoder error stops delivery. The gateway discards the
unprocessed bytes even if earlier events reached the client.

Consumer catalog reads admit a `models_read` inference key only on the declared
`GET /api/v1/catalog` surface. The gateway's ordinary authority, revocation,
expiry and client-address checks remain in force. A consumer principal cannot
authorize any management mutation or other management read. Public project
catalogs require owner publication, and price publication and upstream-model
disclosure are independent explicit choices. See
[model catalog](../use/console.md#model-catalog).

## FinOps and billing data

FOCUS datasets and metering records are content-free like other exports, though
they carry provider, connection and project names, API key IDs, route slugs,
attribution labels and, in metering payloads, end-user digests. Object sinks and
endpoints are operator-declared and egress-validated, and sink signing or API
credentials are write-only `sink_credential` secrets validated against the sink
type. For example, Stripe meter keys must use an `sk_` or `rk_` prefix. Billing
credentials use the dedicated `billing_credential` seal purpose. The import
worker reads them to fetch invoice data. Configuration apply can decrypt a
stored credential to compare it internally with a supplied binding. Clients
cannot read billing credentials, and the credentials are not exported or used
for inference. Stripe meter posts and billing export reads use the provider
egress policy, so strict-mode exceptions govern them like provider
traffic. Cloud authentication depends on the selected credential mode. See
[FinOps](../operate/finops.md) for source-specific credentials and egress.

## Public perimeter

`Perimeter` in `cmd/olp/perimeter.go` (`package main`) wraps the public listener
ahead of admission and routing so refusals and fallbacks carry the same headers
as handled responses.

| Surface | Headers |
| --- | --- |
| Every response | `X-Content-Type-Options: nosniff` and `Strict-Transport-Security` when `OLP_PUBLIC_ORIGIN` is HTTPS |
| Management API (`/api/` and `/scim/`) | `Cache-Control: no-store`, `Referrer-Policy: no-referrer`, `Cross-Origin-Resource-Policy: same-origin`, `X-Frame-Options: DENY`, `Content-Security-Policy: default-src 'none'; frame-ancestors 'none'` |
| Console | Its script-hashed `Content-Security-Policy`, `Referrer-Policy: same-origin`, `Cross-Origin-Opener-Policy` and `Cross-Origin-Resource-Policy: same-origin`, `X-Frame-Options: DENY`, and a `Permissions-Policy` denying device features |
| Inference | `Cache-Control: no-store`. `OLP_GATEWAY_CORS_ALLOWED_ORIGINS` accepts exact origins, wildcard subdomains or `*`. The gateway echoes a matching origin and sets `Vary: Origin`. |

Browser sessions use `__Host-` cookies that are `Secure` and `SameSite=Lax`.
Unsafe management requests need the configured `Origin` and a CSRF proof, and
cross-site fetches are refused except for the OIDC callback and the narrowly
scoped SAML POST receipt and completion. The SAML POST creates no session, and a
separately cookie-bound GET consumes verified sealed facts.

## Audit

Management mutations write metadata-only audit records attributed to the member
or management token that made them, or to the installation for system actions
such as OIDC role synchronization. Records hold the direct peer address and a
user-agent family, never request bodies, credentials or content. See
[routine checks](../operate/operations.md#routine-checks).

## Non-goals and residual risks

OLP serves plain HTTP, so operators must terminate TLS at the edge and route
only the prefixes listed in [edge routing](../operate/deployment.md#edge-routing).
The private listener is unauthenticated and must never be exposed publicly.
[`builtin.regex` guardrails](../use/guardrails.md) are bounded text filters
rather than a security control. Administrators of one installation are trusted,
while project boundaries separate members' access within the installation and
installation-wide principals see every project. Bedrock clients authenticate to
OLP with an API key rather than AWS signatures.

Notification webhooks use the shared egress client, and the OTLP
exporter connects to its configured endpoint with its own client. Notification
bodies carry metadata only, including events, rule subjects, windows and
amounts, and never request content, credentials or secret material. Channel
credentials such as chat webhook URLs, PagerDuty routing keys, SMTP credentials
and signing secrets are write-only, sealed under `notification_secret`, and
never returned by any read.

An installation owner must enable [payload capture](../operate/observability.md#payload-capture).
Delivery to the configured sink uses a bounded memory queue. Empty redactor
lists allow unredacted delivery. Configured redactors fail closed.
A policy can separately opt in to storing redacted payloads in PostgreSQL
for up to 30 days. Individual reads through
`GET /api/v1/requests/{request_id}/payload` require `read_payloads` and record
`request.payload.read` on success. Full-text search and retained payload fields
in `GET /api/v1/requests/export.jsonl` also require `read_payloads` in addition
to `usage`, and exporting retained payloads records `request.payload.read` audit
events. Callers with `usage` alone receive metadata-only JSONL rows with
`payload_available` set to `false`. Review `read_payloads` access before
enabling local retention.
Capture excludes payloads from Valkey, logs and spans.

Provider authentication may reach cloud metadata endpoints to obtain workload
identity for AWS, Azure and Google providers. The [Google credential source](../../internal/connectors/cloud/google.go)
looks for `GOOGLE_APPLICATION_CREDENTIALS`, then the local gcloud credentials
file, before trying metadata. In strict mode, inference needs an HTTP exception
for a `GCE_METADATA_HOST` override like `metadata.google.internal` and a permitted
destination address. The [billing transport](../../internal/connectors/cloud/transport.go)
routes recognized metadata hosts separately from other destinations, so test
overrides in each process that relies on them.

Local password authentication with enrolled or required MFA cannot create a
session until its challenge is completed. Enrollment rotates the current
session, and factors and recovery codes are managed only with fresh proof.
WebAuthn binds the configured public origin and requires user verification,
while TOTP and recovery proofs are transactionally one-use. See
[local MFA](../use/access.md#local-multi-factor-authentication) for storage
purposes, bootstrap, offline recovery and the external-SSO boundary.

SAML uses independently verified assertion signatures, explicit issuer,
audience, request and recipient checks, and a browser-bound two-stage callback.
Only declared metadata URLs use identity egress, and assertion-controlled URLs
are never fetched. Signing material and short-lived verified flow facts use
distinct `saml_key` and `saml_flow` seal purposes. See
[SAML console sign-in](../use/access.md#saml-console-sign-in).

Historical credential resolution reads and authorizes an immutable reference in
a short primary-database transaction, releases that connection before remote
secret I/O, and rechecks live eligibility after resolution. Rotation does not
change the pinned reference, and revocation observed during the remote call
refuses its eventual secret. Static and grant serving bytes are immutable
borrowed buffers, so callers requiring mutable bytes must copy rather than clear
runtime-owned state.

## Response-cache content

The optional response cache holds AES-256-GCM sealed bodies and event sequences
in a separate evicting Valkey instance. Its HMAC keys bind project and key
scope, native request semantics and immutable serving and guardrail
configuration. Cache entries and masking maps never enter request-history
tables. Semantic caching requires explicit acknowledgement that the vector index
holds unencrypted content-derived vectors while responses remain sealed. See
[caching](../use/caching.md).
