# Agents, MCP servers, toolsets, prompts, and workflows

OLP governs agentic traffic through project-owned upstream MCP server registrations, published toolsets, versioned prompts, gateway-executed tool loops with human approval checkpoints, Agent-to-Agent (A2A) proxying with callback capability tokens, short-lived delegation, personal user grants, and durable execution accounting. Each layer enforces live authority freshness and keeps pending agent spend separate from observed spend.

See [access control](access.md) for API key scopes, key pausing, and workload identities, [compatibility](compatibility.md) for model surfaces, [console](console.md) for operator navigation, [management automation](../operate/automation.md#management-mcp) for the separate administrative MCP endpoint, and [observability](../operate/observability.md) for traces and exports.

## Upstream MCP servers

Project-owned upstream MCP servers are registered through `/api/v1/mcp-servers` (up to 1,024 active registrations per installation). Reads need `read` and project visibility; mutations need `configure` and project change authority. Optionally send `Idempotency-Key` to replay a write and the observed ETag in `If-Match` on `PUT` or `DELETE` to detect concurrent changes.

Create specifies a project UUID, name, `enabled`, and immutable transport (`streamable_http` with an egress-checked `endpoint`, `openapi` with an inline or egress-checked `spec_url` OpenAPI 3.0/3.1 or Swagger 2.0 specification, or approved experimental `stdio`). On `PUT`, omitting `enabled`, `unit_price`, `tool_prices`, or rate and concurrency limits preserves them. Setting `unit_price` to `null` clears pricing and a null limit resets defaults. New `streamable_http` and `stdio` registrations start with an empty catalog and certify tools via preview and approval; `openapi` registrations compile and certify their selected REST operations immediately (with optional `base_url` override, `allow_operations`/`block_operations`, and `tool_overrides`) and execute tool calls directly as egress-checked HTTP requests without a live MCP `initialize` handshake. Preview and approval negotiate an upstream MCP session (versions `2025-03-26`, `2025-06-18`, or `2025-11-25`, JSON or SSE, up to 16 pages, 128 unique tools, and 1 MiB of compiled object schemas)—or re-fetch and recompile a remote `openapi` `spec_url`—outside database transactions without invoking tools, then canonicalize tool and schema order into a SHA-256 catalog digest.

For an OpenAPI registration, use **Fetch spec** or upload a JSON or YAML file of up to 4 MiB. Review the resolved API URL and select the operations to expose. Remote documents must be available without authentication. The gateway rejects redirects, query strings on the configured URLs, external schema references and reserved transport headers. API bearer credentials are sent only on tool calls. Use an explicit `base_url` for OAuth with a remote specification or when a bearer-protected API has a different origin from the specification. Catalog refresh keeps the approved API endpoint. To promote the configuration, first import and certify the matching OpenAPI registration at the destination. Promotion checks the endpoint and catalog digest and preserves the local binding.

The optional write-only `credential` holds a bearer token sealed under `mcp_credential`. To reuse it on `PUT`, keep the same `endpoint` and omit `credential`. When moving a server that has a saved bearer, supply a new credential or send `"credential": null` to clear it.

`GET` returns the pinned catalog and ETag without adopting live drift.
Use `GET /api/v1/mcp-servers/{server_id}/revisions/{revision_id}` to read
a retained revision. `DELETE` retires the registration and deletes its bearer
while retaining history.

For a saved remote server, `POST /api/v1/mcp-servers/{server_id}/catalog-preview` lists added, removed and modified tools and the published toolsets that pin them. Preview leaves the certified revision active.

For OpenAPI servers, review **REST request changes** before approving. The
`mapping_changes` list compares the certified and proposed HTTP method,
path, operation ID, parameter locations and request body binding for each
affected tool. A tool's `changed_fields` includes `request_mapping` even if its
description and input schema are identical. For a new tool the preview
omits `saved`. For a removed tool it omits `discovered`.

Send the reviewed `protocol_version` and `digest` to
`POST /api/v1/mcp-servers/{server_id}/catalog-approval`. Use the preview's
ETag as `If-Match` and optionally supply an `Idempotency-Key`. If discovery
changes again, the gateway returns `409 mcp_catalog_changed` and keeps the
previous mapping. Approval of an unchanged catalog returns the current
registration. A successful change creates a new immutable revision. Republish
affected toolsets to use it.

### Discovering, simulating, and calling MCP tools

Callers holding the `tools` scope and a toolset allowlist can list tools (`GET /v1/mcp/tools`), dry-run validation (`POST /v1/mcp/tools/simulate`, checking authority, schema, and pricing without upstream I/O), invoke tools via JSON (`POST /v1/mcp/tools/call`), or open Streamable HTTP sessions at `POST /mcp` (MCP `2025-03-26`, `2025-06-18`, or `2025-11-25`; use `?toolset_id={id}` to pin a single toolset; send `Mcp-Session-Id` and `MCP-Protocol-Version`; close with `DELETE /mcp`). Sessions store binding metadata in shared Valkey (15-minute idle TTL, up to 64 per key, refused without Valkey). Sampling, elicitation, roots, and standalone `GET /mcp` streams are refused.

Omit `toolset_id` to pin the accessible published toolsets on the key. A session with more than one pinned toolset is federated. Use names and URIs exactly as returned by the gateway. In federated sessions, tool names are `{server UUID without hyphens}-{tool alias}`. The session binds the selected revisions and rechecks authorization on subsequent requests.

Check the capabilities returned by `initialize` before using `resources/list`, `resources/templates/list`, `resources/read`, `prompts/list` or `prompts/get`. These methods contact live upstream servers. An unavailable capability returns `unsupported_capability`. In federated sessions or when several servers supply a capability, OLP prefixes prompt names with the server identifier and a hyphen, and wraps resource URIs as `olp://{server UUID without hyphens}/{upstream URI}`. Pass the full identifier back when reading a resource or fetching a prompt.

`POST /mcp` requires a single `Content-Type: application/json` header and an `Accept` header permitting `application/json` under RFC 9110 media-range specificity (`application/json` > `application/*` > `*/*`) and quality (`q`) rules (an omitted `Accept` header is permitted). If present, JSON-RPC `params` must be an object or array. After `initialize` creates a session, `ping` can run before `notifications/initialized`. Other session requests must wait for initialization. The notification `notifications/initialized` activates the session and returns HTTP 202 on success, or fails if the session is missing or the session store is unavailable:

| HTTP status | Error code | Condition |
| --- | --- | --- |
| `400` | `parse_error` | Unreadable body or JSON-RPC `-32700` parse error. |
| `400` | `invalid_request` | Invalid JSON-RPC 2.0 envelope or `initialize` without a request ID (`-32600`). |
| `404` | `session_not_found` | Missing or expired session on `notifications/initialized` or session requests. |
| `406` | `not_acceptable` | `Accept` header does not permit `application/json` under RFC 9110 specificity and `q`-value rules. |
| `413` | `request_too_large` | Request body exceeds the 1 MiB limit. |
| `415` | `unsupported_media_type` | Missing, duplicate, or non-`application/json` `Content-Type` header. |
| `503` | `session_unavailable` | Session store unavailable during `notifications/initialized` or session lookup. |

Opening a session and every tool dispatch certify the live upstream catalog against the pinned server revision digest, refusing drifted servers with `tool_definition_changed` (or `tool_schema_invalid` for broken pinned schemas) without dispatching. `notifications/tools/list_changed` invalidates cached session certification.

Both `streamable_http` and `stdio` transports support `text`, `image`, `audio`, `resource` (embedded text or base64 blob), `resource_link`, and object structured content blocks in tool results. Every tool call requires a caller retry key (`call_id` on JSON, `params._meta["olp.call_id"]` on `/mcp`, 1 to 256 bytes) bound to the calling key, pinned toolset revision, tool, and byte-exact argument digest for 24 hours. Exact repeats return the retained in-memory result—preserving `resource` and `resource_link` blocks (including embedded resource contents, icons, annotations, and metadata)—or `result_not_retained` / `call_in_progress`, while changed arguments return `call_id_conflict`.

Unconfirmed transport or protocol failures (or failed settlement of an upstream error) stay `outcome_unknown` until resolved via `POST /api/v1/mcp-tool-calls/{call_id}/resolve` with a SHA-256 evidence digest and an optional `Idempotency-Key`. In contrast, typed upstream JSON-RPC errors settle as `upstream_error` rather than `outcome_unknown`:

| Surface | HTTP status | `upstream_error` response shape |
| --- | --- | --- |
| `POST /v1/mcp/tools/call` | `502` | `status: "upstream_error"`, `attempt_id`, `dispatch_id`, and `error` (`code: "upstream_error"`, `upstream_code`, optional `upstream_data`). |
| `POST /mcp` | `200` | JSON-RPC error preserving the upstream numeric code and message, with `error.data` (`code: "upstream_error"`, `status: "upstream_error"`, `attempt_id`, `dispatch_id`, optional `upstream_data`). |
| Gateway tool workflows | `502` | Error code `upstream_error` preserving the sanitized upstream message. |

When tool guardrails are active or the upstream error message or decoded JSON `data` reflects the server credential, OLP suppresses diagnostics by stripping `upstream_data` and replacing the error message with `"The upstream MCP server returned an error."`, preserving only the numeric error code. A successful tool result that reflects the server credential, in text, structured content or decoded base64 image, audio or resource data, is withheld: the call fails with the same `upstream_error` response and is accounted as one. Inspect attempts via `GET /api/v1/mcp-tool-calls` or **Agents & Code mode -> Activity -> Tool calls** (`/activity/tool-calls`).

Tool pricing (`unit_price` and per-tool `tool_prices`) pins in the certified server revision (`0` means free, omitted means unpriced and refuses with `tool_unpriced` when any monetary budget applies; tool calls settle the same unit price under both `cost` and `charge` bases). Mutable server limits (`calls_per_minute`, `max_concurrency`, `per_key_calls_per_minute`, `per_key_max_concurrency`, defaulting to 60/min and 8 concurrent, capped at 60,000/min and 1,024 concurrent) update in place without certifying a new revision or drifting toolsets.

In **Activity**, the **Tool calls** table shows **Unknown (unpriced)** when an automatic settlement has no price. An explicitly free call shows `0 / 0` for cost and charge. A reviewed settlement can supply observed amounts. Check the call detail and [pending agent spend](#runs-spans-investigations-and-pending-agent-spend) before resolving an unknown outcome.

### Test a certified tool

Open **MCP servers**, select an enabled server and choose **Certified tools**. Select a tool, review its schema, edit the sample JSON and choose **Validate arguments**. With configuration access you can also use `POST /api/v1/mcp-servers/{server_id}/tool-tests` with `tool_name`, an `arguments` object and `mode`. The default mode, `validate`, checks the arguments locally.

**Run live test** requires confirmation. The API equivalent, `mode: "live"`, invokes the upstream tool and can change remote data or incur charges. The timeout is 20 seconds. Servers requiring personal OAuth or delegated identity return `409 mcp_user_grant_required` for static-credential live tests. Use the [personal grant flow](#personal-grants) to invoke those tools.

### Investigate slow or failing tool calls

In **Activity → Tool calls**, filter by server, tool alias, status, error flag or time range. The chart and breakdown show volume, error rate and latency percentiles. With **All time** selected, the table shows all matching calls and the chart covers the last 24 hours. Only completed calls contribute to latency.

For API access, send `start` and `end` as RFC 3339 timestamps up to 30 days apart to `GET /api/v1/mcp-tool-calls/analytics`. Choose `granularity=hour` or `day`. Append `/breakdown` to group results by `dimension` (`server`, `tool_alias`, `status`, `project` or `api_key`). To inspect individual calls over the same interval, use `GET /api/v1/mcp-tool-calls` with `started_after` and `started_before`. The start is inclusive and the end is exclusive.

### Personal grants

MCP servers and A2A agents configured with personal OAuth require an unexpired, unrevoked grant matching the exact server/agent, endpoint, client, audience, scopes, project, and individual (`user_grant_required` when missing; static credentials never act as fallback).

Start key-bound enrollment with `POST /api/v1/mcp-servers/{server_id}/grant-enrollments` or `POST /api/v1/agents/{agent_id}/grant-enrollments` (`{"api_key_id": "<UUID>"}`). For workload end users with a verified end-user claim, call `POST /v1/mcp/servers/{server_id}/grant-enrollments` (`toolset_id`) or `POST /a2a/{agent}/grant-enrollments`. Enrollment links expire after 10 minutes, claim once at `/api/v1/mcp-grant-enrollments/*`, and complete via browser PKCE S256 or device authorization under **Agents & Code mode -> My connections** (`/agents/grants`), managed via `/api/v1/mcp-user-grants*`. Access/refresh tokens, PKCE verifiers, and device codes are sealed separately, refresh once under a distributed lock outside DB transactions, and never follow redirects.

### Delegated tool identity

An MCP server using personal OAuth can also sign short-lived downstream JWTs with a sealed PKCS8 Ed25519 private key (`delegation` issuer/audience + write-only `delegation_private_key`). After checking publication authority and the caller's personal grant, OLP mints an audience-bound JWT identifying the authenticated key, verified workload end user, or delegated agent (`agent:<UUID>`). Changing delegation certifies a new server revision.

Supply `delegation_private_key` when enabling delegation or changing the server
endpoint, `delegation.issuer` or `delegation.audience`. To keep the signing key
on another edit, send the same delegation settings and omit the private key.
Omitting `delegation` disables signing. For cross-installation changes, follow
the [promotion steps](../operate/automation.md#configuration-promotion).

### Entra on-behalf-of grants

Configure the tenant issuer as a [workload issuer](access.md#workload-jwt-identity), then set `oauth.entra_obo.issuer`, `oauth.client_id` (middle-tier client), `oauth.audience` (downstream resource, scopes prefixed `<audience>/`), token endpoint, and write-only `entra_client_secret` on the MCP server or A2A agent (mutually exclusive with local delegated JWT signing). On the first eligible request carrying a verified user assertion with delegated `scp` claims (refusing `idtyp: app`, API keys, and header labels), OLP exchanges the transient assertion at the token endpoint without redirects and seals the resulting user grant without browser or device enrollment.

### Experimental stdio executables

Setting `OLP_MCP_EXECUTABLE_DIR` enables host-executed native MCP binaries that run with the gateway's OS privileges outside HTTP egress policy. An owner reviews the SHA-256 digest and permits the exact `(executable, digest)` pair in **MCP servers -> Native MCP executables** (`GET /api/v1/mcp-executables`, `POST .../review`, `POST .../permit`, requiring an owner browser session, CSRF, and recent `mcp_executable_permit` proof; revoke via `DELETE .../permissions/{digest}`). Register with `transport: "stdio"` and `stdio: {"executable", "digest"}` (immutable). Each call runs an isolated subprocess with no extra args and an empty environment, discards stderr, rechecks permission/digest/catalog on every call, and supports `text`, `image`, `audio`, `resource`, `resource_link`, and object structured content. Owner permissions never export in [configuration promotion](../operate/automation.md#configuration-promotion).

## Toolsets, agents, and prompts

Toolsets, agents, and prompts share a project-owned draft-and-publish lifecycle under `/api/v1/toolsets`, `/api/v1/agents`, and `/api/v1/prompts` (up to 256 active publications per project across all three kinds, up to 32 immutable revisions each; identical SHA-256 digests reuse existing revisions). Writes require `configure` and project change authority. Use `Idempotency-Key` for replay protection and `If-Match` to guard updates, publishes, retirements and label changes against stale reads. Both headers are optional. All three promote via [configuration promotion](../operate/automation.md#configuration-promotion).

- **Toolsets**: Pin up to 128 certified MCP tools (`server_id`, `revision_id`, `catalog_digest`, `name`, `alias`, optional `classification`: `"read_only"` or `"approval_required"`). Publishing verifies inside the transaction that every server is active, same-project, and matches its latest certified revision and digest.
- **Agents**: Pin remote A2A `1.0.0` peers (`endpoint`, `card_digest` SHA-256 of the AgentCard discovered at `<endpoint-path>/.well-known/agent-card.json` with origin-root `/.well-known/agent-card.json` fallback on `404`/`405`, up to 100 `toolset_revisions` and `route_revisions` for callbacks, `pricing_revision_id`, `max_cost`, optional `message_price`, `remote_work_bound_seconds` [1..3600, required for budgeted callers], `max_task_continuations` [1..128, default 32], `task_deadline_seconds` [1..3600, default 600], and mutually exclusive static `credential` or `oauth`). Changing trust boundaries (`endpoint`, `protocol`, `card_digest`, `credential_id`, `oauth`) additionally requires installation `access` authority. Publishing fetches and verifies the remote agent card (1 MiB, 30s timeout, egress-checked).
- **Prompts**: Store up to 64 KiB of templated messages (up to 256 `system`, `developer`, `user` or `assistant` messages) with `{{variable_name}}` placeholders and an object `variable_schema` (up to 256 variables), optional `default_parameters` (`temperature`, `top_p`, `max_output_tokens`), and `"staging"` / `"production"` labels (`PUT /api/v1/prompts/{publication_id}/labels/{label}`).

For each publication, append `/{publication_id}/revisions` to its collection URL to list revision summaries. Append `/{revision_id}` to that path to read a specific revision. Prompt revision summaries include `labels` and, when assigned, `label_weights`.

To assign a prompt label, send either one `revision_id` or a `targets` array with 1 to 10 distinct revisions of that prompt. Integer weights must be positive and sum to 100. For example, to split the `staging` label between two revisions, send the following body to `PUT /api/v1/prompts/{publication_id}/labels/staging`.

```json
{
  "targets": [
    {"revision_id": "019a0000-0000-7000-8000-000000000002", "weight": 90},
    {"revision_id": "019a0000-0000-7000-8000-000000000003", "weight": 10}
  ]
}
```

OLP compares each candidate with the first revision. Different required variables or conflicting types for shared properties return `422 incompatible_variable_schema` unless you explicitly set `allow_incompatible_variables: true`.

### Compare prompt revisions

Open **Agents and tools → Prompts** and select the prompt. Use **Inspect revision** to review the published definition, then check the label split before changing traffic. **Per-revision live metrics** shows requests, errors, latency, tokens and estimated cost. The corresponding `GET /api/v1/prompts/{publication_id}/metrics` request defaults to the last seven days and accepts RFC 3339 `start` and `end` timestamps.

Use **Evaluation runner** to compare a target revision with another revision on the same dataset before changing a label. The management API supports the same workflow.

1. Create a dataset with `POST /api/v1/evals/datasets` using `project_id` and `name`. Add examples with `POST /api/v1/evals/datasets/{dataset_id}/items`. Each item can include `input`, `variables`, `expected_output` and `metadata`.
2. Send `POST /api/v1/evals/runs` with `dataset_id`, `prompt_id`, `revision_id` and `route_slug`. Starting a run requires Playground access and project change permission. Use a non-retired prompt in the dataset's project. Runs dispatch requests and can incur charges. Use `max_items` (default 100, maximum 500) and an optional positive `max_cost_usd` to bound a run.
3. Choose named graders in `graders`. Supported types are `exact_match`, `substring`, `regex`, `json_schema` and `llm_rubric`. A model-based grader also uses a judge route. Review results with `GET /api/v1/evals/runs/{run_id}` or request cancellation with `POST /api/v1/evals/runs/{run_id}/cancel`.
4. Repeat with a second revision to compare outcomes. Assign a label separately after reviewing the results. [Configuration export](../operate/automation.md#configuration-promotion) requires one revision per label.

### Curate evaluation datasets

Use **Save to dataset** on a request or trace with a locally retained redacted payload. Review the extracted input and expected output before saving. To collect several examples, filter Request Explorer and use **Save to dataset** on the results. Bulk curation reads only the target project's requests. It requires `configure`, `read_payloads` and project change authority. Each captured payload read is audited. **Dataset readers can see saved cases after the original captures expire.**

- Send `POST /api/v1/evals/datasets/{dataset_id}/items/from-logs` with a body such as `{"filters":{"status_class":"errors"},"max_items":25}`. Check `created_count` and `skipped_count` for the requests examined.
- In the evaluation panel, choose **Import items** or send JSONL or CSV to `POST /api/v1/evals/datasets/{dataset_id}/items/import` as `application/x-ndjson` or `text/csv`. The request limit is 16 MiB and a dataset can hold 500 items. Invalid rows fail the whole import. Native JSONL fields and CSV column names are `input`, `variables`, `expected_output` and `metadata`. Use JSON objects for variables and metadata. The importer also reads Request Explorer's `eval_record` and `openai_messages` JSONL formats.
- Choose **Export JSONL** or use `GET /api/v1/evals/datasets/{dataset_id}/export.jsonl` to download the cases in native JSONL format.

For a `json_schema` grader, supply a self-contained schema of at most 64 KiB. Internal references such as `#/$defs/answer` work. External files and network references are disabled.

## Expanding published prompts on inference routes

On transformed routes, callers can render a published same-project prompt instead of sending inline messages (strict routes refuse with `400 invalid_prompt`). Send top-level `olp_prompt` on Chat Completions, Anthropic Messages, and Gemini generation, or native `prompt` with an `olpp_`-prefixed UUID on Responses, specifying exactly one of `label` (`"staging"`/`"production"`) or `revision_id`:

```json
{
  "model": "chat-support",
  "olp_prompt": {
    "id": "019a0000-0000-7000-8000-000000000001",
    "label": "production",
    "variables": {
      "customer_tier": "standard",
      "question": "How do I reset my password?"
    }
  }
}
```

For weighted labels, supply a stable `affinity_key` inside `olp_prompt` or `prompt` to keep related requests on the same revision while the label configuration stays unchanged. With no key, OLP uses the first nonempty value from `X-Prompt-Affinity`, `X-Session-Affinity` and the gateway request ID.

Supply all required `variables`. You can omit the object if none are required. Declared optional variables default to empty text. OLP renders JSON strings, numbers, booleans and `null` as text and rejects arrays or objects for declared variables. The generated Go client uses `map[string]string`.

Callers cannot mix a published prompt with inline input/system fields (`messages`, `input`, `instructions`, `system`, `contents`, `systemInstruction`). Rendered bodies must fit within route and installation size limits (413 if exceeded). A leading `system` or `developer` message lifts automatically into Anthropic `/system` and Gemini `/systemInstruction`, and `default_parameters` fill only omitted caller fields.

## Gateway-executed tool workflows and human approval

Transformed routes can execute published MCP toolsets inside the gateway by setting `tool_execution: "gateway"`, listing `toolsets`, and optionally setting `run_limits` and `responses_mcp_items: true` (strict routes refuse with `400 tool_execution_strict_route`). Workflows run on Chat Completions, Responses, Anthropic Messages, and Gemini generation with single choice (`n` or `candidateCount` = 1).

Callers inspect effective workflow capabilities on `GET /v1/models` under `capabilities.gateway_execution` and can narrow per-request toolsets (`olp_toolsets`) or bounds (`olp_run_limits`). Effective limits always take the minimum across prior paused state, route `run_limits`, key `run_limits`, and caller `olp_run_limits`:

| Field | Default | Allowed range | Exhaustion behavior |
| --- | --- | --- | --- |
| `max_iterations` | `8` | `1` to `32` | HTTP 400 `tool_iteration_limit` |
| `max_tool_calls` | `32` | `0` to `128` | HTTP 400 `tool_call_limit` |
| `max_duration_seconds` | `120` | `1` to `600` | Run deadline cancellation |
| `max_concurrent_runs` | Unbounded | `1` to `2147483647` | Admission refusal |
| `max_run_cost` | Unbounded | Exact nonnegative decimal | Refuses if unbounded or cap exceeded |

OLP rechecks live key, route, toolset, delegation, end-user, attribution, and client-IP authority on every model turn and every 4 seconds during active tool calls, cancelling mid-workflow on revocation or pause.

### Human approval pause and resume (`olp_approval`)

Tools classified `read_only` execute automatically. When the model requests one or more calls classified `approval_required` or unset (up to 32 per turn), OLP pauses the workflow, writes unconsumed rows to `olp.agent_approvals`, and seals a continuation token (`olpa_<key_version>_<approval_id>_<base64url>`, max 5 minutes, clamped to remaining run deadline).

Non-streaming requests return HTTP 200 with `{"type":"tool_approval_required","continuation_token":"...","calls":[...]}` (plus Responses `incomplete` metadata and `mcp_approval_request` output items when `responses_mcp_items` is enabled). Streaming requests deliver `olp_approval` on the surface's terminal pause frame. To resume, resend the exact original request transcript with top-level `olp_approval: {"approved": true, "continuation_token": "...", "arguments": {"<call_id>": {...}}}`. OLP verifies expiry, principal digest, transcript digest, argument digests, unchanged route/toolset revisions, and unconsumed approval rows, failing any mismatch or replay with `403 tool_approval_invalid`.

## Agent-to-agent (A2A) proxying and tasks

Callers holding the `agents` scope with the agent UUID in their allowlist reach published agents at `GET /a2a/{agent}/.well-known/agent-card.json` (verified against `card_digest`, rewritten to `{public_origin}/a2a/{agent}`) and `POST /a2a/{agent}` (JSON-RPC 2.0, A2A `1.0`, 1 MiB body/response/SSE event cap). The optional `A2A-Version` header or query parameter accepts `1.0` or a numeric patch version such as `1.0.2`. Patch numbers cannot have leading zeros. Supported methods are `SendMessage`, `SendStreamingMessage` (SSE), `GetTask`, `CancelTask`, and `SubscribeToTask` (SSE). Sends must omit `pushNotificationConfig` (`-32003`), `referenceTasks`, and `tenant` (`-32602`).

Every key has a built-in cap of 60 A2A sends/minute and at most 4 active or `outcome_unknown` tasks (`-32000`). Budgeted callers require `remote_work_bound_seconds` (missing bounds also return `-32000`). Each send reserves `message_price` as a durable `agent` execution debit and mints a short-lived callback capability token (`olpt_`, sent in `X-OLP-Task-Capability`, bounded by `task_deadline_seconds`, task `deadline_at`, and caller expiry). Remote peers present `olpt_` as Bearer auth only for `inference` or `tools` against the agent's pinned `route_revisions` and `toolset_revisions`, counted against `max_task_continuations` and rechecking live principal/pause/revocation authority on every callback.

When a remote peer returns `ErrTaskNotCancelable` on `CancelTask`, OLP calls `peer.Get` with `HistoryLength: 0`, records the remote terminal state locally to free the active-task slot (if the fetch succeeds and matches the upstream task ID), and returns `-32002`. If that reconciliation fetch fails, OLP still returns `-32002` without overwriting local state. Other failed upstream cancellation attempts record `outcome_unknown` locally and return the mapped A2A error code or `-32603` for an unrecognized failure.

| JSON-RPC code | Condition |
| --- | --- |
| `-32000` | Send rate limit (`60` sends/minute: `Agent send rate exceeded`), active/`outcome_unknown` task cap (`4` tasks: `Agent task limit reached`), or budgeted caller without `remote_work_bound_seconds` (`A finite budget requires a declared remote work bound`). |
| `-32001` | Task not found, not owned by the caller, or pinned revision unauthorized (`Task not found`). |
| `-32002` | Remote peer rejected `CancelTask` as non-cancelable (`Task not cancelable`). |
| `-32003` | Push notifications are not supported, including sends with `pushNotificationConfig`, push notification config methods (`CreateTaskPushNotificationConfig`, `GetTaskPushNotificationConfig`, `ListTaskPushNotificationConfigs`, `DeleteTaskPushNotificationConfig`), or when the remote agent rejects push notifications (`Push notification not supported`). |
| `-32004` | Streaming unavailable for `SendStreamingMessage` or `SubscribeToTask`, `ListTasks`, or the remote agent does not support the requested operation. |
| `-32005` | The remote agent does not support the requested content type. |
| `-32006` | The remote agent returned an invalid response or malformed stream (`Invalid agent response` or `Invalid upstream stream`). |
| `-32007` | Extended agent card is not configured, including `GetExtendedAgentCard` (`Extended card not configured`). |
| `-32008` | The remote agent requires extension support. |
| `-32009` | OLP or the remote agent rejected the requested protocol version. OLP reports this as a JSON-RPC error with HTTP 200. |
| `-32600` | Invalid JSON-RPC envelope, missing or invalid request ID, or request body over 1 MiB. |
| `-32601` | Unknown method. |
| `-32602` | Invalid method parameters, including disallowed `referenceTasks` or `tenant` (`Invalid parameters`). |
| `-32603` | Internal, upstream transport, credential (`Agent credential unavailable`), revocation (`Authorization revoked`), or stream failure, including unrecognized `CancelTask` errors (`Internal error`). |
| `-32700` | Invalid JSON. |

A background `TaskMonitor` scans active tasks every 5 seconds (up to 16 workers) to remotely cancel expired or deauthorized tasks (transitioning unconfirmed cancels to `outcome_unknown`). Operators inspect and control tasks through `GET /api/v1/a2a-tasks`, `GET /api/v1/a2a-tasks/{task_id}`, `GET /api/v1/a2a-tasks/{task_id}/remote`, and `POST /api/v1/a2a-tasks/{task_id}/cancel` (`configure` + project change authority). Cancel answers `409 a2a_task_not_cancelable` when the remote agent can no longer cancel the task (OLP still stores the state the agent reports) and `502 agent_unavailable` when the agent cannot be reached or answers unusably.

## Agent delegation and pausing

An approved workload identity (`agent_principal: true` with exact `/sub` and `/client_id`, `/azp`, or `/appid` match) mints a short-lived delegated bearer token (`olpd_`) via `POST /v1/delegations`, sending its workload JWT in `Authorization: Bearer` paired with either a same-project `delegate`-scoped API key in `X-OLP-Delegating-Key` or a one-use member consent code (`olpc_`) in `X-OLP-Delegation-Consent` (created via `POST /api/v1/delegation-consents` from a browser session after recent `agent_delegation` proof for the selected key; inspect options via `GET /api/v1/delegation-options`).

Delegation specifies 1 to 3 `scopes` (`inference`, `tools`, `agents`), matching non-empty allowlists (up to 100 entries each), and `ttl_seconds` (default 300s, max 900s, clamped to both principals' expiry). Callers present `olpd_` as Bearer auth alongside the current agent workload JWT in `X-OLP-Agent-Identity`. Each token authorizes one inference request, one JSON tool call, one MCP session, or one A2A send, cannot delegate again, and tracks combined pair spend under the reserved `delegation_pair` attribution budget (`GET /api/v1/agent-delegations`).

To temporarily halt a delegating key or workload agent without permanent revocation, use key pausing (`POST /api/v1/api-keys/{api_key_id}/pause`, `GET /api/v1/api-keys/{api_key_id}/pause-rollout`, and `POST /api/v1/api-keys/{api_key_id}/resume`; see [pausing an API key](access.md#pausing-an-api-key)). Pausing blocks new delegations, consents, calls, and `olpt_` callbacks once replicas install the pause generation while keeping already-admitted A2A tasks monitorable.

## Runs, spans, investigations, and pending agent spend

Every workflow and A2A send records `olp.agent_runs`, ordered `olp.agent_steps`, approvals, and correlated `olp.trace_spans`:

- Send [OTLP JSON or protobuf spans](../operate/observability.md#inbound-otlp-trace-ingestion) to `POST /v1/traces` with a project key that has `traces_write`. Set the span attribute `olp.run_id` to the run UUID. Correlation requires the same project, key and principal.
- Inspect runs and spans via `GET /api/v1/agent-runs`, `GET /api/v1/agent-runs/{run_id}`, and `GET /api/v1/agent-runs/{run_id}/spans`.
- Save and inspect structured content-free incident records (filters, up to 100 validated UUID evidence references across `run`, `step`, `approval`, `span`, `task`, `delegation`, and summary up to 4,096 bytes) via `GET`/`POST /api/v1/investigations` and `GET /api/v1/investigations/{investigation_id}`.

Before dispatching bounded agent or tool work, OLP reserves pending agent spend in `olp.execution_debits` (`api`, `model`, `tool`, `agent`) across every applicable budget owner on both `cost` and `charge` bases (`prepared` -> `ready` -> `dispatched` -> `settled`/`released`/`not_accepted`/`outcome_unknown`/`conflict`), inspected via `GET /api/v1/execution-debits`. Any `bound_violation: true` or `conflict` debit blocks further budgeted admissions for its owners until reconciled. The `execution_debits` worker runs every minute to expire unused prepared debits, sync open exposure to Valkey, recover orphaned MCP dispatches, and sweep 24-hour call bindings; a 5-second worker recovers orphaned workflow model debits.

## Console routes

| Console route | Navigation path | Backing API |
| --- | --- | --- |
| `/agents/toolsets`, `/agents/definitions`, `/agents/prompts` | **Agents & Code mode** -> **Agents and tools** | `/api/v1/toolsets*`, `/api/v1/agents*`, `/api/v1/prompts*` |
| `/mcp-servers` | **Agents & Code mode** -> **MCP servers** | `/api/v1/mcp-servers*`, `/api/v1/mcp-executables*` |
| `/agents/grants` | **Agents & Code mode** -> **My connections** | `/api/v1/mcp-user-grants*`, `/api/v1/agents/{agent_id}/grant-enrollments` |
| `/activity/runs`, `/activity/tool-calls`, `/activity/tasks`, `/activity/delegations` | **Agents & Code mode** -> **Activity** | `/api/v1/agent-runs*`, `/api/v1/mcp-tool-calls*`, `/api/v1/a2a-tasks*`, `/api/v1/agent-delegations` |
| `/investigations` | **Agents & Code mode** -> **Investigations** | `/api/v1/investigations*` |
| `/budgets/exposure` | **Spend** -> **Budgets** -> **Pending agent spend** | `/api/v1/execution-debits` |
