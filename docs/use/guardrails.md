# Guardrails

Guardrails inspect requests, responses, and tool content under project-owned policy. A guardrail definition supplies typed evaluator configuration, a timeout, and an `on_error` policy; an ordered guardrail policy pins immutable definition revisions and sets actions (`block`, `redact`, `mask`, `annotate`, or `monitor: true`). Definitions and policies move through drafts and explicit activation so draft edits never affect serving traffic.

In the console, **Guardrails** has tabs for definitions (**Checks**), policies (**Policies**), attachments (**Where they apply**) and **Analytics**. Choose **Test guardrails → Try a policy** (`/guardrails/policies?test=try`) to evaluate sample text in memory without storing it. External evaluators still receive the submitted text.

To start from a policy template, open **Policies → Use template** and select the project. Review the checks and actions in the draft before publishing and attaching the policy.

Use **Test guardrails** to compare up to eight active checks or policies on the same sample. With `playground` permission, send `POST /api/v1/guardrails/compare` with a `phase`, an array of `segments` and one to eight `targets`. Each target names either a `policy_revision_id` or a `guardrail_revision_id`. Only a standalone check accepts an `action`, which defaults to `block`. Inspect each target's result separately because one evaluation can fail while others succeed.

## Review guardrail outcomes

Open **Analytics** (`/guardrails/analytics`) to compare checks over the selected time range. The trigger rate counts distinct evaluated requests with at least one blocked, redacted, masked, annotated or monitored decision. A request with several matches counts once toward that rate. Decision counts and latency percentiles describe individual evaluations. A monitored match alone does not establish a false positive.

Use `GET /api/v1/usage/guardrails` for the summary and time series. The `/api/v1/usage/guardrails/breakdown` endpoint groups results by check, outcome, phase, action or category. Both read retained request evidence within the caller's project scope. In **Requests**, combine `guardrail_id` and `guardrail_outcome` to find requests where a single decision matches both filters.

## Preview before dispatch

Choose **Test guardrails → Preview serving order** (`/guardrails/policies?test=preview`) or use `GET /api/v1/guardrails/preview`. Select an active route, same-project API key, operation and surface to inspect the serving order and compatibility without running checks or dispatching inference. Scoped readers see a partial-visibility notice for policies outside their scope.

To rotate an evaluator credential, open **Checks** and expand **Credentials**
(`/guardrails/checks?credentials=1`). Select the project, enter the new name
and secret fields, then choose **Create credential**. Publish definition and policy revisions that
use it, then replace the relevant attachments. Existing revisions keep their
original credential references.

## Definitions, policies, and attachments

Create a definition with `POST /api/v1/guardrails` and activate it with `POST /api/v1/guardrails/{guardrail_id}/activate` sending `{"revision_id":"GUARDRAIL_REVISION_UUID"}`:

```json
{
  "name": "Private data",
  "project_id": "PROJECT_UUID",
  "type": "builtin.pii",
  "configuration": {"categories": ["pii.email", "pii.payment_card"]},
  "timeout_ms": 1000,
  "on_error": "fail_closed"
}
```

Create a policy with `POST /api/v1/guardrail-policies` pinning activated definition revisions, activate it with `POST /api/v1/guardrail-policies/{policy_id}/activate` sending `{"revision_id":"POLICY_REVISION_UUID"}`, then attach it with `POST /api/v1/guardrail-attachments` (optional `Idempotency-Key` for replay on writes and optional `If-Match` to reject stale edits, activation, attachment replacement and retirement):

```json
{
  "name": "Assistant safeguards",
  "project_id": "PROJECT_UUID",
  "entries": [{
    "guardrail_id": "GUARDRAIL_UUID",
    "revision_id": "GUARDRAIL_REVISION_UUID",
    "phase": "input",
    "action": "mask",
    "mandatory": true,
    "monitor": false
  }]
}
```

```json
{
  "scope": "project",
  "scope_id": "PROJECT_UUID",
  "policy_revision_id": "POLICY_REVISION_UUID",
  "order": 0
}
```

Attachments evaluate additively in `installation`, `organization`, `project`, `route`/`toolset`, then `api-key` order (breaking ties by `order` and ID); narrower scopes can never remove inherited entries. Attachment writes require the scope's authority (`settings` for installation, `manage_organization` for organization, `configure` for project/route/toolset, `keys` for api-key). Activating a policy leaves existing attachments pinned until atomically switched via `PUT /api/v1/guardrail-attachments/{attachment_id}`. All active definitions, policies, attachments, and plugin pins compile into the immutable runtime release.

The release can contain up to 10,000 definitions, 10,000 policies and
10,000 attachments. The 128-entry limit applies to a single effective chain.
When troubleshooting a publication failure, include inherited checks and
the longest applicable key policy chain for the project. Narrowing a key's
route grants does not remove its policy attachments.

## Execution, bounds, and failure policy

| Phase | Behavior |
| --- | --- |
| `input` | Inspects the prepared provider request before token estimation or dispatch; may transform (`redact`/`mask`). |
| `input_parallel` | Evaluates concurrently during provider call; refusal cancels upstream work and retains observed usage; cannot rewrite dispatched input. |
| `output` | Inspects a complete unary result after observing provider usage. Whole-message checks can also run at the end of a stream. |
| `output_stream` | Inspects decoded native text through a bounded holdback (`guardrails.stream_window_bytes`, default 64 KiB, max 1 MiB); buffers tool arguments until complete. |
| `output_async` | Evaluates successful unary or streamed output in the background. Requires `annotate` or `monitor: true`. |

Streaming rules inspect visible reasoning separately from answer text. For Chat, the gateway checks reasoning deltas even when a match spans several events. For Responses, it also checks the summaries repeated in completion events so a later snapshot cannot undo redaction. Opaque [reasoning state](compatibility.md#reasoning-across-turns) stays separate from readable text. If redaction would change signed thinking or a Bedrock event, the gateway refuses the stream to preserve the original signature or event encoding. Parallel input checks finish before the gateway sends a terminal Responses event, including `response.incomplete`.

Redaction and masking require `transformed` routes. Masking runs only in the synchronous `input` phase. The gateway restores placeholders from an in-memory map before output inspection.

Whole-message checks such as `builtin.schema` and external evaluators can run after streaming in either `output` or `output_stream`. A blocking check holds the terminal event while it inspects the accumulated content. A block replaces success with an in-band error. **Earlier chunks may already have reached the client.** For checks that must prevent any matching content from reaching the client, use unary output inspection or a bounded inline `output_stream` rule.

Background `output_async` checks cannot change the response. The gateway records evidence on a linked child request and drops excess evaluations if the worker pool is full. Use a synchronous phase for enforcement.

Streaming returns `422 guardrail_surface_unavailable` for whole-message redaction or an enforcing inline rule that exceeds the holdback window. Other incompatible combinations include opaque media, provider references with enforcing input rules, pre-tokenized completion prompts or embeddings, and `logprobs` or stored or background Responses with output rules or masking. By default a policy block returns `400 guardrail_blocked` before commitment or a native in-band error afterward. A [route retry or fallback policy](routing.md) can recover from a blocked stateless generation output before commitment. Recovery preserves the effective guardrail entries for the key and checks each replacement response.

Shared limits: at most 128 effective entries, 2,048 text segments, 8 MiB of text, 4,096 findings, 256 KiB of evidence, 1 MiB external HTTP response body, 4,096-byte UTF-8 verdict redaction replacement text (configured top-level `replacement` strings on `builtin.pii`, `builtin.secrets`, and `builtin.keywords` are capped at 512 bytes; per-rule `replacement` strings in `builtin.regex` `rules` and custom `patterns` are capped at 128 runes), and timeouts from 1 to 300,000 ms (capped by remaining route deadline). `on_error` (`fail_open` or `fail_closed`) governs timeouts, service errors, and invalid verdicts for enforcing actions (`block`, `redact`, and `mask`); `annotate` and `monitor` entries never block responses on evaluator errors and record `failed_open`. When an enforcing rule cannot inspect the surface, OLP returns 422 even with `fail_open`. Unavailable monitoring and annotation checks record `failed_open`, while unavailable `output_async` checks record `skipped`. Each external definition revision has an independent circuit breaker (5 consecutive failures open for 30s, then 1 probe).

## Built-in evaluators

| Type | Configuration |
| --- | --- |
| `builtin.regex` | Up to 64 bounded RE2 `rules` (16 KiB patterns total) with `id`, `pattern`, and optional literal `replacement` (up to 128 runes). |
| `builtin.pii` | Optional `categories` (`pii.email`, `pii.phone`, `pii.payment_card` [Luhn], `pii.iban` [mod-97], `pii.us_ssn`, `pii.ip_address`, `pii.custom`), `patterns` (per-rule `replacement` up to 128 runes), and top-level `replacement` (up to 512 bytes). |
| `builtin.secrets` | Optional `categories` (`secret.private_key`, `secret.jwt`, `secret.aws_access_key`, `secret.google_cloud`, `secret.azure`, `secret.github`, `secret.gitlab`, `secret.slack`, `secret.stripe`, `secret.openai`, `secret.anthropic`), `patterns` (per-rule `replacement` up to 128 runes), and top-level `replacement` (up to 512 bytes). |
| `builtin.keywords` | `words`, optional `substrings`, and `replacement` (up to 512 bytes) using Unicode case folding. |
| `builtin.schema` | JSON Schema validation with remote-reference loading disabled. |
| `builtin.code_execution` | Optional `blocked_languages`, `confidence_threshold` (default 0.5), and `detect_execution_intent` (default true). |
| `builtin.tool_permission` | Ordered full-match RE2 `rules` (`id`, `tool_name`/`tool_type`, `decision`, `allowed_param_patterns`; `default_action` defaults to deny) on captured function tools. |
| `builtin.tools` | `allow`, `deny` (wins over allow), `privileged`, and `untrusted` glob lists plus per-tool `schemas`. |

Only `builtin.regex`, `builtin.pii`, `builtin.secrets`, and `builtin.keywords` are eligible for [payload capture redaction](../operate/observability.md#payload-capture).

## External and model integrations

External evaluators require an explicit `endpoint`, `credential_ref` (sealed via `POST /api/v1/guardrail-credentials`, supporting `api_key`, `signing_key`, OAuth `client_id`/`client_secret`, or AWS static keys; unused credentials delete via `DELETE` while retained revisions return `409 guardrail_credential_in_use`), optional `network` options (proxy/mTLS), and explicit audited `content_egress: true`. Endpoints follow provider egress policy with no embedded credentials, query strings, or fragments.

### Model, semantic, workflow, and plugin evaluators

Model-backed evaluators use an authorized OLP route under the caller's pinned release, identity, deadlines, and budgets (recorded as child requests, skipping recursive model/semantic/`typesafe` guardrails):

| Type | Configuration and behavior |
| --- | --- |
| `model`, `decision_model` | `route` (generation, classification, or moderation) and `rule: {pointer, equals, category, prompt?}` checking JSON Pointer equality on the evaluator response. |
| `semantic_guard` | Embedding `route` and `semantic: {category, similarity_threshold, utterances}` (1 to 64 utterances, 64 KiB total, 128 segments, 4,096 dims, threshold in `(0, 1]`). Batches segments and utterances together for cosine similarity (`block`/`annotate`). |
| `typesafe` | System One `decision` `route`. Active on `input` with `monitor: false` in gateway agent workflows; batches up to 256 complete prior tool exchanges (retaining the latest and skipping recovered exchanges) and prunes exchanges scoring below 0.2. |
| `plugin` | `plugin_id` and SHA-256 `plugin_version` for an approved confined WASM module declaring `capabilities.guardrail: true` (no HTTP capability, diagnostics suppressed). |

### Established cloud and webhook adapters

These adapters use top-level `configuration` fields and append their operation path to the configured base URL (except `webhook`, which uses the exact URL):

| Type | Appended operation | Authentication | Configuration and behavior |
| --- | --- | --- | --- |
| `webhook` | Exact `endpoint` | `X-OLP-Signature: t=<unix>,v1=<hex HMAC-SHA256>` over `<unix>.<exact-body>` (`signing_key` >= 32 bytes) | Sends `{guardrail, phase, request_id, route, segments}`, receives `{action, categories, redactions}`. |
| `bedrock` | `/guardrail/{guardrail}/version/{version}/apply` | AWS SigV4 | Required `region`, `guardrail`, `version`. Supports replacement output on `GUARDRAIL_INTERVENED`. |
| `azure.prompt_shields` | `/contentsafety/text:shieldPrompt?api-version=2024-09-01` | `Ocp-Apim-Subscription-Key` | Detects attacks in user text or captured tool results. |
| `azure.content_safety` | `/contentsafety/text:analyze?api-version=2024-09-01` | `Ocp-Apim-Subscription-Key` | `threshold` in `[0,7]`; flags categories above threshold. |
| `model_armor` | `/v1/{template}:sanitizeUserPrompt` or `:sanitizeModelResponse` | Bearer | Required `projects/.../locations/.../templates/...` in `template`. |
| `lakera` | `/v2/guard` | Bearer | Lakera v2 boolean `flagged` verdict (`lakera_v1` targets v1 below). |
| `presidio` | `/analyze`, plus optional `anonymizer_endpoint` `/anonymize` | Bearer | Optional `language` (default `en`); local `[REDACTED]` replacement or remote `/anonymize`. |

### Native HTTP vendor adapters

For the named adapters below, `endpoint` is the complete operation URL including path (except `onyx`, which takes a base URL), credentials use `{"api_key":"SECRET"}` unless noted, and adapter options belong in `configuration.parameters` (**bold** keys are required; for `hiddenlayer`, `auth_endpoint` is a top-level `configuration.auth_endpoint` field alongside `parameters`). Unless noted, adapters accept all five phases.

| Type | Native operation path | Auth | Parameters | Verdict / replacement |
| --- | --- | --- | --- | --- |
| `aporia` | `/validate` | `X-APORIA-API-KEY` | None | `block` / `passthrough` |
| `dynamoai` | `/v1/moderation/analyze/` | Bearer | `model_id`, `policy_ids` | `BLOCK` / `WARN` / `NONE` |
| `guardrails_ai` | `/guards/{name}/validate` | Bearer | None | `validationPassed`, `validatedOutput` replacement |
| `lakera_v1` | `/v1/prompt_injection` | Bearer | `category_thresholds` | Flag/score (input phases only) |
| `hiddenlayer` | `/detection/v1/interactions` | Bearer or `client_id`/`client_secret` via top-level `configuration.auth_endpoint` | `project_id`, `model` | `Allow` / `Block` / `Redact` |
| `aim`, `cato_networks` | `/fw/v1/analyze` | Bearer | None | Verdict + anonymized replacement |
| `pangea` | `/v1beta/guard` | Bearer | `input_recipe`, `output_recipe` | Verdict + transformed messages |
| `crowdstrike_aidr` | `/v1/guard_chat_completions` | Bearer | `model` | Guard result + transformed messages |
| `lasso` | `/gateway/v3/classify` or `/classifix` | `lasso-api-key` | `user_id`, `mask` | Finding; `mask: true` requires `/classifix` |
| `pillar` | `/api/v1/protect` | Bearer | `model`, `provider` | Verdict + anonymized replacement |
| `grayswan` | `/cygnal/monitor` | Bearer + `grayswan-api-key` | `violation_threshold`, `policy_id`, `reasoning_mode`, `categories` | Score >= threshold |
| `panw_prisma_airs` | `/v1/scan/sync/request` | `x-pan-token` | `profile_id`, `profile_name` | `allow` / `block` + masked replacement |
| `cisco_ai_defense` | `/api/v1/inspect/chat` | `X-Cisco-AI-Defense-API-Key` | `integration_*`, `enabled_rules` | Verdict + sanitized replacement |
| `noma` | `/ai-dr/v2/prompt/scan` | Bearer | `application_id` | Finding + optional anonymized text |
| `noma_v2`, `generic_guardrail_api` | `/litellm/guardrail` or `/beta/litellm_basic_guardrail_api` | Bearer / `x-api-key` | `application_id`, `gateway_name` (noma_v2) | `NONE` / `BLOCKED` / `GUARDRAIL_INTERVENED` + replacement |
| `zscaler_ai_guard` | `/v1/detection/execute-policy` | Bearer | `policy_id` | `ALLOW` / `DETECT` / `BLOCK` |
| `javelin` | `/v1/guardrail/{name}/apply` | `x-javelin-apikey` | `application`, `config` | `request_reject` (input phases only) |
| `enkryptai` | `/guardrails/policy/detect` | `apikey` | `policy_name` | Flags/toxicity |
| `ibm_guardrails` | `/api/v1/text/contents` or `/api/v2/text/detection/content` | Bearer (+ `detector-id`) | **`detector_id`**, `orchestrator`, `detector_params`, `score_threshold` | Typed detections |
| `onyx` | Base URL + `/guard/evaluate/v1/{credential}/litellm` | Credential in path | None | `allowed: false` |
| `promptguard` | `/api/v1/guard` | `X-API-Key` | None | `allow` / `block` / `redact` |
| `xecguard` | `/xecguard/v1/scan` | Bearer | `model`, `policy_names` | `SAFE` / `UNSAFE` |
| `prompt_security` | `/api/protect` | `APP-ID` | `user`, `system_prompt` | Verdict + `modify` replacement |
| `qualifire` | `/api/evaluation/evaluate` or `/invoke` | `X-Qualifire-API-Key` | **`evaluation_id`** or check/assertion | Any flagged check |
| `ovalix` | `/tracking/custom_application/checkpoint` | Bearer | **`application_id`, `checkpoint_id`, `actor`** | `allow` / `block` / `anonymize` |
| `microsoft_purview` | `/users/{user-id}/dataSecurityAndGovernance/processContent` | Preissued Graph Bearer | **`application_id`, `application_name`** | `restrictionAction: block` |
| `akto` | `/api/http-proxy` | Raw `Authorization` | **`account_id`, `vxlan_id`** | `data.guardrailsResult.Allowed` |
| `deepkeep`, `qostodian_nexus` | `/v3/openai/beta/litellm_basic_guardrail_api` or `/beta/...` | `X-API-Key` | **`firewall_id`** (`deepkeep`); `source`, `container`, `identity` (`qostodian_nexus`) | Basic Guardrail API verdict + replacement |
| `rubrik` | `/v1/before_prompt/openai/v1` or `/v1/after_completion/openai/v1` | Bearer | None | Empty JSON allows on input; refusal or changed text flags |
| `vigil_guard` | `/v1/guard/analyze` | Bearer | None | `ALLOWED` / `BLOCKED` / `SANITIZED` |
| `repelloai` | `/sdk/v1/analyze/prompt` or `/response` | `X-API-Key` | **`asset_id`** | `passed` / `flagged` / `blocked` |
| `singulr` | `/api/v1/ai-gateway/litellm-v2` | `X-Singulr-Gateway-Token` | `application_id`, `guardrail_id` | `should_block` |
| `headroom` | `/v1/compress` | Bearer | `model` | Input compression (synchronous `input` only; + request-local workflow recovery) |
| `compresr` | `/api/compress/question-specific/` | `X-API-Key` | **`query`**, `compression_model_name`, `target_compression_ratio`, `coarse`, `dynamic` | Input compression (synchronous `input` only; + request-local workflow recovery) |
| `straiker` | `/api/v1/detect/webhook` | Bearer + `X-Straiker-Webhook-Format: litellm` | `source` | `NONE` / `BLOCKED` / `GUARDRAIL_INTERVENED` + replacement |
| `alice` | `/v2/evaluate/litellm` | `af-api-key` | None | `ALLOW` / `DETECT` / `BLOCK` / `MASK` |
| `conduct` | `/mcp` | Bearer (+ `X-Workspace-Id`) | `workspace_id`, `model`, `provider` | `guard_check_prompt` (input phases only; 401/403/`identity_required` are policy findings) |
| `openai_moderation` | `/v1/moderations` | Bearer | `model` | Boolean `flagged` |

Inside gateway agent workflows, `headroom` and `compresr` keep pre-compression segments in request-local memory (never persisted), tag compressed segments with `[recovery id: <n>]`, and let the workflow recover original text on demand at zero cost.

## Batch files

The OpenAI surface scans `purpose=batch` JSONL uploads with `input` checks and batch output downloads with `output` checks. The default action for each phase is `block_batch` if any enforcing rule blocks, `redact_line` if an enforcing rule redacts or masks, and `monitor` otherwise.

Use `X-OLP-Batch-Guardrail-Action` to request the same or a stricter action. From least to most restrictive, the choices are `monitor`, `redact_line`, `drop_line` and `block_batch`. A weaker action returns HTTP 400 `guardrail_action_downgrade_forbidden`. Dropping every line of an upload returns HTTP 400 `guardrail_blocked`.

| Action | Effect |
| --- | --- |
| `monitor` | Record findings and keep the original lines. |
| `redact_line` | Apply the configured text substitutions. A blocking verdict without usable redactions stops the batch. |
| `drop_line` | Remove affected records and retain the remaining lines in order. |
| `block_batch` | Refuse the file on an enforcing block or required transformation. |

An unknown header value returns 400 `invalid_request`. Each JSONL line may
contain up to 1 MiB before its LF or CRLF delimiter. Clean files keep their
original bytes. When an input line changes, strict uploads bind the new
size and SHA-256 digest to the retained source. A digest or length mismatch
fails strict validation.

The `guardrail_summary` records the action, phase and counts of scanned,
flagged, blocked, dropped and redacted lines. Up to 25 sample triggers
identify the line, custom ID, guardrail revision, outcome and categories
without storing matching text. For [management previews and downloads](../operate/automation.md#batch-jobs-management),
the active policy applies to the output stream. Error files bypass output
scanning. Retry submissions recheck the selected lines against current
input rules.

## Apply API, evidence, CI fixtures, and promotion

- **Standalone Apply**: `POST /v1/guardrails/apply` requires the `guardrails` API-key scope and evaluates `{policy_revision_id, phase, segments}` synchronously, including for `output_async`. Use a policy revision from the key’s project and unique segment IDs. Authenticate with `Authorization: Bearer` or `Api-Key`. With both headers absent, `X-Api-Key` also works. The result is HTTP 200 with `{blocked, segments, decisions}` even for a blocked verdict. Evaluation runs under the key's [attribution](access.md#attribution-requirements-and-pinned-labels) and [end-user](access.md#end-user-identity) policies (OpenAPI and SDKs in [`guardrails/`](../../guardrails)).
- **Evidence**: Content-free (identifiers, revisions, phase, action, outcome, categories, latency only; never matches, offsets, or replacements). Clients can request `X-OLP-Guardrails: true` metadata headers/trailers.
- **CI fixtures**: Compare baseline and candidate revisions of deterministic built-in policies (`builtin.regex`, `builtin.pii`, `builtin.secrets`, `builtin.keywords`, excluding `mask`, up to 32 synthetic fixtures in 256 KiB) via `olp guardrails run-fixtures` (see [management automation](../operate/automation.md#guardrail-fixture-runs)).
- **Promotion and qualification**: Guardrail definitions, policies, and attachments promote via [configuration promotion](../operate/automation.md#configuration-promotion) without raw secrets. See [guardrail qualification and vendor inventory](../develop/qualification.md#guardrail-vendor-inventory) for local test coverage and the 60-entry integration baseline.
