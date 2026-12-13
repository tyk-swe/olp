# Provider lifecycle and routing

Published route names form OLP's public model API. A vendor identifies an upstream organization. A provider connection identifies one endpoint, account, region, or deployment and keeps the existing provider ID. Several connections can belong to the same vendor while using different credentials. A connector defines the wire protocol and authentication mechanism (`openai`, `openai_compatible`, `anthropic`, `gemini`, `azure_openai`, `azure_ai_search`, `vertex_ai`, `bedrock`, `sagemaker`, `watsonx`, or `plugin`). See [providers and profiles](providers.md) for profile contracts and cloud-specific setup.

## Connect and qualify models

1. Choose **Add provider** under Providers and select a vendor. Review the connector, API profile, endpoint, authentication, and optional seed model. Vendor identity remains in `configuration.options.vendor_id` when an endpoint is customized.
2. Test the connection, discover models or enter exact upstream identifiers, and select the models to enable. A vendor without an OpenAI-shaped model list (such as Cohere, Voyage, Together, or an account-scoped platform) uses an explicit model for its connection probe.
3. Use **Validate models in bulk**. Capability probes within a model certification run sequentially, bounded to at most four concurrent outbound probe requests. The completed-draft probe also checks every enabled model assigned to the default credential, including after rotation.
4. Review the completed draft, test it, and activate. Discovery and model changes stay drafts until activation, and operator model facts survive discovery refreshes.
5. In **Compare models and create routes** under Models, select models and review route slugs. Choose `strict` (default) for native pass-through semantics or `transformed` when targets need cross-surface translation, redaction, or non-strict profiles.

![Reviewed models grouped under one published route name](../images/provider-model-comparison.png)

### Reviewed vendor contracts

`GET /api/v1/provider-vendors` lists the reviewed vendor contracts in [`internal/domain/vendors/catalog.go`](../../internal/domain/vendors/catalog.go), defining each vendor's documented operations, generation dialects, refused parameters, and renamed fields. A vendor that documents only Chat Completions receives Chat Completions (including lossless translation of supported Responses requests). Fields documented as unsupported or ignored are refused before selection rather than silently dropped, and renamed fields are rewritten automatically (for example `max_completion_tokens` -> `max_tokens` where required, `seed` -> `random_seed` on Mistral, `dimensions` -> `output_dimension` on Voyage; setting both names refuses).

## Provider lifecycle

An unused draft can be deleted with `DELETE /api/v1/providers/{provider_id}` (`If-Match` + `Idempotency-Key`); published revisions, route draft references, scoped price history, notification evidence, and retained resource dependencies return `409 provider_in_use` (use disable for published providers).

A provider starts as a draft with its configuration and a credential (unless auth mode is `none`, `adc`, `default_chain`, `azure_default`, or plugin `grant` via [grant enrollment](plugins.md#grant-enrollment)):

1. **Probe** (`POST /api/v1/providers/{provider_id}/probe`): tests reachability and lists models or probes a configured deployment (1 MiB body cap, sanitized status only).
2. **Discover** (`POST /api/v1/providers/{provider_id}/discovery`): imports up to 2,000 upstream or declared model identifiers (disabled by default with no capabilities).
3. **Review** (`PATCH /api/v1/providers/{provider_id}/models/{model_id}`): records *declared* `(operation, surface, mode)` tuples (up to 64 per model).
4. **Certify** (`POST /api/v1/providers/{provider_id}/models/{model_id}/certify`): proves each declared tuple sequentially (15s per-probe budget, max 4 concurrent probes, overall deadline `(len(Vocabulary) + 1) * 15s`, currently 14m45s). Only certified tuples of enabled models publish to runtime.
5. **Activate** (`POST /api/v1/providers/{provider_id}/activate`): validates configuration, requires current validation for each selectable credential slot and at least one enabled certified model, writes an immutable revision, and publishes a new runtime generation.

Draft edits never affect serving traffic. Changing transport or semantic details (kind, profile, auth mode, endpoint, cloud addressing, credential headers, operation defaults, bindings, model facts, or vendor) invalidates certification and slot validation. Renaming and credential rotation preserve model certification (rotation still requires fresh slot validation). Revisions can be listed, compared, and restored as new drafts (restoring copies models and evidence, never historical credentials). Disabling (`POST /api/v1/providers/{provider_id}/disable`) publishes a generation where the provider is unselectable while active streams finish.

## Private endpoints, headers, and model facts

OpenAI, OpenAI-compatible, Anthropic, Gemini, Bedrock (including VPC endpoints), SageMaker (including VPC endpoints), and watsonx accept custom endpoints. Azure OpenAI and Azure AI Search require their explicit origin, while Vertex AI uses Google's derived regional endpoint. On `openai`, `openai_compatible`, `anthropic`, and `gemini`, `auth_mode: none` supports explicitly unauthenticated endpoints and `auth_mode: headers` supports up to 16 encrypted custom headers declared in `options.credential_headers` (matching keys of the write-only JSON `credential` string; reserved transport, framing, and OLP headers are refused). Private addresses and plain HTTP require the [provider egress allowlists](../operate/configuration.md#provider-egress-policy).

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

Unspecified facts stay unknown, and privacy declarations require `source` and `observed_at`. `deployment` overrides the wire model for native HTTP connectors and selects the Azure deployment path.

## Credential pools and limits

Manage credential versions under `/api/v1/providers/{provider_id}/credentials` and up to 64 slots (including the required default slot) under `/api/v1/providers/{provider_id}/credential-slots` (`If-Match` + `Idempotency-Key`). Slots carry enabled, priority, and weight settings plus optional model, route, and API-key allowlists. Lower priority followed by weighted rendezvous selects among eligible slots, and every serving slot must validate its allowed enabled certified capabilities. Rotation stages a new credential version while active traffic keeps using the old version until reactivation.

`options.commitment` declares provisioned capacity (`{"amount": "<decimal>", "period": "hour"|"day"|"month"}`) settled at zero marginal cost and allocated by list-cost weight (see [Pricing](../operate/pricing.md#commitments)).

Connection `options.limits` and per-slot RPM, TPM, `input_tokens_per_minute`, `output_tokens_per_minute`, and concurrency quotas all enforce fail-closed in Valkey over UTC minute windows, surviving credential rotation. Below `saturation_percent` (1 to 100), any priority class may borrow idle concurrency; above it, `priority_shares` (summing to 100 across `critical`, `high`, `normal`, `low`) preserve headroom across replicas:

```json
{"max_concurrency":40,"priority_shares":{"critical":50,"high":25,"normal":20,"low":5},"saturation_percent":60}
```

For split input/output limits, pre-dispatch reservation holds estimated input plus the reply bound (request or default, else 4,096 per candidate) and settles to actual usage (excluding provider prompt-cache reads from input) so unused output returns within the minute, while combined `tokens_per_minute` never decreases. Same-project connections sharing an upstream ceiling can join `options.shared_token_quotas` (`[{"model":"gpt-6.2-sol","group":"upstream-a","tokens_per_minute":250000}]`), requiring identical ceilings across members and atomic group+connection+slot admission.

Connection and slot day/month supply caps use PostgreSQL facts, Valkey snapshots, and holds (skipping targets with `connection_budget_unavailable`/`exhausted` or `slot_budget_unavailable`/`exhausted`; see [spend-budget reconciliation](../operate/operations.md#spend-budget-reconciliation)). Optional `health_probe.interval_seconds` (60 to 86,400s) runs bounded accounted probes for `generation`, `embeddings`, and `rerank` on transformed routes, ranking unhealthy targets last rather than removing them (see [gateway failure rules](../develop/gateway.md#request-path)). Revoking a provider credential takes effect immediately across active releases and pinned media jobs (`media_job_credential_revoked`).

![Credential pool](../images/provider-credential-pool.png)

## Scoped routing policies

`GET`, `PUT`, and `DELETE /api/v1/routing-policies/{scope}/{id}` manage policies at `installation` (nil UUID, `settings` authority), `api-key` (`keys` authority), and `route-draft` (`configure` + project authority). `PUT` and `DELETE` require `Idempotency-Key` and observed `If-Match`. Installation and key changes publish immediately; draft changes publish on activation. `DELETE` removes an override so reads return inherited defaults with a fresh ETag.

## Routes

Automation can create a published route with `POST /api/v1/routes` (`Idempotency-Key`) and replace an existing route with `PUT /api/v1/routes/{route_id}` (`Idempotency-Key` and observed `If-Match`), leaving independent console drafts untouched. A slug is 1 to 100 bytes of lowercase ASCII letters, digits, `.`, `_`, and `-`, starting with a letter or digit.

A route specifies allowed operations (default `generation`; spanning `generation`, `token_count`, `embeddings`, `rerank`, `moderation`, `decision`, `ocr`, `search`, `classification`, `scoring`, image/audio/video media ops, `batch`, `realtime`, `bedrock_invoke`, `passthrough`, and retained resource ops), an overall deadline (1 to 3,600,000 ms), an attempt budget (1 to 32,767 credential attempts), and 1 to 64 certified targets with priority, weight, and timeout. Routes can also declare `fallbacks`, `selectors`, `retry`, `affinity`, `budget`, target `tags`, and `shadow` sample rates, all preserved in revisions and [configuration promotion](../operate/automation.md#configuration-promotion) (example `PUT /api/v1/routes/{route_id}` replacement payload):

```json
{
  "slug": "assistant",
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

`fallbacks` lists up to four routes in order, triggered on `exhausted`, `context_window`, `content_filter` (typed upstream refusal, terminal within the route without health penalty), `rate_limit`, or `budget` (supply cap). The caller still sees the named route in `model`, must be authorized for the fallback route, and shares the named route's overall deadline and attempt budget. Requests never fall back after stream commitment, ambiguous resource creation, or pinned/stateful calls. Publication refuses route graphs (fallbacks plus selector delegation) that cycle (`route_graph_cycle`), cross projects (`route_graph_project_mismatch`), exceed depth 3 (`route_graph_too_deep`), allow a strict route to delegate to a transformed route (`route_graph_fidelity_mismatch`), or reference an inactive route (`route_reference_unknown`).

### Request selectors

`selectors` defines up to 16 rules (up to 8 tags per selector or target), first match wins, either narrowing to matching target `tags` or delegating to another authorized `route`. Predicates combine `operations`, `min_input_tokens`/`max_input_tokens`, `min_output_tokens`/`max_output_tokens`, `streaming`, `tools`, `structured_output`, `modalities`, `reasoning_effort`, `classifier`, and `plugin` (attribution labels never affect selectors).

- A `classifier` predicate (`{"route": "triage", "labels": ["complex"], "min_score": 0.7, "timeout_ms": 500}`, timeout max 30s) sends up to 32 KiB of the last user turn to another OLP classification or generation route as a child `classifier` request (failures or forbidden routes fall through).
- A `plugin` predicate (`{"digest": "<sha-256>"}`) invokes an approved confined plugin's `route_predicate` method ([route predicates](../develop/plugin-authoring.md#route-predicates), 250ms timeout, can only narrow candidates).
- `GET /api/v1/usage/selector-savings` compares each selector's attempts against the most expensive eligible target avoided.

### Retry policy, session affinity, shadow targets, and route spend caps

- **Retry policy**: `retry` configures per-class (`connect`, `timeout`, `rate_limit`, `upstream_server`) same-slot retries (`max_retries` up to 10, `base_backoff_ms`/`max_backoff_ms` up to 60s with full jitter, `respect_retry_after`). Stops on circuit open, stream commit, or ambiguous creation; slot cools down only after retries exhaust.
- **Session affinity**: `affinity` hashes an attribution label (`{"source": "label", "label": "session"}`) or dialect cache key (`{"source": "cache_key"}`, e.g. `prompt_cache_key`) into the rendezvous seed to improve provider prompt-cache hit rates without gateway session state.
- **Shadow targets**: `{"shadow": {"sample_rate": 0.05}}` mirrors sampled stateless generation, embeddings, and rerank requests after caller completion inside `OLP_HTTP_MAX_IN_FLIGHT_SHADOW_REQUESTS` (dropping when full), accounted to the route and compared via `GET /api/v1/usage/shadow-experiments`. Every route needs at least one serving target.
- **Route spend caps**: `budget` sets route-wide `daily_cost_limit` and `monthly_cost_limit`; exhaustion excludes the route (`route_budget_exhausted`), can trigger a `budget` fallback, or returns `503 supply_budget_exhausted`.

### Route templates

Manage templates under `/api/v1/route-templates` to turn certified models into routes using `provider_selector` (`vendor:<id>` or `provider:<uuid>`), wildcard `model_filter`, `slug_pattern` (`{model}` and optional `{vendor}`), deadline, attempt budget, fidelity, policy, and `auto_publish`. Templates run automatically on provider activation and on demand via `POST /api/v1/route-templates/{template_id}/apply` (`Idempotency-Key` required; optional `If-Match` fences against a stale template revision), placing only certified models and recording skip reasons (`slug_taken`, `operations_not_certified`, `targets_full`).

### Route fidelity

`fidelity` is `{"mode":"strict"}` (default when omitted, never inherited) or `{"mode":"transformed"}`. Strict targets compile native operation contracts and refuse cross-surface translation, redaction, and non-strict profiles (`target_capability`). Use `transformed` for cross-surface translation, redaction, non-strict profiles, the console playground, and Bedrock InvokeModel normalization. Retained resources obey their creation fidelity (strict resources cannot be read or continued through transformed ingress; transformed resources remain readable on strict ingress without starting new work). See [compatibility](compatibility.md).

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

![Route preview](../images/provider-routing-preview.png)

The Playground streaming check and both simulation endpoints use the execution planner without contacting providers or storing content. They follow matching selectors and any fallbacks triggered before dispatch, such as when the request exceeds a model's context window. The named route's attempt budget applies throughout. Supply `classifier_labels` to simulate classifier results. Decisions show exclusions, slot order, prices, context headroom, input breakdown, the minimum and maximum `estimated_cost`, and the effective `max_cost`.

`POST /api/v1/routing/simulate` returns one flat list of decisions in the order the planner visited the routes. Look for a numbered `attempt` to tell whether a target can serve the request. A shadow can be eligible to receive a copy and still have a null `attempt`.

`POST /api/v1/route-drafts/{draft_id}/simulate` groups the same decisions by route. The named route's decisions appear in `targets`, and delegated or fallback routes appear in `legs`. The draft also shows selector outcomes, session affinity and standby fallbacks that would require a failed attempt.

### Check a draft against saved fixtures

On a saved route draft, **Check saved request fixtures** (or `POST /api/v1/route-drafts/{draft_id}/check-fixtures`) compares the draft against the currently active revision for up to 16 synthetic fixtures in a 256 KiB local JSON file (never stored, never uses production data or runs live inference):

```json
{
  "synthetic": true,
  "fixtures": [
    {
      "name": "Structured output",
      "operation": "generation",
      "surface": "openai",
      "mode": "unary",
      "seed": "regression-suite",
      "expect_eligible": true,
      "request": {
        "model": "replace-with-your-route-slug",
        "messages": [{"role": "user", "content": "Return a JSON object naming a green square."}],
        "response_format": {"type": "json_object"},
        "max_completion_tokens": 128
      }
    }
  ]
}
```

Run in CI with a read-scoped management token:

```sh
olp api check_route_draft_fixtures DRAFT_ID --body-file fixtures.json --output fixture-report.json &&
  jq -e '.passed' fixture-report.json
```

Request history records immutable connection, slot, credential, revision, policy, and price references plus retry, fallback, leg, selector, and timing metadata without prompts, outputs, or secrets.
