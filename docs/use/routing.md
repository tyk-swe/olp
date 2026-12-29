# Provider lifecycle and routing

Published route names form OLP's public model API. A vendor identifies an upstream organization. A provider connection identifies one endpoint, account, region, or deployment and keeps the existing provider ID. Several connections can belong to the same vendor while using different credentials. A connector defines the wire protocol and authentication mechanism (`openai`, `openai_compatible`, `anthropic`, `gemini`, `azure_openai`, `azure_ai_search`, `vertex_ai`, `bedrock`, `sagemaker`, `watsonx`, or `plugin`). See [providers and profiles](providers.md) for profile contracts and cloud-specific setup.

## Connect and qualify models

In **Providers**, choose **Add provider**. Setup has two steps.

1. **Connect**. Select a vendor, review the connection settings and enter your credentials. For non-grant providers in `/providers/new`, choose **Test connection** to run a stateless pre-save probe (`POST /api/v1/providers/probe`) and verify credentials and upstream reachability before creating a draft. Choose **Connect & discover models**. If the provider requires a model ID, enter the exact upstream ID and choose **Save & continue**.
2. **Select models & activate**. Select the models to enable or enter upstream model IDs manually. Choose **Activate provider**, or publish routes immediately:
   - **Single model**: select one model, review the suggested slug and choose **Activate & publish**. This uses the provider's project, the model's declared operations, two attempts, a 60-second target timeout and a 120-second overall deadline. A conflict leaves the provider active and the existing route untouched.
   - **Multiple models**: selecting two or more models opens bulk route publishing. Choose a **Slug format** (`Model ID` or `Provider prefix`), edit per-model slugs as needed, choose **If slug exists** (`Skip existing slugs` or `Fail entire batch`), and choose **Activate & publish N routes** to publish them atomically in one runtime generation.

In **Models** (`/models`), choose **Edit capabilities** to change which operations, client surfaces and modes the model supports. The editor lists options for the provider kind. The server checks the selected profile on save and retains certification for unchanged capabilities. Changes to an active provider with no other pending edits apply immediately. Otherwise, review and activate the draft.

On **Models** (`/models`), managers with provider configuration access can select any model row to open the bulk action bar with **Clear selection**, **Enable selected**, **Disable selected**, and **Publish routes**. **Enable selected** and **Disable selected** update models in chunks of up to 64 models per provider through `PATCH /api/v1/providers/{provider_id}/models`. Non-managers with publish access can select only publish-eligible rows (enabled, available models with at least one declared capability) to open the bulk action bar with **Clear selection** and **Publish routes**. Choose **Publish routes** to open the bulk publish drawer, pick a **Slug format** (`Model ID` or `Provider prefix`), edit per-model slugs, choose **If slug exists** (`Skip existing slugs` or `Fail entire batch`), and submit them atomically through `POST /api/v1/routes/batch`.

For custom routing, choose **Create route** beside an enabled, available model. Set the public model slug and select the same project if the provider belongs to one. Add any other targets and review the operations they share. Use **Strict** for native calls or **Transformed** for translation, redaction or non-strict profiles. Choose **Save & publish** to publish the route in one step.

### Find route targets

In the route editor, **Find provider models** searches enabled models one page
at a time. Existing targets stay selected as you search. If a saved target
shows **(unavailable)**, check that the model is still enabled and visible
to your project before replacing it.

For automation, page through `GET /api/v1/provider-models` with `enabled=true`,
`search`, `limit` and `cursor`. To resolve saved targets independently of the
search, send `model_ids` with up to 64 comma-separated model UUIDs and
`limit=64`. Project visibility applies to both queries. Each item includes
`reference_price` (`ModelReferencePrice` with `currency`, `operation`,
`input_per_million`, `output_per_million`, and `cached_input_per_million`, or
`null`). It is populated from the embedded catalog, prefers `generation` token
rates, falls back to the first token-priced operation, and returns `null` when
the model is unlisted or has no token rates.

### Reviewed vendor contracts

`GET /api/v1/provider-vendors` lists the reviewed vendor contracts in [`internal/domain/vendors/catalog.go`](../../internal/domain/vendors/catalog.go), defining each vendor's documented operations, generation dialects, refused parameters, and renamed fields. A vendor that documents only Chat Completions receives Chat Completions (including lossless translation of supported Responses requests). On transformed routes, OLP omits [explicit client defaults](compatibility.md#explicit-client-defaults) that the vendor cannot accept. Other unsupported controls fail before selection. OLP rewrites renamed fields automatically (for example `max_completion_tokens` -> `max_tokens` where required, `seed` -> `random_seed` on Mistral, `dimensions` -> `output_dimension` on Voyage; setting both names to non-null values fails).

The catalog's `ErrorFormat` tells the connector how to interpret provider
rejections. The default is OpenAI. The exceptions are `aws_smithy`
(`amazon-bedrock`, `amazon-sagemaker`), `cohere` (`cohere`, `cohere-native-v2`),
`mistral` (`mistral`) and `voyage` (`voyage`). A caller receives the
[error envelope for its own surface](compatibility.md#unary-timeouts-and-conflicts).

## Provider lifecycle

Provider creation, activation, disabling, restoration and deletion accept an optional `Idempotency-Key` for replay. Draft edits with `PATCH /api/v1/providers/{provider_id}` do not store a replay. Send the observed ETag in `If-Match` to reject stale changes.

Delete an unused draft or disabled provider with `DELETE /api/v1/providers/{provider_id}`. Active routes, unpublished drafts and retained dependencies can block deletion with `409 provider_in_use`. Historical route draft snapshots alone do not block deletion.

Before saving a provider draft, you can validate a configuration statelessly with `POST /api/v1/providers/probe` (`probe_provider_draft`). The request (`ProbeProviderDraftRequest`, 1 MiB body cap) accepts `configuration`, an optional `credential` or `credential_reference`, an optional `model` for connectors without discovery, and an optional `project_id`, and returns `DraftProbeResponse` (`succeeded`, `checked_at`, `probe_type`, `detail`, and nullable `discovered_models`). Resolving an external `credential_reference` requires installation-wide `settings` authority in addition to `configure` authority. Pre-save probing rejects grant providers with `422 grant_enrollment_required` (save the provider and complete grant enrollment first) and rejects stored network credential IDs (`configuration.options.network.credential_id`).

A provider starts as a draft with its configuration and a credential (unless auth mode is `none`, `adc`, `default_chain`, `azure_default`, or plugin `grant` via [grant enrollment](plugins.md#grant-enrollment)):

1. **Probe** (`POST /api/v1/providers/{provider_id}/probe`): tests reachability and lists models or probes a configured deployment (1 MiB body cap, sanitized status only).
2. **Discover** (`POST /api/v1/providers/{provider_id}/discovery`): imports up to 2,000 upstream or declared model identifiers (disabled by default with no capabilities).
3. **Review** the model with `PATCH /api/v1/providers/{provider_id}/models/{model_id}` and the provider’s current ETag in `If-Match`. Send `{"enabled":true}` to keep existing capabilities or declare the connector defaults if the model has none. A seed model gets the same defaults. An explicit `capabilities` array replaces the set with up to 64 operation, surface and mode combinations. To enable or disable multiple models atomically in one transaction, send `PATCH /api/v1/providers/{provider_id}/models` (`set_provider_models`) with `If-Match`, 1 to 64 model UUIDs in `model_ids`, and a required `enabled` boolean; enabling models without capabilities assigns the connector defaults. Declared generation capabilities on `openai`, `anthropic` and `gemini` include tool calls. Verify that your upstream supports them before using gateway tool execution.
4. **Activate** the provider with `POST /api/v1/providers/{provider_id}/activate`, the latest provider ETag in `If-Match` and a new `Idempotency-Key`. Activation checks the configuration and publishes an immutable revision with at least one enabled model. Each enabled model needs at least one capability.

Draft edits never affect serving traffic. Changes to the configuration can invalidate credential slot validation. Revisions can be listed, compared, and restored as new drafts (restoring copies models and evidence, never historical credentials). Disabling (`POST /api/v1/providers/{provider_id}/disable`) publishes a generation where the provider is unselectable while active streams finish.

## Private endpoints, headers, and model facts

OpenAI, OpenAI-compatible, Anthropic, Gemini, Bedrock (including VPC endpoints), SageMaker (including VPC endpoints), and watsonx accept custom endpoints. Azure OpenAI and Azure AI Search require their explicit origin, while Vertex AI uses Google's derived regional endpoint. On `openai`, `openai_compatible`, `anthropic`, and `gemini`, `auth_mode: none` supports explicitly unauthenticated endpoints and `auth_mode: headers` supports up to 16 encrypted custom headers declared in `options.credential_headers` (matching keys of the write-only JSON `credential` string; reserved transport, framing, and OLP headers are refused). When strict egress is enabled, private addresses and plain HTTP require the [provider egress allowlists](../operate/configuration.md#provider-egress-policy).

`options.models` maps upstream model identifiers to operator model facts:

```json
{
  "models": {
    "account/model": {
      "canonical_model": "organization/model",
      "context_length": 131072,
      "max_output_tokens": 8192,
      "supported_parameters": ["temperature", "max_output_tokens", "tools"],
      "input_modalities": ["text"],
      "output_modalities": ["text"],
      "region": "eu-west",
      "quantization": "bf16",
      "data_collection": false,
      "zero_data_retention": true,
      "source": "Operator-reviewed account agreement",
      "observed_at": "2026-09-09T00:00:00Z"
    }
  }
}
```

Unspecified facts stay unknown, and privacy declarations require `source` and `observed_at`. The [published catalog](console.md#model-catalog) intersects `supported_parameters` across targets with declared operations. An explicit `[]` means no parameters are common. Missing declarations make the result unknown. `deployment` overrides the wire model for native HTTP connectors and selects the Azure deployment path.

## Credential pools and limits

Manage credential versions under `/api/v1/providers/{provider_id}/credentials` and up to 64 slots (including the required default slot) under `/api/v1/providers/{provider_id}/credential-slots` (optional `If-Match` and `Idempotency-Key`). Slots carry enabled, priority, and weight settings plus optional model, route, and API-key allowlists. Lower priority followed by weighted rendezvous selects among eligible slots, and you can validate each slot against the enabled models it allows. Rotation stages a new credential version while active traffic keeps using the old version until reactivation.

`options.commitment` declares provisioned capacity (`{"amount": "<decimal>", "period": "hour"|"day"|"month"}`) settled at zero marginal cost and allocated by list-cost weight (see [Pricing](../operate/pricing.md#commitments)).

Connection `options.limits` and per-slot RPM, TPM, `input_tokens_per_minute`, `output_tokens_per_minute`, and concurrency quotas all enforce fail-closed in Valkey over UTC minute windows, surviving credential rotation. Below `saturation_percent` (1 to 100), any priority class may borrow idle concurrency; above it, `priority_shares` (summing to 100 across `critical`, `high`, `normal`, `low`) preserve headroom across replicas:

```json
{"max_concurrency":40,"priority_shares":{"critical":50,"high":25,"normal":20,"low":5},"saturation_percent":60}
```

For split input and output limits, the gateway reserves estimated input and the reply bound (the request limit, provider default or 4,096 tokens per candidate). Settlement uses observed tokens and excludes prompt-cache reads from input. Unused reservations can return within the minute. After dispatch, combined connection and slot `tokens_per_minute` counters never decrease.

Same-project connections can share an upstream ceiling through `options.shared_token_quotas`. Use the upstream model ID on each connection and the same group and ceiling on every member, for example `[{"model":"account/model","group":"upstream-a","tokens_per_minute":250000}]`. Admission reserves group, connection and slot together. The shared group can recover unused tokens when usage is known.

Daily and monthly supply caps use PostgreSQL facts, Valkey snapshots and holds. A connection or slot can be excluded because its budget is exhausted or because the balance is unavailable. Check [spend-budget reconciliation](../operate/operations.md#spend-budget-reconciliation) before changing the limit.

Optional `health_probe.interval_seconds` (60 to 86,400 seconds) enables accounted probes for `generation`, `embeddings` and `rerank` on transformed routes. Unhealthy targets rank last. See [gateway failure rules](../develop/gateway.md#request-path). Once a gateway or worker observes a revocation through [live authority](../develop/architecture.md#runtime-publication-and-authority), it rejects that credential even for historical pins. Media jobs report `media_job_credential_revoked`.

### Health policy and failover thresholds

Circuit-breaker and cooldown thresholds are configurable at the installation level through `health.*` settings (managed in **Settings -> General** or via `PUT /api/v1/settings/{key}`) and per provider connection through `options.health_policy` (`HealthPolicyOverride`):

| Installation setting | `options.health_policy` field | Default | Valid range | Unit | Behavior |
| --- | --- | --- | --- | --- | --- |
| `health.failure_threshold` | `failure_threshold` | `5` | `1` to `1000` | failures | Counted upstream failures within the sliding window required to open a provider circuit. |
| `health.failure_window_seconds` | `failure_window_seconds` | `30` | `1` to `3600` | seconds | Rolling window over which counted failures accumulate toward `failure_threshold`. |
| `health.circuit_open_seconds` | `circuit_open_seconds` | `30` | `1` to `3600` | seconds | Duration an opened circuit stays open before a half-open probe (and minimum open duration for active probes). |
| `health.rate_limit_cooldown_seconds` | `rate_limit_cooldown_seconds` | `10` | `1` to `3600` | seconds | Default slot cooldown when an upstream rate limit omits `Retry-After`. |
| `health.max_cooldown_seconds` | `max_cooldown_seconds` | `60` | `1` to `3600` | seconds | Upper cap applied to upstream `Retry-After` slot cooldown delays. |
| `health.credential_cooldown_seconds` | `credential_cooldown_seconds` | `60` | `1` to `3600` | seconds | Duration a rejected credential version cools down across the fleet. |

Updating any `health.*` key through `PUT /api/v1/settings/{key}` (or the console) publishes a new runtime generation automatically. On a provider connection, any omitted or `null` field in `options.health_policy` inherits the current installation default; an empty `options.health_policy` object (`{}` or all-`null` fields) normalizes to `null`. Validation checks each field's integer range independently and does not enforce cross-field ordering (for example, `rate_limit_cooldown_seconds <= max_cooldown_seconds` is not enforced). See [gateway failure rules](../develop/gateway.md#request-path) for which failures count toward circuit health and how half-open probes close or reopen circuits.

In the provider's **Settings** tab, expand **Billing, commitments & credential pool** and choose **Validate access** on the new slot. Validation alone leaves the slot in the draft. Choose **Save & apply** to publish the pending changes.

![Validated priority-one standby slot alongside the active default slot](../images/provider-credential-pool.png)

### Reset a provider circuit

After correcting the upstream failure, use **Reset circuit** on the provider's
**Health** card or send `POST /api/v1/provider-health/{provider_id}/reset-circuit`.
The caller needs `configure` and change authority for the provider's project.
Browser sessions also require `X-CSRF-Token`.

A successful request returns HTTP 200 `ProviderCircuitResetResponse` with
`provider_id` and `reset: true`. This clears the shared circuit and credential
cooldowns. Slot rate-limit cooldowns remain active. Gateways poll every two
seconds and preserve newer failures and active half-open probes. HTTP 503
`fleet_health_unavailable` means shared health state is unconfigured or
unavailable. Check [provider health](../operate/operations.md) before resuming traffic.

## Scoped routing policies

`GET`, `PUT`, and `DELETE /api/v1/routing-policies/{scope}/{id}` manage policies at `installation` (nil UUID, `settings` authority), `api-key` (`keys` authority), and `route-draft` (`configure` + project authority). `PUT` and `DELETE` accept optional `Idempotency-Key` and `If-Match` headers. Installation and key changes publish immediately; draft changes publish on activation. `DELETE` removes an override so reads return inherited defaults with a fresh ETag.

## Routes

The console and automation can create a published route with `POST /api/v1/routes` and replace an existing route with `PUT /api/v1/routes/{route_id}`, leaving independent route drafts untouched. Both accept an optional `Idempotency-Key`. Send the observed ETag in `If-Match` on replacement to reject stale changes.

A published slug is immutable. Use 1 to 256 ASCII characters, starting with a letter or digit. The remaining characters may include letters of either case, digits, `.`, `_`, `:`, `@`, `/` and `-`. A [wildcard route](#wildcard-routes) ends in `/*`. For model paths, avoid empty segments, trailing slashes, `.` segments and any `..` sequence.

To create and publish multiple routes atomically, send `POST /api/v1/routes/batch` (`create_routes_batch`). Calls require the `configure` scope and a browser `X-CSRF-Token` for session requests. The `Idempotency-Key` header is optional. The JSON body accepts `routes` (1 to 100 route definitions with unique slugs) and an optional `conflict_policy`:

- `fail` (default): refuses the entire batch with `409 route_exists` if any requested slug already exists.
- `skip_existing`: skips existing slugs (recording each under `skipped` with reason `route_exists`) and publishes the remaining valid routes.

The endpoint validates every route and project permission, promotes all valid routes in a single transaction, and emits at most one runtime generation (`null` when every requested slug is skipped). A successful call returns HTTP `201` with `created`, `skipped`, and `runtime_generation`.

### Wildcard routes

Publish a slug such as `team/*` to match concrete names such as `team/assistant` or `team/models/assistant`. Exact routes win first, then the longest matching wildcard prefix. The caller needs access to the winning route. The suffix must start with a letter or digit and follow the model path rules above.

For a dynamic target, set `provider_id` and omit `provider_model_id`. The default `provider_model` pattern is `*`, which sends the matched suffix upstream. A pattern such as `vendor/*` maps `team/assistant` to `vendor/assistant`. Set only one wildcard, at the end of the pattern.

The default `uncataloged_models` policy is `catalog_only`. Setting `uncataloged_models` to `allow_uncataloged` permits a wildcard target to use a model absent from the provider catalog. Cataloged models still need a matching operation, surface and mode. The separate `expose_upstream_models` catalog setting controls whether model lists also include matching cataloged names.

### Listing and filtering routes

`GET /api/v1/routes` (`list_routes`) supports server-side filters that execute in SQL alongside cursor pagination (`cursor`, `limit`) and the caller's project visibility rules.

| Parameter | Behavior |
| --- | --- |
| `q` | Up to 200 characters. Case-insensitive substring match against route `slug`. |
| `status` | Filters by route lifecycle status: `active` or `retired`. |
| `project_id` | Filters by project UUID, or `installation` for installation-wide routes. |

A route specifies [allowed operations](compatibility.md#surfaces-and-operations), an overall deadline (1 to 3,600,000 ms), an attempt budget (1 to 32,767 credential attempts), and 1 to 64 targets with priority, weight and timeout. Revisions and [configuration promotion](../operate/automation.md#configuration-promotion) also preserve fallbacks, selectors, retries, affinity, budgets, tags and shadow sample rates.

The following replacement body for `PUT /api/v1/routes/{route_id}` assumes the named destinations are already active in the same scope. Replace each model ID with the UUID of a published model. The explicit fidelity permits translation between the client and provider dialects.

```json
{
  "slug": "assistant",
  "fidelity": {"mode": "transformed"},
  "operations": ["generation"],
  "overall_timeout_ms": 60000,
  "max_attempts": 3,
  "targets": [
    {"provider_model_id": "<small-model-id>", "priority": 1, "weight": 100, "timeout_ms": 30000, "tags": ["small"]},
    {"provider_model_id": "<large-model-id>", "priority": 1, "weight": 100, "timeout_ms": 60000, "tags": ["large"]},
    {"provider_model_id": "<shadow-model-id>", "priority": 1, "weight": 100, "timeout_ms": 30000, "shadow": {"sample_rate": 0.05}}
  ],
  "fallbacks": [
    {"route": "assistant-long-context", "on": ["context_window"]},
    {"route": "assistant-backup", "on": ["exhausted", "content_filter"]}
  ],
  "selectors": [
    {"id": "short", "when": {"max_input_tokens": 2000, "tools": false}, "tags": ["small"]},
    {"id": "reasoning", "when": {"reasoning_effort": ["high"]}, "route": "assistant-reasoning"}
  ],
  "retry": {"upstream_server": {"max_retries": 2, "base_backoff_ms": 200, "max_backoff_ms": 2000, "respect_retry_after": true}},
  "affinity": {"source": "cache_key"},
  "budget": {"daily_cost_limit": "250"}
}
```

### Fallbacks

`fallbacks` lists up to four routes in order, triggered on `exhausted`, `context_window`, `content_filter` (typed upstream refusal, terminal within the route without health penalty), `rate_limit`, `guardrail_blocked`, or `budget` (supply cap). The caller still sees the named route in `model`, must be authorized for the fallback route, and shares the named route's overall deadline and attempt budget. Requests never fall back after stream commitment, ambiguous resource creation, or pinned/stateful calls. Publication refuses route graphs (fallbacks plus selector delegation) that cycle (`route_graph_cycle`), cross projects (`route_graph_project_mismatch`), exceed depth 3 (`route_graph_too_deep`), allow a strict route to delegate to a transformed route (`route_graph_fidelity_mismatch`), or reference an inactive route (`route_reference_unknown`).

A route can explicitly retry a blocked generation once and then try a backup
by including these fields in its behavior.

```json
{
  "retry": {
    "guardrail_blocked": {
      "max_retries": 1,
      "base_backoff_ms": 100,
      "max_backoff_ms": 500,
      "respect_retry_after": false
    }
  },
  "fallbacks": [{"route": "safe-backup", "on": ["guardrail_blocked"]}]
}
```

Recovery applies only when a guardrail positively blocks stateless generation
output before any response bytes reach the caller. Each retry uses the same
credential slot and consumes the shared attempt and time budgets. The backup
and every subsequent route or selector delegate must have the same effective
guardrail entries for this key, in the same order, with identical revisions,
actions and enforcement settings. The gateway checks the replacement output
again. A block alone never triggers `exhausted` or automatic target rotation.

Input blocks, failed-closed checks, pinned calls, retained writes, gateway
tool workflows and already committed streams remain terminal. Every provider
attempt can incur costs. Set `max_attempts` high enough to cover the initial
call, retries and any fallback.

A key’s `budget_fallbacks` can route around an exhausted [per-model cost limit](access.md#limits-by-model). For example, `"budget_fallbacks": {"vendor/model": ["assistant-backup", "team/assistant"]}` tries those destinations in order before the route’s own fallbacks. Use up to 100 upstream model identifiers, each with 1 to 4 distinct concrete route names in the key’s project. A concrete name can match a wildcard route. The gateway skips unauthorized destinations. A soft limit that allows the request to proceed does not trigger a fallback.

### Request selectors

`selectors` defines up to 16 rules (up to 8 tags per selector or target), first match wins, either narrowing to matching target `tags` or delegating to another authorized `route`. Predicates combine `operations`, `min_input_tokens`/`max_input_tokens`, `min_output_tokens`/`max_output_tokens`, `streaming`, `tools`, `structured_output`, `modalities`, `reasoning_effort`, `attribution`, `classifier`, and `plugin`.

An `attribution` predicate tests the labels resolved by project and API key policies. Every listed key must match one of its values. For example, `"attribution": {"team": ["search", "support"], "env": ["prod"]}` matches production requests from either team. A missing key fails the match. Specify up to 8 keys and 1 to 16 distinct values per key. Pin labels in policy when callers should have no control over their values.

- A `classifier` predicate (`{"route": "triage", "labels": ["complex"], "min_score": 0.7, "timeout_ms": 500}`, timeout max 30s) sends up to 32 KiB of the last user turn to another OLP classification or generation route as a child `classifier` request (failures or forbidden routes fall through).
- A `plugin` predicate (`{"digest": "<sha-256>"}`) invokes an approved confined plugin's `route_predicate` method ([route predicates](../develop/plugin-authoring.md#route-predicates), 250ms timeout, can only narrow candidates).
- `GET /api/v1/usage/selector-savings` compares each selector's attempts against the most expensive eligible target avoided.

### Retry policy, session affinity, shadow targets, and route spend caps

- **Retry policy**: `retry` configures per-class (`connect`, `timeout`, `rate_limit`, `upstream_server`, `guardrail_blocked`) same-slot retries (`max_retries` up to 10, `base_backoff_ms`/`max_backoff_ms` up to 60s with full jitter, `respect_retry_after`). Stops on circuit open, stream commit, or ambiguous creation; slot cools down only after retries exhaust.
- **Session affinity**: `affinity` hashes an attribution label (`{"source": "label", "label": "session"}`) or dialect cache key (`{"source": "cache_key"}`, e.g. `prompt_cache_key`) into the rendezvous seed to improve provider prompt-cache hit rates without gateway session state.
- **Shadow targets**: `{"shadow": {"sample_rate": 0.05}}` mirrors sampled stateless generation, embeddings and rerank requests after caller completion. Requests with reasoning history are excluded. Mirrors count toward the route and are dropped when `OLP_HTTP_MAX_IN_FLIGHT_SHADOW_REQUESTS` is full. Compare attempts via `GET /api/v1/usage/shadow-experiments`. Every route needs at least one serving target.
- **Route spend caps**: `budget` sets route-wide `daily_cost_limit` and `monthly_cost_limit`; exhaustion excludes the route (`route_budget_exhausted`), can trigger a `budget` fallback, or returns `503 supply_budget_exhausted`.

### Route fidelity

Set `fidelity` to `{"mode":"strict"}` or `{"mode":"transformed"}`. New generation routes default to transformed mode, which permits automatic translation when the request and target are compatible. Pass-through routes and routes without generation default to strict. Omission on a direct route or draft replacement preserves the saved mode. Explicit `null` or `{}` selects strict. Strict routes require a native operation contract and reject translation, redaction and non-strict profiles (`target_capability`).

Choose transformed mode for translation, redaction, non-strict profiles, basic Playground generation or Bedrock InvokeModel normalization. Strict interactions in Playground require a supported native or negotiated public client and an authorized inference key.

Retained resources keep their creation fidelity. Strict resources cannot be read or continued through transformed ingress. Transformed resources remain readable on strict ingress without starting new work. See [compatibility](compatibility.md#provider-retained-state-and-batches).

## Policies and caller preferences

Hard constraints intersect across installation, route-revision, API-key, and request scopes (`only`, `ignore`, `regions`, `quantizations`, `deny_data_collection`, `require_zero_data_retention`, `require_parameters`, `max_price`, `max_cost`). Selectors use `vendor:<catalog-id>` or `provider:<connection-uuid>`, and unknown facts never satisfy a required constraint. `max_cost` caps worst-case reserved attempt cost (committed providers bound at zero; excluding all non-shadow candidates returns `400 cost_limit_exceeded` before dispatch without fallback).

Ordinary inference surfaces accept `X-OLP-Routing` (never forwarded upstream) to narrow constraints, pick a strategy, or request an admission `priority` up to the key's `max_priority` (native Bedrock Invoke `/bedrock/model/{route}/invoke*` ignores `X-OLP-Routing`):

```http
X-OLP-Routing: {"only":["vendor:deepseek"],"strategy":"price","max_price":{"input_per_million":"0.50","output_per_million":"2.00"},"max_cost":"0.25"}
```

| Strategy | Ordering within a priority and preferred-order tier |
| --- | --- |
| `weighted` | Deterministic weighted rendezvous (default) |
| `price` | Exact decimal rates (input+output per million for generation, input for embeddings, unit rate otherwise) |
| `latency` | Median time to first meaningful output (streams) or total attempt latency (unary), 5-minute window >= 20 samples |
| `throughput` | Median output tokens/second after first meaningful output, excluding reasoning tokens |
| `capacity` | Smallest remaining request/token/concurrency headroom fraction across connection and slot in Valkey |
| `bounded_cost` | Exact-decimal worst-case request cost bound for generation when >= 2 candidates in tier have bounds (ties and unknown bounds fall back to weighted) |

Prices resolve connection -> vendor -> kind scope (latest effective revision). Targets marked unhealthy by a shared circuit or active health probe rank last rather than disappearing.

## Explain and observe

Use a published route to preview eligible attempts. Supply a request naming the route to inspect the prepared call and context window.

![Streaming preview for two eligible targets without a native request](../images/provider-routing-preview.png)

The Playground streaming check and published route simulation use the execution planner without contacting providers or storing content. They follow matching selectors and any fallbacks triggered before dispatch, such as when the request exceeds a model's context window. The named route's attempt budget applies throughout. Supply `classifier_labels` to simulate classifier results. Decisions show exclusions, slot order, prices, context headroom, input breakdown, the minimum and maximum `estimated_cost`, and the effective `max_cost`.

Each decision includes a `preview` object. Its `published_sequence` identifies the committed release being simulated. The `local_installed_sequence` belongs to the process answering the preview and can be null. If the numbers differ, check release installation before relying on the preview. Individual gateway replicas may still be on other releases. `live_eligibility_checked` is false because the simulation cannot verify an individual gateway’s current authority or external secret availability.

![Routing preview with the published release number](../images/routing-release.png)

Set `estimated_input_tokens` to compare every target against a fixed count. This omits the input breakdown and estimate provenance, but preserves the request's output bound unless you also set `max_output_tokens`. For Chat with `n` greater than one, the reservation includes all completions.

[`POST /api/v1/routing/simulate`](../operate/automation.md#published-route-lifecycle) returns one flat list of decisions in the order the planner visited the routes. Look for a numbered `attempt` to tell whether a target can serve the request. A shadow can be eligible to receive a copy and still have a null `attempt`.

Request history records immutable connection, slot, credential, revision, policy, and price references plus retry, fallback, leg, selector, and timing metadata without prompts, outputs, or secrets.
