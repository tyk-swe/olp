# Access control

Access control covers the people, projects, keys and delegated identities that can use or administer one trusted OLP installation. This guide defines the management API and policy behavior for identity, projects, API keys, management tokens, provisioning, settings and metadata-only audit records.

Initial installation belongs in [Deployment](../operate/deployment.md). File-backed secrets are covered in [Configuration](../operate/configuration.md#file-based-secrets), and master-key rotation and recovery belong in [Operations](../operate/operations.md#master-key-rotation-and-recovery).

## API key scopes, policies and task capabilities

New keys default to `inference` and `models_read`. Send an explicit `scopes` list to override both. For example, `{"name":"assistant client","allowed_routes":["assistant"]}` grants discovery and inference on that route.

Consumer API keys (`olp_`) carry one or more explicit scopes from `inference`, `models_read`, `guardrails`, `tools`, `agents`, `traces_write` and `delegate`. Scopes never imply access to a resource. Inference and discovery are further bounded by `allowed_routes` (up to 100 unique route slugs) and `allowed_route_groups` (up to 64 route groups). Project-owned keys can also grant `allowed_toolsets` and `allowed_agents` (up to 100 unique canonical UUIDs each of active published toolsets or A2A agents in the key's project) for the `tools` and `agents` scopes respectively.

A project-owned key with `traces_write` can [ingest OTLP traces](../operate/observability.md#inbound-otlp-trace-ingestion) at `POST /v1/traces`. Send the key in `Authorization: Bearer` or `X-Api-Key` with an `application/json` or `application/x-protobuf` body. Each batch can contain up to 2,048 spans and 4 MiB after decompression. The gateway enforces 60 ingestion requests per minute per key alongside key and budget-group limits.

Each key policy supports these additional controls through `POST /api/v1/api-keys` and `PATCH /api/v1/api-keys/{api_key_id}`.

| Field | Behavior |
| --- | --- |
| `cost_basis` | Selects `cost` (the default, measuring provider cost) or `charge` (measuring consumer charge under the applicable rate card) for daily, weekly, monthly and total cost limits. |
| `enforcement_mode` | Selects `hard` (the default, rejecting exhausted cost limits with HTTP `429 budget_exhausted`), `soft` (allowing requests past exhausted cost limits while logging a warning and incrementing `olp_key_budget_rejections_total`), or `throttle` (admitting requests past exhausted cost limits under reduced RPM/TPM scaled by `throttle_percent`, floored at 1, or configured fallback RPM/TPM, logging a warning and incrementing `olp_key_budget_throttled_total`, and rejecting with HTTP `429 rate_limit_exceeded` once throttled capacity fills). Rate limits and fail-closed HTTP 503 behavior for unknown balances still apply. |
| `throttle_percent` | Required integer (`1` to `99`) when `enforcement_mode` is `throttle`. Scales active RPM and TPM by `max(1, limit * throttle_percent / 100)` once cost is exhausted. |
| `throttle_requests_per_minute` and `throttle_tokens_per_minute` | Optional fallback RPM and TPM limits enforced on cost exhaustion in `throttle` mode when a boundary has no base RPM/TPM. At least one base or fallback rate limit is required for `throttle` mode. |
| `rollover_overspend` and `rollover_unused_cap` | Optional ledger rollover settings for recurring budgets (`daily`, `weekly`, `monthly`, or `total_cost_limit` with `budget_duration`; rejected on lifetime-only budgets). `rollover_overspend` carries prior-window overspend debt into the next window's opening balance; `rollover_unused_cap` (non-negative decimal USD) caps unused budget carried forward into the next window's effective limit. |
| `total_cost_limit` | Optional exact-decimal lifetime or custom-duration USD cost ceiling for keys and shared accounts. Non-resetting unless `budget_duration` is also set or spend is explicitly reset. |
| `budget_duration` | Optional recurring rolling window for `total_cost_limit` matching `^[1-9][0-9]*(m|h|d|w)$` between `1m` and `3650d` (for example `1h`, `10d` or `30d`). Requires `total_cost_limit`. |
| `model_limits` | Maps up to 100 upstream model identifiers (`^[A-Za-z0-9][A-Za-z0-9._:@/+=-]{0,255}$`) to per-model RPM, TPM, concurrency and daily, weekly, monthly or total/custom-duration USD limits enforced at attempt admission. |
| `budget_fallbacks` | Maps an upstream model to an ordered list of 1 to 4 concrete [fallback routes](routing.md#fallbacks) for an exhausted model cost limit. |
| `spend_reset_at` | Read-only RFC 3339 timestamp returned on key reads and spend resets recording the watermark of the most recent explicit spend reset (`null` if never reset). |
| `regional_limits` | Maps up to 64 region slugs to per-region `requests_per_minute`, `tokens_per_minute` and `max_concurrency` overrides. Omitted dimensions inherit default limits, cost accounts stay global, and project limit templates still impose ceilings. |
| `priority` and `max_priority` | Sets default admission queue class (`critical`, `high`, `normal` or `low`, defaulting to `normal`) and the highest class a request may select by header (defaulting to `priority`). `priority` cannot exceed `max_priority`. |
| `forbid_response_cache` | Defaults to `false`. Disables response cache lookup and storage for the key. On delegated calls, response caching is forbidden when either the delegating key or the workload agent sets this flag. |
| `run_limits` | Sets optional workflow run ceilings on `max_iterations` (1 to 32), `max_tool_calls` (0 to 128), `max_duration_seconds` (1 to 600), `max_concurrent_runs` (1 to 2147483647) and non-negative decimal `max_run_cost`. |
| `allow_provider_state` | Defaults to `false`. Permits retained provider-state resources such as files, batches and continuations. |
| `response_metadata` | Defaults to `false`. Opts the key into [provider, model, revision and cost headers](#key-response-metadata). |

During A2A agent task execution, OLP mints short-lived task capability tokens (`olpt_`) bound to the calling principal, optional delegation, verified end-user digest and the pinned route and toolset revisions declared on the agent publication. A task capability token authorizes only `inference` and `tools` callbacks against those pinned revisions, cannot be used on other scopes, and rechecks live principal, delegation, end-user, expiry, pause and revocation authority on every callback attempt. See [Agents](agents.md) for A2A tasks, runs, toolsets and capability lifecycle.

## Attribution requirements and pinned labels

Keys use `required_attribution_keys`, `attribution_defaults` and `allowed_attribution_keys`. Project policies use `GET` and `PUT /api/v1/projects/{project_id}/attribution-policy`. Writes require `keys`, project-manager authority and an explicit `policy` field (or `null` to clear). Send the project ETag in `If-Match` to guard against [concurrent edits](#mutation-and-audit-boundaries).

Requirements accumulate across project and key policies. Pinned defaults fill omitted labels, and callers may repeat them but cannot replace them (`400 pinned_attribution_override`). Unpinned labels still need key allowlist permission, and `allowed_attribution_keys` accepts at most 8 unique keys (excluding the reserved `delegation_pair` key). Missing requirements return `missing_attribution`, while conflicting pins or more than 32 resolved labels return `invalid_attribution`. Use bounded machine tokens rather than secrets or request content.

These controls cover inference, guardrail Apply, media, retained resources, Bedrock, realtime and code mode, while model discovery is exempt. Realtime sessions recheck their original labels. Code refusals use the `code_` namespace, and a concurrent admission-policy change returns `409 code_attribution_changed`.

Resolved labels follow request, fact and hourly retention plus the separate code ledger. Project policies promote, and changing them requires both `configure` and `keys`. Key policies remain local. To impose spend limits on labels, configure [attribution budgets](#project-attribution-budgets).

## API-key network restrictions

Set `allowed_cidrs` to at most 64 IPv4 or IPv6 networks. An omitted, null or empty list is unrestricted. Host bits are masked, and equivalent duplicates or IPv4-mapped IPv6 ranges are refused. Use IPv4 notation for mapped addresses.

Client addresses are resolved using `OLP_TRUSTED_PROXY_CIDRS`, so untrusted peers cannot grant access through `X-Forwarded-For`. Denied or unparseable clients receive `403 ip_not_allowed` before body parsing or dispatch, including on model discovery and realtime handshakes. Established sessions recheck every five seconds, and code generations recheck during durable admission (`code_ip_not_allowed`). Key policies remain installation-local, while management restrictions are configured separately below.

## Management network restrictions

`OLP_MANAGEMENT_ALLOWED_CIDRS` and `--management-allowed-cidrs` accept up to 64 comma-separated IPv4 or IPv6 networks, and Helm uses `config.managementAllowedCidrs` on control pods. An empty setting is unrestricted, and malformed or IPv4-mapped IPv6 ranges fail startup.

The trusted-proxy resolver applies before authentication, parsing or admission. Denied clients receive `403 management_ip_not_allowed` for the console, static assets, setup, sign-in, callbacks, invitations, SCIM, OpenAPI and management paths. Allowed clients still need ordinary authentication, scopes and CSRF proof.

Changes require deployment updates and restarted control processes. Include operator and provisioning-client networks when configuring the list. Recover a lockout through the host or orchestrator because there is no API bypass. This setting stays outside configuration promotion, and capabilities report `management_network_restricted`.

## Route groups

Projects replace their group map through `GET` and `PUT /api/v1/projects/{project_id}/route-groups` or the project's page under **Projects** in the console. Writes require `keys` and project-manager authority. Use the project ETag in `If-Match` to protect the replacement.

```json
{"groups":{"production":["chat","embeddings"],"suspended":[]}}
```

Limits are 64 groups and 100 unique slugs per group. Group names follow route-slug syntax. Unknown future routes are allowed, while known routes must belong to the same project.

In the API key form, expand **Access & Identity** and choose **Inference requests** for generation and **Model listing** for ordinary model discovery. An authorized code-mode key uses `inference` to [list models on its code route](code-mode.md#client-configuration).

Keys grant the union of `allowed_routes` and `allowed_route_groups`. When creating a key through `POST /api/v1/api-keys` or editing either list, select at least one route or group, or send `"allow_all_routes":true` with both lists empty to grant all current and future routes in scope. The flag confirms the write. Key details represent unrestricted access as two empty lists. Existing grants survive rotation and unrelated edits. Missing or empty referenced groups grant nothing. Deleting a group preserves key references, and recreating the name restores its members. Edits refresh authority without route publication. Discovery, simulation, retained access and realtime use the same boundary, while code admission checks membership transactionally.

`projects[].route_groups` promotes with portable slugs. Omitting the field or sending `null` or an empty map clears groups, and changed groups require `keys` in addition to `configure`. Keys remain local.

## Personal API keys

Under **Projects → Personal keys**, enable self-service for a project with
`PUT /api/v1/projects/{project_id}/self-service-keys-policy`. This requires
`configure` and project change authority. For example, to allow one route and
up to two active keys per member, send the following body.

```json
{"policy":{"enabled":true,"allowed_routes":["assistant"],"max_active_keys_per_user":2}}
```

Members with project access, including viewers, can choose **API keys → New personal key**.
The browser-session operation `self_keys` permits `GET` and `POST /api/v1/personal-api-keys`
for listing and creating their own keys. Supply `name` and `project_id` on creation.
New personal keys have `inference` and `models_read` scopes. Any configured cost limits use hard enforcement.

- Omitting route selections on creation uses the policy's named routes and groups.
  If both lists are empty, the policy must allow all routes. On edits, clearing
  both lists requires explicit `allow_all_routes: true` and policy permission.
- Daily, weekly and monthly limits default to the policy's corresponding default,
  then its maximum if configured. The project can also assign a default limit
  template and budget group. A configured `max_expiry_days` (1–3650) requires
  `expires_at` within that interval. Paused keys count toward
  `max_active_keys_per_user` (1–1000) until they expire or are revoked.

Use `PATCH /api/v1/personal-api-keys/{api_key_id}` to change the name, route
grants, cost limits or expiry. Append `/rotate`, `/pause`, `/resume` or `/revoke`
to that path and use `POST` for lifecycle actions. Personal rotation accepts
only `overlap_seconds`. Disabling self-service prevents creation and edits.
Revoke existing keys explicitly to end access.

## API-key rotation and reminders

`POST /api/v1/api-keys/{api_key_id}/rotate` requires key-edit authority. Send the optional `If-Match` and `Idempotency-Key` headers to prevent stale writes and recover the same secret on a retry. `overlap_seconds` accepts 0 to 86400 seconds, and omitting it or passing 0 ends old overlaps on authority refresh. Positive overlap keeps the previous secret until its deadline or key expiry. At most eight old secrets may overlap (`key_overlap_limit`). Replays recover the same secret and deadline, and later rotations never extend earlier overlap deadlines.

All versions share the key's current permissions, stable rate and concurrency counters, cost owner and retained-resource identity. Revocation denies all versions. Expiry is checked even without refresh, and realtime closes expired versions on its five-second check. Admitted HTTP work keeps its original accounting.

The key detail page and `GET /api/v1/api-keys/{api_key_id}` show the last observed use of each active overlap. This covers new HTTP generation requests on the regular inference gateway that pass key and route admission, including cache hits. It does not cover Code Mode, session reauthentication or retained-resource calls. Recording happens in the background, so evidence can lag or be incomplete. **No use observed** does not prove all clients have switched.

If recording fails, the detail view shows **Observation unavailable (recording failed)** or marks the previous timestamp **May be stale (recording failed)**. A recording failure does not interrupt inference. The warning stays with that overlap even if a later use is recorded.

`rotation_interval_days` (1 to 3650, or `null` to clear) schedules reminders from creation or last rotation without rotating or expiring the key. Reads expose `rotation_due_at` and public `active_overlaps`. Subscribe to `key.expiring` with subject kind `api_key` and matching project scope. Workers claim one reminder per rule, key, reason and date when due within 24 hours or overdue, cancel superseded pending reminders and recheck authority before sending. In-flight sends cannot be withdrawn. See [notifications](../operate/observability.md#notifications).

Old secrets persist only as purpose-separated HMACs with public lookup and deadline metadata, and replay replies are sealed for 24 hours. Keys and reminders stay local.

## Pausing an API key

`POST /api/v1/api-keys/{api_key_id}/pause` and `POST /api/v1/api-keys/{api_key_id}/resume` require the same key-edit authority as rotation. Both accept the same optional headers and are audited. The pause sits on the logical key, so every current and overlap secret stops admitting new work (`403 api_key_paused`) as soon as a replica installs the authority generation returned by the pause response. A replica still on an older proven-fresh generation may admit until its next poll, and the 60-second authority freshness deadline then fails closed.

A saved pause therefore does not by itself prove fleet-wide enforcement. `GET /api/v1/api-keys/{api_key_id}/pause-rollout` reports the generation each serving replica that reported in the last 60 seconds has installed. It reports `enforced: true` only when the key is still paused, at least one serving replica has reported within the last 60 seconds, and every reported replica is at or past the pause generation. When zero serving replicas have reported in the last 60 seconds, `pause-rollout` reports `enforced: false`. The console shows the pause as enforced only when `enforced` is true. Requests already admitted finish, while established realtime sessions close at their next five-second recheck, as they do on revocation.

Pausing also applies to workload agents and delegated access. Pausing either a delegating API key or a workload agent principal refuses new delegation exchanges (`POST /v1/delegations`), member consent creation and exchange (`POST /api/v1/delegation-consents`), delegated gateway requests, new A2A agent admission and new `olpt_` task capability callbacks once the authority generation takes effect.

Rotation while paused follows the normal overlap rules and keeps the key paused, with overlap deadlines still running. Resume clears only the pause and admits secrets that are still valid under the usual expiry and revocation checks. Resuming an expired or revoked key is refused, and revocation wins over pause and resume. Pause is meant for stopping an integration temporarily, so rotate or revoke a key whose secret may be compromised instead.

## Listing and filtering API keys

`GET /api/v1/api-keys` (`list_api_keys`) supports server-side filters that execute in SQL alongside cursor pagination (`cursor`, `limit`) and the caller's project visibility rules.

| Parameter | Behavior |
| --- | --- |
| `q` | Up to 200 characters. Case-insensitive substring match against key `name` or `lookup_id`. |
| `status` | Filters by effective lifecycle status: `active`, `paused`, `expired`, or `revoked`. |
| `project_id` | Filters by project UUID, or `installation` for installation-wide keys. |
| `created_by` | Filters by the creator's user UUID. |

## Bulk API-key lifecycle actions

`POST /api/v1/api-keys/bulk` (`bulk_api_keys`) pauses, resumes, or revokes up to 50 API keys in one transaction. Calls require the `keys` scope, a browser `X-CSRF-Token` for session requests, and a nonblank `Idempotency-Key` header (1 to 200 bytes). The JSON body specifies `action` (`pause`, `resume`, or `revoke`) and `items`, a list of 1 to 50 unique key targets each carrying `id` and `etag` UUIDs.

The endpoint uses a partial-success HTTP 200 contract returning `action`, `succeeded`, `failed`, and `runtime_generation`. All eligible keys are updated in a single transaction with one authority advance (`runtime_generation`) and one per-key audit event (`api_key.pause`, `api_key.resume`, or `api_key.revoke`). When zero items succeed, no authority advance occurs and `runtime_generation` is `null`. Each entry in `succeeded` returns `id`, its new `etag`, and `paused_at` or `revoked_at` where applicable.

Each entry in `failed` returns `id`, `status`, `code`, and `detail` without rolling back eligible keys in the same request. Per-item failures cover missing keys (`404 not_found`), permission denial on keys outside the caller's project write authority, stale preconditions (`412 etag_mismatch`), and invalid state transitions (`409 api_key_revoked`, `409 api_key_paused`, `409 api_key_expired`, or `409 api_key_not_paused`). Identical retries with the same `Idempotency-Key` replay the sealed response.

## End-user identity

Keys select `end_user_source` as `"header"`, `"native"` or `null`. Header mode requires one `X-OLP-End-User` header. Native mode reads OpenAI `safety_identifier` (falling back to `user` only when `safety_identifier` is absent) or Anthropic `metadata.user_id`. Native mode requires JSON, so use the header for uploads, reads, realtime and other dialects. Model discovery is exempt.

Identifiers match `^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`. Invalid, ambiguous or missing values refuse before dispatch without echoing them. The header stays local, while strict native fields preserve forwarding. Accounting stores only an installation- and project-separated `end_user` HMAC. Same-project keys correlate, and different projects do not. Because the caller supplies this identifier, treat it as attribution rather than authentication.

Use `dimension=end_user` in reports, where absent identity appears as `unidentified`.

Key `end_user_policy` and project `GET` and `PUT /api/v1/projects/{project_id}/end-user-policy` support `defaults`, digest-keyed `overrides` and `blocked`. Project writes require `keys` and project-manager access, and `{"policy":null}` clears the policy. A project policy or end-user registry entry requires every serving key in that project to select a source (`end_user_source_required`). Each boundary enforces RPM, TPM, concurrency and daily, weekly, monthly and total cost independently. Overrides replace all local defaults, so omitted dimensions are unlimited while template ceilings remain. Blocks win (`403 end_user_blocked`). Inline override and block lists on key or project policy documents each allow up to 256 lowercase SHA-256 digests. Realtime rechecks blocks and required identification.

For large customer directories and pre-provisioning before first traffic, use the project end-user registry under `/api/v1/projects/{project_id}/end-users` (`GET`, `POST`, `POST .../bulk`, and `GET`/`PUT`/`DELETE /api/v1/projects/{project_id}/end-users/{end_user_digest}`). The registry has no 256-entry cap, accepts either a raw `end_user_id` (validated and hashed server-side with the installation `AuthKey`, then discarded) or a 64-character lowercase SHA-256 `end_user_digest`, and supports assigning each end user to a named project limit template tier, optional custom `limits`, and a `blocked` flag. Updating a referenced limit template updates effective limits for all assigned end users on the next authority refresh, and deleting a referenced template returns `409 template_in_use`.

Unknown cost balances fail closed until reconstruction. Dollar limits do not apply to subscriptions, although rate, token, concurrency and block policies still do. Code admission refuses changed identity with `409 code_end_user_changed`.

Only digests enter request, usage, hourly, pending-generation and code ledgers. Policy, account and window metadata follow their owning boundary while raw identifiers stay in memory. Project defaults promote, while digest overrides, blocks and key policies remain destination-local.

## Access and OIDC

Installation roles are `owner`, `operator`, `developer` and `viewer`. Role changes or member disablement revoke active sessions, and losing membership-management authority retires issued invitations. API keys require explicit revocation.

Locally managed accounts keep local roles when linking OIDC. OIDC-managed accounts retain external ownership through password changes or linking and synchronize roles on verified login or reauthentication. Verified loss of mappings deauthorizes even the last owner, revokes sessions, proofs and invitations, and blocks password bypass. A later mapped login restores external authorization unless the account was administratively disabled. Self-service unlink cannot remove a member's last usable authority source.

Local sign-in requires both `OLP_LOCAL_LOGIN_ENABLED` and `auth.local_login_enabled`. Password invitations are refused when local sign-in is unavailable, so use mapped OIDC provisioning instead. Email matching never implicitly links accounts. Owner configuration guards use privately retained verified claim inputs. Changing claim names needs another verified owner path or a usable local owner. Replacing or removing the client secret requires an active local-password owner and invalidates saved OIDC sign-in evidence, so keep local recovery active until a successful login with the new credential.

Configure the exact issuer, discovery endpoint, client ID, client secret and `<public origin>/api/v1/oidc/callback`. Token endpoint authentication supports advertised `client_secret_basic` and `client_secret_post` (defaulting to basic when omitted). Discovery follows the [installation egress policy](../operate/configuration.md#provider-egress-policy), including its strict mode and configured exceptions. The identity client rejects URL credentials and bounds response sizes, redirects and wait times. Saving binds the issuer, endpoints and authentication method, so changed discovery metadata requires owner review and resave before secret exchange.

Single-use browser-bound flows pin configuration ETag, state, nonce, PKCE and the initiating session. ID tokens require verified email, signature, issuer, audience, expiry and nonce. Account collisions need explicit linking after recent authentication. Five-minute purpose- and resource-bound proofs are consumed once, and authentication-method changes rotate the session and revoke predecessors. Loopback HTTP issuers are never permitted, and OIDC endpoints must use HTTPS.

## Projects and budget groups

Members have installation roles plus either global or assigned-project scope. Assigned managers can write their projects and viewers can read them within their role permissions, while installation administration remains global. Keep at least one project manager. Organization memberships can add inherited access.

`/api/v1/projects` and `/api/v1/projects/{project_id}/members` manage project boundaries. Providers, routes and gateway keys share project ownership, and unassigned keys use only unassigned routes. Invisible resources return 404, while visible denied writes return 403. For empty-project deletion, send the project ETag in `If-Match` and an `Idempotency-Key` for safe retries. Retained foreign-key dependencies return `409 project_in_use`.

`/api/v1/budget-groups` manages shared limits within one project or the unassigned boundary. Creating or updating a budget group requires at least one limit (`requests_per_minute`, `tokens_per_minute`, `max_concurrency`, `daily_cost_limit`, `weekly_cost_limit`, `monthly_cost_limit` or `total_cost_limit`) or a `limit_template` reference. A positive cost limit is not required when a rate limit, concurrency limit or template is set. `cost_basis` (`cost` by default, or `charge`) selects whether cost limits enforce provider cost or consumer charge, and `enforcement_mode` controls what happens at exhaustion. Budget groups store an explicit mode, defaulting to `hard` even when a template supplies a limit. Choose `soft` to allow overages with a warning or `throttle` to apply reduced rates. Concurrency limits and fail-closed HTTP 503 initialization still apply. Attach keys with `budget_group_id`, noting that membership changes do not reassign prior spend history. Group and individual key limits both apply, including [fail-closed initialization](../operate/operations.md#spend-budget-reconciliation). Writes require `keys` and project change authority.

Budget-group and notification-resource deletion supports optional `If-Match` and `Idempotency-Key` headers. Retained accounting or delivery dependencies return 409. Disable or detach resources when retained history prevents deletion. Successful deletion is audited and replayable.

## Key response metadata

After an attempt or fallback, the gateway reports `X-OLP-Attempts`, `X-OLP-Retries`, `X-OLP-Fallbacks`, `X-OLP-Overhead-Duration-Ms` and, when known, `X-OLP-Fallback-Reason`. These headers need no opt-in. They also appear on pre-commit errors after an attempt or fallback. A rejection before either event omits them.

The key policy `response_metadata` is off by default. Enable it on creation, with `PATCH /api/v1/api-keys/{api_key_id}` or in **Network & Rotation → Add gateway metadata headers** for `X-OLP-Route-Revision`, `X-OLP-Provider` and `X-OLP-Upstream-Model` when known, plus `X-OLP-Cost` on priced, non-streaming successes. On cache hits, enabling the policy adds `X-OLP-Attempts: 0`, `X-OLP-Route-Revision` and, for unary replies, `X-OLP-Cost: 0`. Pre-commit errors omit cost. See [gateway metadata](../develop/gateway.md#gateway-metadata). Callers address routes rather than upstreams, so the gateway names the provider that served a request only to keys that opt in. The gateway does not scrub what an upstream says about itself. Upstream rejection messages are relayed with credential values redacted regardless of policy and may still name the vendor or model. Rotation keeps the setting, and a change takes effect on each gateway's next authority refresh.

The remaining-allowance headers need no opt-in. A key with a requests-per-minute or tokens-per-minute limit receives the [rate-limit headers](../develop/gateway.md#rate-limit-headers) of its surface for the dimensions it limits, and a key with neither receives none.

## Management tokens and provisioning

Owners open **Identity** and choose **Management tokens** (`/identity/tokens`) to create management tokens at `/api/v1/management-tokens`. Secrets (`olpm_`) are shown once and stored as HMACs with an expiry of at most 366 days. Delegable scopes are `read`, `access_read`, `access`, `settings`, `configure`, `keys`, `playground`, `usage`, `read_payloads`, `manage_projects` and `manage_organization`. Effective scopes intersect the creator's current role, active and external authorization, and project memberships. A creator who regains authority restores tokens that were not explicitly revoked.

Machine bearer requests omit Origin and CSRF checks, while browser traffic retains those checks. Omitted `project_ids` grants access to all projects allowed to the creator, and explicit lists narrow authority. Project-scoped tokens cannot perform installation administration or configuration promotion. `manage_projects` supports installation project automation under current global owner authority without granting token administration. Organization operations additionally require their documented manager or global-owner authority.

Certain operations are never delegable to management tokens and require a signed-in browser session. Owner-session-only operations are `manage_tokens` (management token administration), `manage_sessions` (listing and revoking other members' sessions), `local_login` (changing local password sign-in availability) and `manage_plugins` (installing, approving and uninstalling plugins, plus listing, reviewing, permitting and revoking native MCP executables). Permitting native MCP executables also requires recent `mcp_executable_permit` proof. The `self` and `self_keys` operations cover a member's own profile, password, sessions, linked identities, MFA factors and [personal API keys](#personal-api-keys).

Some endpoints also require a browser session even when a management token can hold the corresponding operation.

| Operation | Browser-only requests |
| --- | --- |
| `read` | `POST /api/v1/budget-increase-requests` |
| `keys` | `GET /api/v1/delegation-options`, `POST /api/v1/delegation-consents`, `POST /api/v1/agents/{agent_id}/grant-enrollments` and `POST /api/v1/mcp-servers/{server_id}/grant-enrollments` |
| `playground` | `POST /api/v1/guardrails/evaluate` and `POST /api/v1/guardrails/compare` |

Revocation and expiry take effect immediately, and audit records attribute actions to the token. Configuration promotion needs `configure` plus permissions for changed pricing, settings, project key policies or installation identity policy. See [configuration promotion](../operate/automation.md#configuration-promotion).

`PUT /api/v1/provisioning/{source}/users/{external_id}` accepts authoritative `email`, `display_name`, `role` and `active` fields under owner or installation `access` authority. It creates passwordless provisioned accounts or updates a mapping, revoking sessions on each update and retiring invitations on deactivation. Email collisions and removal of the last usable owner are refused. `DELETE` reconciles the account as inactive. The `scim` source name is reserved.

Ordinary owner edits transfer a provisioned account to local management while retaining its mapping. External reconciliation then refuses with `provisioning_ownership_changed` and cannot silently reclaim the account.

## SCIM provisioning

Use `/scim/v2` with an installation-wide `access` management bearer token whose creator is a currently authorized owner. Browser cookies and project-scoped tokens cannot administer SCIM. Management CIDRs and admission rules apply, and errors use RFC 7644 `application/scim+json`, including early refusals.

Users and Groups support `POST`, `GET`, `PUT`, `PATCH`, `DELETE`, `POST .search`, filters, sorting and attribute projection. Pagination is one-based with at most 200 items per page, and `count=0` returns totals only. Filter and path bounds are 4096 bytes and 16 nesting levels, requests are bounded to 128 KiB and 15 seconds, and `PATCH` permits up to 32 atomic ordered operations. Filter values bind as SQL parameters. Attribute names ignore case while identity values are exact. Resource weak ETags support optional weak or strong `If-Match`, returning 412 on stale writes. Discovery documents declare the supported surface, and bulk, nested groups and password provisioning are unavailable.

`userName` is a unique email address. New users default to active passwordless viewers with assigned scope, and email matching never adopts local accounts. User OLP extensions set base role and scope. `DELETE` deactivates the user, removes inherited memberships and revokes sessions while retaining identity and history. Local takeover prevents SCIM reclaim.

Groups hold at most 1000 existing SCIM-managed users. Their OLP extension maps role, scope and up to 100 project manager or viewer grants. The highest role, global grant and unioned project memberships apply, and removing a group removes only inherited grants. Reconciliation revokes affected sessions and protects the last usable owner.

The **Directory sync** tab under **Identity** in the console and `/api/v1/scim/groups/{scim_id}/mapping` edit group policy under an ETag. Directory `PUT` omission preserves mappings, while an explicit extension replaces them. Portable `scim_group_mappings` use group names and destination project IDs. Missing groups are created empty while memberships and IDs stay local. Omission preserves policy, and explicit empty grants clear it. Artifacts containing mappings need installation `access` for export, plan, apply and replay, and unchanged mappings do not revoke sessions.

Identity metadata, group metadata and ownership tombstones follow identity lifecycle, while audit records follow audit retention. No passwords, bearer tokens or directory request bodies persist. Fixtures cover the supported profile, and external directory conformance requires separate qualification.

## Local multi-factor authentication

Profile supports one TOTP app and up to ten total factors, including WebAuthn security keys. Enrollment proves possession. First enrollment requires recent password or linked OIDC or SAML authentication, while later changes need an enrolled factor or recovery code. Automation tokens cannot manage personal factors.

TOTP uses six digits, SHA-1, 30-second periods and plus-or-minus one period of skew. Accepted counters cannot replay across replicas. WebAuthn checks exact origin and RP ID, challenge, user verification and signature counters, refusing clone warnings without identifying attestation. Use HTTPS DNS origins or `http://localhost` because IP and insecure origins do not offer WebAuthn. Hostname changes may require re-enrollment.

Password login with MFA returns a five-minute HTTP 202 challenge completed at `POST /api/v1/auth/mfa/verify`. Challenges bind account, MFA revision and session, allow five failures plus source and account throttles, and recheck login availability. Recent-authentication proofs also wait for the factor, and browser CSRF still applies.

First enrollment returns ten one-use 128-bit recovery codes once, and replacement invalidates the old set. Lost enrollment replies are not replayable, so use an enrolled factor to replace recovery codes. Successful enrollment rotates session and CSRF tokens and revokes other sessions. Removal also revokes other sessions, and removing the last factor clears recovery codes and authentication strength. Changes use `If-Match`, fresh proof and metadata-only audit.

`auth.mfa_required=true` blocks unverified local sessions and gives unenrolled password users a restricted enrollment challenge. The last factor cannot be removed while MFA is required. OIDC and SAML sessions rely on their identity provider's policy. Portable `require_local_mfa` changes need `access` plus `configure`, while factors and proofs remain local.

Factor secrets use `mfa_totp` and `mfa_webauthn` seals, while recovery and control tokens use purpose-separated HMACs. Pending challenges and enrollment secrets expire within five minutes. Back up the database and master-key ring together, and use offline recovery below if locked out.

## Account recovery

`olp account reset-password EMAIL PASSWORD_FILE [--reset-mfa] [flags]` is an offline operator command that resets the password of an existing active account. The password file must be a regular file readable only by the operator (no group or other permission bits), at most 4097 bytes and valid UTF-8. One trailing line ending is removed and the usual 12 to 1024 character policy applies. A successful recovery invalidates all sessions and recent-authentication grants for the account, leaves role, active state, lifecycle ownership and OIDC authorization untouched, and writes a system-attributed `user.password_recover` audit record.

Ordinary recovery preserves enrolled MFA. The explicit `--reset-mfa` (or `-reset-mfa`) option removes factors, pending enrollment secrets and recovery codes, and records `user.mfa_recover`. It leaves `auth.mfa_required` intact, so the next local sign-in must bootstrap a new factor when MFA is required. Pass `--reset-mfa` anywhere among the configuration flags after `PASSWORD_FILE` and before `--`. The command prints only the account ID, email and `password_recovered` and `mfa_reset` flags without echoing the password. A missing or inactive account fails with a generic recovery error that does not confirm whether the address exists.

## Mutation and audit boundaries

The [management contract](../../management/management.json) declares each operation's authority. Protected writes reauthorize in a transaction that holds the caller’s permission and resource locks. Changes to those permissions wait for active writes. Expensive hashing, discovery and verification run outside the transaction.

For versioned updates, send the observed ETag in `If-Match`. A stale value returns `412 etag_mismatch`. Where the header is optional, omitting it or sending `*` skips the version comparison.

For writes that support replay, use one `Idempotency-Key` per mutation (up to 200 bytes). Retry with the same actor, method, path, `If-Match` value and input. OLP reauthorizes the caller before returning the encrypted reply retained for 24 hours. Reusing a key with different input returns `409 idempotency_conflict`. Omitting the header skips replay storage where permitted. [Bulk key actions](#bulk-api-key-lifecycle-actions) require it. [Failed batch line retries](../operate/automation.md) use a separate key with a 256-byte limit.

Standard cursor-paginated lists accept up to 200 rows per page. Confirmed writes stay complete even when a subsequent refresh fails.

Public authentication uses fixed one-minute PostgreSQL admission windows allowing 10,000 requests per action globally, 60 per resolved source (30 for invitations), five per source and target pair, and 30 per known target. HMAC targets and sources plus capped counters prevent denied attempts from extending windows. Trust only actual proxies in `OLP_TRUSTED_PROXY_CIDRS` because forwarded chains are walked from the right.

Audit retains actor, resource, action, outcome, timestamp, peer IP and coarse user-agent family, never hashes, ciphertext, raw claims or full user agents. Passwords use Argon2id (64 MiB and three iterations), lookups use purpose-separated HMACs, and secrets and cached replies use record-bound AES-256-GCM. See [security](../develop/security.md).

## Console authentication

Set `OLP_PUBLIC_ORIGIN` to the exact HTTPS browser origin (loopback development may use HTTP). Unsafe browser requests need that `Origin`, and authenticated writes also need `X-CSRF-Token`. Session and recent-auth cookies are `HttpOnly`, `Secure`, `Path=/` and `SameSite=Lax`. Management responses normally use `no-store`. Public branding and OpenAPI reads use `public, no-cache` and support `If-None-Match` for revalidation. Health and metrics endpoints stay private.

Session and capability verification has a ten-second body-inclusive deadline. Passive failures retain page content with a Retry action and block writes until verification succeeds. Rotation invalidates older replies and sibling tabs without sharing credentials. `csrf_invalid` triggers verification and explicit review or retry rather than automatic mutation replay. Other 403 responses do not log the member out.

OIDC failures redirect with allowlisted reasons, and retrying creates a fresh flow. Recent authentication can use a linked identity provider even after password enrollment. Session inventory's **Last verified** updates at most once a minute, and coarse device labels are untrusted display hints.

## Project limit templates

Project policies replace up to 64 named templates through `GET` and `PUT /api/v1/projects/{project_id}/limit-templates`, requiring `keys` and project-manager authority for writes. Templates cap RPM, TPM, concurrency and daily, weekly, monthly and total USD dimensions, and may set `cost_basis` and `enforcement_mode` (`hard`, `soft` or `throttle`), which members inherit when unset locally (defaulting to `cost` and `hard`). Keys, budget groups and key or project end-user policies select `limit_template`, and `null` detaches it.

Each non-null template dimension acts as a ceiling that inline policy and digest overrides may tighten. When both the template and a member set a total budget, the smaller amount and longer interval apply. A lifetime cap stays non-resetting. Templates create no counters or aggregate owner, so existing member counters and history survive edits and detachment. Code mode keeps USD exemptions. Unknown or unassigned references are refused, and deleting a used template returns `409 template_in_use`.

`projects[].limit_templates` and project end-user template references promote. Omitting the map or sending `null` preserves existing templates, while an explicit empty map clears unused templates. Changed policy needs `keys` plus `configure`, and apply cannot strand local key or group references. Digest overrides, blocks, keys and budget groups remain local.

## Limits by route

Key `route_limits` maps up to 100 route slugs—including trailing `/*` wildcard route slugs such as `team/chat/*` (`^[A-Za-z0-9][A-Za-z0-9._:@/-]{0,255}(/[*])?$`, up to 256 characters)—to RPM, TPM, concurrency and exact daily, weekly, monthly and key-scoped total (`total_cost_limit`, optional `budget_duration`) USD limits. Empty dimensions are unlimited, and `null` or an empty map clears the limits. This policy grants no route access and supplements every other boundary.

All gateways and secret versions share each key and route counter. Fallback and retry cost belongs to the original ingress route, while classifiers use their own route. Collections without a single route use other limits. Code mode keeps USD exemptions, and system shadow or probe work is exempt from caller key limits.

Refusals use existing rate and budget errors and include `param` set to `route_limits.<slug>` where supported. Oversized estimates return `request_exceeds_token_limit`, and unknown cost balances return 503. Enabling a cap reconstructs prior window spend, while clearing it preserves history. Policy stays local with stable owners and numeric windows in the aggregate budget ledger.

## Limits by model

Key `model_limits` maps up to 100 upstream model identifiers (`^[A-Za-z0-9][A-Za-z0-9._:@/+=-]{0,255}$`) to RPM, TPM, concurrency and exact daily, weekly, monthly and key-scoped total (`total_cost_limit`, optional `budget_duration`) USD limits. Empty dimensions are unlimited, and `null` or an empty map clears the limits.

Unlike ingress-scoped route caps, `model_limits` is enforced during attempt admission once the gateway resolves the target upstream model. Refusals use existing rate and budget errors with `param` set to `model_limits.<model>` where supported, and oversized estimates return `request_exceeds_token_limit`. Exhausting one model's cap preserves fallback to uncapped models on the same route, while retries targeting the same model grow and settle a shared per-model cost hold. Clearing entries preserves history, unknown cost balances fail closed with HTTP 503, and code mode keeps USD exemptions.

## Installation and project budgets

Aggregate USD budgets supplement organization, key, group, end-user, route, attribution and supply caps. Shadow and paid probes count, while code subscriptions do not.

`GET` and `PUT /api/v1/budgets/installation` need global `read` and `settings` respectively. `/api/v1/projects/{project_id}/budget` needs project visibility for reads or `keys` plus project-manager authority for writes. `GET` and `PUT` aggregate budget responses return `subject_id` so API callers and the console can bind aggregate `budget.threshold` notification rules. Writes accept `If-Match` and require an explicit `policy` object or `null`, with exact-decimal `daily_cost_limit`, `weekly_cost_limit`, `monthly_cost_limit`, `total_cost_limit`, optional `budget_duration`, `cost_basis`, `enforcement_mode`, optional `throttle_percent`, `throttle_requests_per_minute`, `throttle_tokens_per_minute`, `rollover_overspend`, and `rollover_unused_cap`. The `cost_basis` field is `cost` (the default, what the provider bills) or `charge` (what the consumer owes under its rate card, as covered in [pricing](../operate/pricing.md#rate-cards-and-charge)), and `enforcement_mode` is `hard` (the default), `soft`, or `throttle` (requiring `throttle_percent` and at least one fallback RPM/TPM limit). Budget status reports expose `enforcement_mode`, `enforcement_state` (`normal`, `throttled`, `soft_exceeded`, or `exhausted`), `applied_throttle_percent`, and per-window `rollover_adjustment` alongside live and retained spend plus monthly unpriced attempts on the enforced basis. Supply-side caps, including spend caps, connection limits and slot limits, always measure provider cost, remain `hard`-enforced, and do not take a consumer charge basis.

Every boundary reserves before dispatch and refunds on later refusal. In `hard` mode, cost exhaustion returns `429 budget_exhausted`; in `soft` mode, requests proceed past exhausted cost limits while the gateway logs a warning, increments `olp_key_budget_rejections_total`, and continues enforcing rate limits. In `throttle` mode, an exhausted budget allows requests at reduced rates while spend continues to accrue. Check the reported enforcement state to distinguish configured throttling from an active rate reduction. Unknown balances still fail closed with HTTP 503 until reconstruction completes. Settlement replaces estimates with actual cost. Missing or stale pricing reserves nothing. [Unpriced attempts](../operate/pricing.md#completeness-and-unpriced-attempts) add nothing to accrued cost and still count as unpriced. These limits cannot guarantee an invoice cap. Calendar windows and stable ledger owners survive cap removal.

For `503 cost_accounting_incomplete`, inspect **Cost admission accounting**
under **Health → Request metadata** and [check for accounting gaps](../operate/operations.md#accounting-delivery-and-shutdown).
If accounting is ready, check outstanding work for the affected owner.
Raising a budget cannot restore missing usage evidence.

Portable project `budget` omission or `null` clears the budget. `installation_budget` omission or `null` preserves the existing budget, while an empty object clears it. Changed project caps need `keys`, and changed installation caps need `settings`, in addition to `configure`.

## Weekly budget windows

`weekly_cost_limit` applies independently to keys, groups, templates, aggregate, end-user, key-route, key-model and attribution budgets. ISO weeks start Monday at local midnight and may cross months or years. Supply connection, slot and route budgets retain day and month dimensions, and subscription USD exemptions remain.

Admission uses Valkey time, accrued spend and active reservations. Cost exhaustion returns 429 in `hard` mode (or logs a warning and increments `olp_key_budget_rejections_total` while allowing requests in `soft` mode), while unknown, stale or incomplete reconstruction returns 503. Reports expose `weekly`, notifications accept `window_kind` set to `"week"`, and limiter metrics use `window="weekly"`. Unpriced counts remain monthly.

## Total and custom-duration budgets

`total_cost_limit` sets an exact-decimal USD ceiling over a lifetime or custom rolling window, and optional `budget_duration` configures a recurring window matching `^[1-9][0-9]*(m|h|d|w)$` bounded between `1m` and `3650d` (for example `30m`, `1h`, `10d` or `2w`). Setting `budget_duration` requires `total_cost_limit`.

When `budget_duration` is omitted, `total_cost_limit` acts as a non-resetting lifetime cap anchored at account creation, total-budget activation, or the latest spend reset (with sentinel end timestamp `2100-01-01T00:00:00Z`) unless spend is explicitly reset. When `budget_duration` is set, windows roll forward in fixed intervals of that duration from the anchor. Total and custom-duration budgets apply across API keys, `route_limits`, `model_limits`, installation budgets, organization budgets, project budgets, project attribution budgets (including `delegation_pair`), budget groups, limit templates and end-user policies. Enabling `total_cost_limit` on an existing shared scope anchors the new total pool at activation time without resetting existing calendar windows; clearing `total_cost_limit` preserves historical usage in `olp.attempt_usage_facts`. When a limit template intersects with inline limits, the tighter `total_cost_limit` wins and inline `budget_duration` takes precedence over the template's `budget_duration`. Detail and usage responses expose the active total or lifetime window under `budget.total` (for keys and budget groups) or `usage.total` (for aggregate and attribution budgets), and cost-exhaustion behavior follows the boundary's `cost_basis` and `enforcement_mode` (`olp_key_budget_rejections_total` tracks `daily`, `weekly` and `monthly` labels only). Unknown or stale custom-window ledger state fails closed with HTTP 503.

### Rollover on recurring budgets

Rollover is opt-in. The first interval starts without a carried balance. At reconciliation, unused credit from the previous interval increases the effective limit up to the configured carryover cap. Overspend carried as debt increases the opening accrued balance. For example, a recurring $10 budget with $4 left and a $3 carryover cap allows $13 in the next interval. With overspend rollover enabled, spending $12 against a $10 limit starts the next interval with $2 already accrued.

## Resetting API-key spend

`POST /api/v1/api-keys/{api_key_id}/reset-spend` (`reset_api_key_spend`) zeroes accrued spend from now forward without deleting historical usage records in `olp.attempt_usage_facts`. Calls require `keys` authority and key change access, plus `X-CSRF-Token` for browser sessions. Use the optional `If-Match` and `Idempotency-Key` headers to protect against stale or repeated resets. Revoked keys cannot be reset (`409`).

Send an optional JSON body `{"model":"<upstream-model-id>"}` to reset only that upstream model's per-model spend account; omit the body, send `{}` or send `{"model":null}` to reset total key spend and all key-scoped aggregate budget accounts. The operation advances the `spend_reset_at` watermark, clears materialized cost-window rows, updates the key ETag, advances key authority (`runtime_generation`), emits the `api_key.reset_spend` audit event, and returns `id`, `etag`, `spend_reset_at`, `runtime_generation` and optional `model`.

After recording the reset in PostgreSQL, the server immediately overwrites live Valkey counters with fresh zeroed snapshots. If that immediate Valkey refresh fails, the reset remains recorded and the endpoint returns HTTP `503 spend_reset_refresh_failed` so callers can retry or wait for reconciliation.

## Budget time zone

Set `budgets.time_zone` (default `UTC`) to an IANA zone in **Settings** or through `PUT /api/v1/settings/budgets.time_zone` with an ETag and `{"value":"America/New_York"}`. Day, week and month periods finish on their old schedule and switch independently at the next boundary. Initial new-zone periods may shorten to align civil time. Later edits replace pending transitions rather than active or historical windows.

Valkey time and one durable calendar govern admission, reconciliation, supply, reports and notifications, including DST and fractional-hour boundaries. Missing or expired evidence fails closed. `budget_calendar_changes` stores historical zones and effective instants, and hourly `budget_bucket` splits cost evidence when needed. Subscription provider and token windows remain separate.

Portable `budget_time_zone` omission or `null` preserves the existing zone, and changes need `settings` plus `configure`. Apply schedules against destination windows without copying source history or resetting spend.

### Project attribution budgets

Replace a project's complete budget map at `PUT /api/v1/projects/{project_id}/attribution-budgets` with `keys` and project-manager authority. Send the project ETag in `If-Match` to guard the replacement.

```json
{"budgets":{"team":{"core":{"weekly_cost_limit":"500"}}}}
```

A project can configure at most 64 exact label and value pairs, and each pair needs a positive day, week, month or total cap. `GET` needs `read` and project visibility. Resolved labels after pins and requirements select independent shared project counters. Caller-selected labels can be omitted or changed, so [require and pin](#attribution-requirements-and-pinned-labels) allocations when necessary. Other boundaries still apply. Refusals identify `attribution_budgets.<label>.<value>` where supported, and unknown balances return 503.

Matching caller, classifier and shadow usage counts, while unlabeled probes do not invent labels. Background usage keeps original labels, and code mode keeps USD exemptions. Stable pair owners and history survive cap removal. Portable `projects[].attribution_budgets` omission, `null` or empty maps clear budgets, and changes need `keys` plus `configure`.

Use the reserved `delegation_pair` budget key to set a shared limit for an agent and its delegating principal. The value is the `delegation_pair_digest` returned when a member consents or an agent obtains a delegation grant. For example, replace the complete budget map with the pair ID and the desired limit.

```json
{"budgets":{"delegation_pair":{"PAIR_BUDGET_ID":{"daily_cost_limit":"50"}}}}
```

The gateway derives the pair ID from the authenticated principals and rejects it in caller attribution. Pair limits apply alongside key, agent and other attribution limits. A member and agent keep the same pair ID across consent renewals and replacement keys. Removing a limit does not erase recorded spend.

## Temporary budget increases

`POST /api/v1/budget-increases` adds exact USD to an existing day, week or month cap at installation, organization, project, key, group, key-route, end-user or attribution boundaries. Target a member directly rather than its template, and manage supply caps separately.

Creation needs a 1 to 256 character single-line reason and target authority (`settings` for installation, organization-manager authority for an organization, or `keys` and project-manager access). Expiry defaults and clips to the end of the window, and up to eight active increases add together per owner and window. Other budgets still apply and unknown balances fail closed. No spend or reservation resets occur.

Valkey checks the original window and expiry without waiting for authority refresh. Cap edits retain the exception, while cap removal makes it irrelevant. Key rotation preserves ownership. `GET` is scope-filtered, and `DELETE` needs creation authority and accepts `If-Match`. Use `Idempotency-Key` on creation so a retry returns the same increase without extending it.

Reports separate `effective_limit`, `temporary_increase` and `increase_expires_at`, while threshold notifications keep the permanent or template cap. Rows retain audited target, amount, reason and expiry metadata after revocation. Increases are destination-local and excluded from configuration promotion.

### Requesting an increase

A signed-in member with a browser session who can see a project can ask for one increase against that project budget with `POST /api/v1/budget-increase-requests`, giving the project, the day, week or month window, an exact amount and a reason. Management tokens cannot submit this request. The request binds to the project budget, its current window and its base cap at that moment, and asking never changes serving limits. Project members submit and review requests from **Budgets -> Increase requests** (`/budgets/increases`) in the console.

Approving or declining takes the `keys` operation and project-manager access, the same authority as granting the increase directly, through `POST /api/v1/budget-increase-requests/{request_id}/approve` and `POST /api/v1/budget-increase-requests/{request_id}/decline`. Nobody can approve their own request, installation admins included, while direct grants keep their existing permission and audit trail.

Approval records the decision and creates one normal increase in the same audited transaction, serialized per budget and window together with direct grants, after rechecking the base cap, the window, the eight active increase limit and the request state. Distinct approved requests add together, and a repeat approval returns the recorded decision without granting again. A changed base cap or a rolled window returns `budget_increase_request_stale` and needs a new request, while a full window returns the usual `budget_increase_limit` conflict with no grant and the request left pending. Pending requests read as expired once their window ends, and pending, declined and expired requests never change serving limits.

## Workload JWT identity

Owners register `/api/v1/workload-issuers` with installation `access` authority (up to 64 issuers per installation). Definitions declare an immutable `issuer` URL, a mutable `jwks_url`, audiences, `RS256`, `RS384`, `RS512`, `ES256`, `ES384`, `PS256` or `EdDSA` algorithms, a 60 to 86400 second maximum lifetime, disabled key IDs and ordered mappings (1 to 32 per issuer). JWKS requests follow the [installation egress policy](../operate/configuration.md#provider-egress-policy). Updating an issuer through `PUT /api/v1/workload-issuers/{issuer_id}` cannot change `issuer`, while updating `jwks_url` or enabling a disabled issuer revalidates the JWKS endpoint outside the write lock before saving.

Exact claim matches at JSON pointers select the first matching mapping, which pins a fixed project, limit template, consumer scopes and optional resource allowlists. Mappings support all seven consumer scopes (`inference`, `models_read`, `guardrails`, `tools`, `agents`, `traces_write` and `delegate`), plus `allowed_toolsets`, `allowed_agents` and `agent_principal`. `route_groups` is required only when `inference` or `models_read` is selected. An empty `match` map accepts otherwise valid subjects from the issuer. Provider-state permission defaults off, and optional `end_user_claim` values must use bounded identifier syntax. Claims cannot select arbitrary projects or management authority, and all attribution and budget policies apply.

Requests require a valid signature, exact issuer and audience, subject, issued-at and expiry timestamps, not-before when supplied, and a bounded token lifetime. Tokens are at most 32 KiB. Only public RSA 2048 to 8192 bit, P-256, P-384 and Ed25519 keys qualify, and ambiguous, private or symmetric keys and token-selected key URLs are refused. JWKS caches last one minute, unknown-key refreshes run at most once every 15 seconds, and last-good fallback lasts five minutes. Disablement follows authority freshness, and disabled definitions do not resolve unavailable templates, route groups or agent resources until enabled.

An installation-separated issuer and subject HMAC registers a digest-only principal with ordinary shared counters and resource ownership, with no static secret. Revocation and pausing use the API key endpoints, while mapping-owned policy cannot be edited or rotated there. Existing principals cannot move to another mapping or project. JWTs, raw subjects and claims stay in memory, while persisted records contain configuration, digests and UUIDs.

Portable issuer definitions need installation `access` for export, plan, apply and replay. Omitted or empty lists preserve existing issuers, so disable explicitly. Principals and signing keys remain local. Realtime checks expiry and authority every five seconds, and renewed same-subject tokens may finish retained work. Code mode also requires pool assignment and refuses concurrent issuer edits with `code_workload_changed`.

### Delegating an API key to a workload agent

To approve a workload agent for short-lived delegation (`olpd_`) or member consent (`olpc_`), set `agent_principal: true` on its workload mapping with an exact `/sub` match plus an exact `/client_id`, `/azp`, or `/appid` match. See [agent delegation and pausing](agents.md#agent-delegation-and-pausing) for the `POST /v1/delegations`, `POST /api/v1/delegation-consents`, and pair-budget lifecycle.

## Organizations

Organizations contain projects at one level. Manager and viewer memberships add inherited access while direct project grants and global access remain. Use assigned scope to restrict people. Installation roles and token scopes still bound operations, and project-limited tokens cannot administer parent organizations.

Global owners create organizations and become managers. Reads need `read`, while rename, membership, project administration and budgets need `manage_organization` and manager authority. A token invoking global-owner authority also needs `access`. Membership writes use the organization ETag and protect the last manager (`409 last_organization_manager`). New organization projects inherit managers without adding permanent creator project grants.

Organization budgets use daily, weekly and monthly caps, standard calendar, reservation and reconstruction rules, and `budget.organization` refusal evidence. All applicable hierarchy caps apply, including system work, while code mode remains USD-exempt. Organization temporary increases use the same manager authority.

Portable organization names, budgets and project assignments exclude memberships. Creation and first assignment need `access`, and changed budgets also need `manage_organization`. Omitted organizations and assignments preserve existing state. Once assigned, projects cannot move (`409 project_organization_immutable`), and first assignment includes existing spend. Identity metadata, membership metadata and aggregate ledger history follow owner lifetimes.

## SAML console sign-in

Owners configure `/api/v1/saml/configuration` with global `access` and an ETag, while public trust reads need `access_read`. Metadata URL imports use the identity client and follow the [installation egress policy](../operate/configuration.md#provider-egress-policy). Register the displayed SP entity ID, ACS URL and certificate with the IdP. Signing-key rotation invalidates pending flows and requires IdP certificate updates.

The supported profile covers SP-initiated RSA-SHA256 Redirect requests and POST responses with exactly one independently signed, unencrypted assertion. Responses require a stable NameID, exact issuer, audience, recipient, destination and request binding, a current certificate, bounded times and bearer confirmation. OLP refuses SHA-1, wrapper-only signatures, ambiguous XML IDs or entities, unsolicited login, artifacts, encrypted assertions and single logout. Metadata permits one IdP role, one Redirect endpoint and up to eight signing certificates, and refresh is explicit.

Choose email, groups and display-name claims plus role mappings. Only SAML-managed users follow mapped roles, while linked local, SCIM or OIDC ownership stays unchanged. Signed role loss revokes sessions even when login is denied. Email collisions require explicit fresh-proof linking, and owner edits or unlinking preserve recovery paths.

ACS POST creates no session. It validates the assertion, checks assertion replay, seals verified facts and redirects to same-site completion. Completion requires the initiating `Secure`, `HttpOnly`, `SameSite=Lax` cookie and one-use state. Five-minute flow and receipt limits and configuration ETags bind both stages, and return destinations stay local. Disabling SAML revokes its sessions. Sensitive-action proofs require fresh IdP authentication and exact user, session and subject matching with purpose- and resource-bound one-use limits. SAML can authorize first local-MFA enrollment but cannot replace enrolled factors.

Portable public trust and mappings need `access` for export, plan, apply and replay, and omitting them or passing `null` preserves existing state. Destination signing identity remains local. Keys and flows use `saml_key` and `saml_flow` seals plus replay, state and cookie HMACs, and raw assertions never persist. Fixtures and browser checks cover this profile, while production IdPs require separate qualification.

### Budget refusal evidence

Cost refusals keep `budget_exhausted` and expose their boundary in messages and supported parameters. Request history's `budget_boundary` is a fixed hierarchy label without raw identifiers or label values. Unknown balances remain availability failures, distinct from budget exhaustion and ordinary rate limits.

For guardrail scope rules (`guardrails` API-key scope and attachment permissions), see [Guardrails](guardrails.md). For retained provider-state and batch authorization (`allow_provider_state` and `X-OLP-Route`), see [Compatibility](compatibility.md#provider-retained-state-and-batches).
