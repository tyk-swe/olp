# Provider compatibility

This guide defines which inference, media, retrieval, and provider-retained operations OLP serves on each surface, how cross-protocol translation behaves, and where the gateway refuses a request rather than silently degrading semantics.

For adjacent product capabilities, see [Agents and MCP servers](agents.md) (published prompts, gateway tool workflows, consumer MCP, A2A agents, runs, and investigations), [Guardrails](guardrails.md), [Providers](providers.md), [Routing](routing.md#route-fidelity), [Vendor media](media.md), [Retrieval](retrieval.md), [Observability](../operate/observability.md), and [Qualification](../develop/qualification.md#provider-qualification-tiers).

Use the tables to choose a protocol, then check the actual route's
[declared or certified capabilities](routing.md#connect-and-qualify-models).
A [routing preview](routing.md#explain-and-observe) can identify why a
specific request is excluded before dispatch. It cannot verify live
credential availability or provider acceptance.

## Legend

| Cell | Meaning |
| --- | --- |
| `native` | The provider speaks this surface's wire protocol; unknown fields pass through subject to gateway validation and model rewriting. |
| `translated` | Decoded into the canonical model and re-encoded for the provider (requires a `transformed` route). |
| `refused` | Cannot be certified or activated for this provider kind. |
| `gateway` | Answered directly by the gateway from visible configuration, policy, or ingestion endpoints. |
| `qualified` | Restricted to the specific provider profile, model family, or `allow_provider_state` policy described below. |
| `reviewed` | Available only through reviewed compatible-vendor profiles and certified models. |

Specialized provider kinds not given separate columns below: `sagemaker` serves OpenAI Chat generation (`openai_compatible` chat behavior, see [SageMaker](providers.md#amazon-sagemaker-ai)); `watsonx` serves transformed generation across OpenAI, Anthropic, and Gemini surfaces (see [watsonx](providers.md#ibm-watsonxai)); `azure_ai_search` serves cloud retrieval via `POST /v1/retrieval/{binding_id}/query` and `POST /v1/vector_stores/{id}/search` (see [retrieval](retrieval.md)).

## Surfaces and operations

### Unary timeouts and conflicts

For gateway-generated unary errors, read the status and the surface's error field together.

| HTTP status | OpenAI `error.type` | Anthropic `error.type` | Gemini `error.status` |
| --- | --- | --- | --- |
| 408 | `invalid_request_error` | `invalid_request_error` | `DEADLINE_EXCEEDED` |
| 409 | `invalid_request_error` | `invalid_request_error` | `ABORTED` |

An explicit upstream error type can survive a normalized OpenAI rejection.
Anthropic wraps the error in a top-level `{"type":"error"}` response. Gemini
includes the gateway reason in `error.details`. For Bedrock, check the
[unary error contract](#unary-error-contract). Follow the
[retry guidance](../develop/gateway.md#retry-guidance) before repeating a write.

### OpenAI surface

Use a base URL ending in `/v1` for OpenAI SDK clients. A Chat Completions
request can include both `max_tokens` and `max_completion_tokens` if at least
one is `null`. OLP uses the explicit limit and rejects two numeric limits.
Strict native routes preserve the caller's fields.

| Endpoint | Operation | openai | anthropic | gemini | vertex_ai | bedrock | azure_openai | openai_compatible |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| `POST /v1/completions` | generation | qualified | refused | refused | refused | refused | translated | reviewed / translated |
| `POST /v1/decisions` | decision | qualified | refused | refused | refused | refused | refused | qualified |
| `POST /v1/systemone` | decision | refused | refused | refused | refused | refused | refused | qualified |
| `POST /v1/chat/completions` | generation | native / translated | translated | translated | translated | translated | native / translated | native / translated |
| `POST /v1/responses` | generation | native / translated | translated | translated | translated | translated | native / translated | native / translated |
| `POST /v1/responses/input_tokens` | token_count | native | translated | translated | translated | translated | native | native |
| `POST /v1/responses/compact` | generation | qualified | refused | refused | refused | refused | qualified | refused |
| `POST /v1/embeddings` | embeddings | native | refused | translated | translated | translated | native | native |
| `POST /v1/rerank` | rerank | refused | refused | refused | refused | qualified | refused | reviewed |
| `POST /v1/moderations` | moderation | native | refused | refused | refused | refused | native | native |
| `POST /v1/ocr` | ocr | refused | refused | refused | qualified | refused | refused | reviewed |
| `POST /v1/search` | search | refused | refused | refused | refused | refused | refused | reviewed |
| `/v1/files*`, `/v1/batches*` | batch / retained file | qualified | refused | qualified | refused | refused | qualified | reviewed |
| `/v1/responses/{id}*` (get, delete, cancel, input_items) | generation | qualified | refused | refused | refused | refused | qualified | refused |
| `GET /v1/continuations/{id}`, `/v1/continuation-submissions/{submission}` | generation | refused | qualified | refused | refused | refused | refused | refused |
| `GET /v1/realtime` | realtime (ws) | qualified | refused | refused | refused | refused | qualified | refused |
| `POST /v1/realtime/calls` | realtime (webrtc) | qualified | refused | refused | refused | refused | refused | refused |
| `POST /v1/images/generations` | image_generation | native | refused | qualified | qualified | qualified | qualified | reviewed |
| `POST /v1/images/edits` | image_edit | native | refused | refused | refused | refused | refused | reviewed |
| `POST /v1/images/variations` | image_variation | native | refused | refused | refused | refused | refused | refused |
| `POST /v1/audio/speech` | speech | native | refused | qualified | qualified | qualified | qualified | reviewed |
| `POST /v1/audio/transcriptions` | transcription | native | refused | qualified | qualified | refused | qualified | reviewed |
| `POST /v1/audio/translations` | translation | native | refused | refused | refused | refused | refused | reviewed |
| `/v1/videos*` (create, list, get, delete, content) | video lifecycle | native | refused | refused | refused | refused | refused | reviewed |
| `/v1/fine_tuning/jobs*`, `/v1/vector_stores*`, `/v1/containers*` | retained resources | qualified | refused | refused | refused | refused | qualified | refused |
| `/v1/conversations*`, `/v1/evals*` | retained resources | qualified | refused | refused | refused | refused | refused | refused |
| `POST /v1/retrieval/{binding_id}/query` | retrieval | refused | refused | refused | qualified | qualified | refused | refused |
| `POST /v1/guardrails/apply`, `POST /v1/delegations`, `POST /v1/traces`, `GET /v1/models*` | gateway | gateway | gateway | gateway | gateway | gateway | gateway | gateway |

The profile selects the upstream generation dialect. For example, a
Responses request can use a native Responses profile or a transformed route
to a compatible Chat Completions profile. The latter requires a request the
Chat target can represent. The [quickstart](../getting-started.md#make-the-first-request) works with just `model` and `input`.

- **Rerank**: Certified for Bedrock rerank models (`amazon.rerank-v1:0`, `cohere.rerank-v3-5:0`) and reviewed OpenAI-compatible vendors (Cohere `/v2/rerank`, Voyage, Jina, Together, Infinity). Only Voyage accepts `truncation`.
- **Media**: Served natively by OpenAI, via cloud profiles on Gemini, Vertex AI, Bedrock (Titan/Stability images, Polly speech), and legacy Azure deployments, and via reviewed codecs on `openai_compatible` vendors (see [vendor media](media.md)).
- **Retrieval**: `POST /v1/retrieval/{binding_id}/query` (and `POST /v1/vector_stores/{id}/search` when `{id}` is a binding UUID) serves `bedrock`, `vertex_ai`, and `azure_ai_search` bindings (see [retrieval](retrieval.md)).

### Legacy text completions and Decisions

- **`POST /v1/completions`**: Native text completions require `openai-completions`, `vllm-completions`, `tgi-completions`, `fireworks-completions`, or `together-completions` (`suffix` excluded; `tgi-completions` streams single prompts only and refuses `n`, `best_of`, `echo`, `logprobs`, `presence_penalty`, `logit_bias`, `user`, and token-ID prompts). Transformed Chat Completions targets serve single-string prompts, including `echo: false`, `best_of: 1` for a single candidate and null `logprobs` or `suffix`. Translation still refuses echoed prompts, ranking multiple candidates, numeric `logprobs`, suffixes, prompt arrays and token IDs. OLP never caches these responses and requires `total_tokens` to equal prompt plus completion tokens.
- **Decisions (`POST /v1/decisions`, `POST /v1/systemone`, `POST /gemini/v1beta/decisions`)**: Dedicated `decision` operation supporting text input with predicate/`noul`, choice, and score questions (Gemini Decisions also accepts inline/HTTPS media when `provider_fetched_documents` is enabled). OpenAI Decisions can translate to `systemone` (when string input, distinct choice keys, and plain scores apply), while System One cannot translate to OpenAI (no refusal variant -> `422 target_capability`). Because Decisions have no provider-enforced output cap, any applicable token or USD budget refuses with `400 unbounded_work_budget` (waived only for USD caps on caller-paid exempt routes).

### OCR and Web search

`ocr` (`POST /v1/ocr`, route from body `model`) and `search` (`POST /v1/search`, route from required `X-OLP-Route`) also serve strict routes at `POST /native/{dialect}/models/{route}` and never use the response cache. OCR follows `400 unbounded_work_budget` rules and requires route flag `provider_fetched_documents` before forwarding any `https:` document URL (the gateway never fetches document bytes itself).

| Profile | Auth & transport | Supported inputs & key controls | Refusals & billing |
| --- | --- | --- | --- |
| `mistral-ocr` | `api_key`, POST `/ocr` | Strict 10-field top-level allowlist: `model`, `id`, `document` (`https:` or `data:` `document_url`/`image_url`), `pages`, `image_limit`, `image_min_size`, `include_image_base64`, `extract_header`, `extract_footer`, `table_format` (`"markdown"` or `"html"`) | Any unlisted top-level field fails with `unsupported_parameter`; refuses file documents, annotations, `include_blocks`; meters `pages_processed` as media units |
| `azure-document-intelligence-ocr` | `Ocp-Apim-Subscription-Key`, async 202 + same-origin poll | `urlSource` (`https:`) or `base64Source`, 1-based `pages` | Refuses `table_format`, image/header/footer `true`, `id`; meters result pages (cancelled polls stay billing-uncertain) |
| `vertex-document-processing-ocr` | `adc`/`service_account`, Document AI `:process` | Inline `data:` (transformed) plus `gcsDocument` under `options.document_uri_prefixes` (native), `pages` | Refuses `https:` URLs, `table_format`, image/header/footer controls; meters result pages |
| `perplexity-search` | `api_key`, POST `/search` | String `query`, `max_results` (1..20), `search_type`, token/locale/domain/date/recency filters | Settled at `per_request` price |
| `tavily-search`, `exa-search`, `parallel-search`, `brave-search` | `api_key` (`X-Api-Key` Parallel; `X-Subscription-Token` + GET query Brave) | Mapped from `perplexity-search` (`query`, `max_results`, `web` only; domain filters on Exa/Parallel; paired date range on Brave; native `offset` on Brave) | Refuses token/locale/recency filters; gateway mints `search_<hex>` IDs; settled at `per_request` price |

### Anthropic surface

| Endpoint | Operation | openai | anthropic | gemini | vertex_ai | bedrock | azure_openai | openai_compatible |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| `POST /anthropic/v1/messages` | generation | translated | native | translated | translated / native | translated / native | translated | translated |
| `POST /anthropic/v1/messages/count_tokens` | token_count | translated | native | translated | translated | translated | translated | translated |
| `/anthropic/v1/files*`, `/anthropic/v1/messages/batches*`, `/anthropic/v1/skills*` | file / batch / skill | refused | qualified | refused | refused | refused | refused | refused |
| `GET /anthropic/v1/models*` | model list / get | gateway | gateway | gateway | gateway | gateway | gateway | gateway |

`GET /anthropic/v1/models` returns 20 visible models by default. Use `limit`
from 1 to 1,000. When `has_more` is true, pass `last_id` as `after_id` for
the next page. To page backward, use `first_id` as `before_id`. Supply only
one cursor and choose an ID visible to the same key.

`vertex-anthropic` (`vertex-2023-10-16`) and `bedrock-anthropic-invoke` (`bedrock-2023-05-31`) host Messages natively (neither serves `token_count`). `Anthropic-Beta` headers forward on strict `anthropic-messages` routes and transformed routes whose profile declares `Anthropic-Beta` (`anthropic-messages`, `vertex-anthropic`), merging profile and caller betas up to 2,048 bytes (`semantic_header_conflict` on strict mismatch; `?beta=true` consumed on strict routes). Anthropic files, batches, and skills require `allow_provider_state`. On files and Messages batches, OLP merges and deduplicates caller and configured `Anthropic-Beta` tokens. For files, it adds `files-api-2025-04-14` automatically. The merged value is limited to 2,048 bytes.

### Gemini surface

Replace `{version}` with `v1` or `v1beta`; Decisions, Live, managed agents, context caches, and files use `v1beta`.

| Endpoint | Operation | openai | anthropic | gemini | vertex_ai | bedrock | azure_openai | openai_compatible |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| `GET /gemini/{version}/models*` | model list / get | gateway | gateway | gateway | gateway | gateway | gateway | gateway |
| `POST /gemini/{version}/models/{model}:generateContent`, `:streamGenerateContent` | generation | translated | translated | native | native | translated | translated | translated |
| `POST /gemini/{version}/models/{model}:countTokens` | token_count | translated | translated | native | native | translated | translated | translated |
| `:embedContent`, `:batchEmbedContents` | embeddings | refused | refused | qualified | refused | refused | refused | refused |
| `:batchGenerateContent`, `/gemini/{version}/batches*`, `/gemini/{upload,v1beta,download}/.../files*` | batch / file | refused | refused | qualified | refused | refused | refused | refused |
| `POST /gemini/v1beta/decisions` | decision | refused | refused | qualified | refused | refused | refused | refused |
| `/gemini/v1/interactions*`, `/gemini/v1beta/interactions*` | generation | refused | refused | qualified | refused | refused | refused | refused |
| `GET /gemini/ws/...BidiGenerateContent`, `GET /ws/...BidiGenerateContent` | realtime | refused | refused | qualified | refused | refused | refused | refused |
| `/gemini/v1beta/agents*` (create, list, get, delete) | agent_resource | refused | refused | qualified | refused | refused | refused | refused |
| `/gemini/v1beta/cachedContents*` | context_cache | refused | refused | qualified | refused | refused | refused | refused |

For `:streamGenerateContent`, omit `alt` or send `?alt=json` for a streamed JSON array of chunks. Send `?alt=sse` for server-sent events. An empty, repeated or unsupported `alt` returns HTTP 400. A failure after the array starts can appear as a final error object. [Workflow approval pauses](agents.md#gateway-executed-tool-workflows-and-human-approval) always use SSE on streaming requests.

`GET /gemini/{version}/models` returns 50 visible models by default. Set
`pageSize` from 1 to 1,000 and pass `nextPageToken` back as `pageToken`
until the response omits it. When known, `version` identifies the route
revision, `inputTokenLimit` reports the effective context length and
`outputTokenLimit` reports the effective output cap.

For **native Gemini embeddings**, inspect `supportedGenerationMethods` on the route returned by `GET /gemini/{version}/models`. A strict route advertises `embedContent` or `batchEmbedContents` only if an enabled, certified, non-shadow target supports that method. The methods can appear independently. Use [the matching profiles](providers.md#embeddings-rerank-classification-scoring-and-tokenization) for native requests or `POST /v1/embeddings` on transformed routes for cross-provider embeddings.

- **Gemini Interactions, Live, and Context Caches**: Require `gemini-interactions`, `gemini-live`, and `gemini-generation` respectively; context caches and native files/batches require `allow_provider_state`.
- **Gemini managed-agent resources (`/gemini/v1beta/agents`)**: Requires a **strict** route bound to `gemini-agents` (`agent_resource`), `allow_provider_state`, `X-OLP-Route`, and a stable `Idempotency-Key` (<= 128 bytes; reuse across retries). PATCH is excluded. Returns a gateway `agent_resource_...` ID for reads and deletes; `base_agent` accepts only an owned local ID. See [retained work recovery](../operate/operations.md#retained-work-and-evidence).

### Bedrock surface

AWS Bedrock Runtime SDK clients target `{gateway}/bedrock` with the published OLP route slug as `{model}` and `X-OLP-API-Key` (or non-SigV4 Bearer; inbound `Authorization` and `X-Amz-*` are stripped and re-signed with the provider's AWS credentials).

| Endpoint | Operation | Support |
| --- | --- | --- |
| `POST /bedrock/model/{model}/converse`, `/converse-stream` | generation | `bedrock` native only |
| `POST /bedrock/model/{model}/invoke`, `/invoke-with-response-stream` | bedrock_invoke | `bedrock` transformed only (`bedrock-invoke` models; Anthropic Claude streams require `message_stop`, while non-Claude streams complete on `amazon-bedrock-invocationMetrics` or clean EOF after at least one chunk; ingress certification probes cover Claude generation, Titan embeddings, and Titan image generation) |

#### Unary error contract

Gateway-generated and normalized unary errors on the `bedrock` surface return `Content-Type: application/json`, set the `X-Amzn-Errortype` response header, and render a flat JSON envelope with `message`, `code`, and `param` (plus `Retry-After` or `X-Should-Retry: false` when applicable):

```json
{"message": "model must name a published route slug.", "code": "invalid_value", "param": null}
```

OLP resolves `X-Amzn-Errortype` in order:

1. **Upstream PascalCase pass-through**: If the error `code` is already an alphanumeric PascalCase AWS Smithy exception name (starts with `A`–`Z`, followed by ASCII letters or digits, such as `ModelErrorException`), OLP preserves it verbatim.
2. **Internal code mapping and status fallback**: Otherwise, OLP maps internal gateway fault codes (and, when unmapped, HTTP status codes or error types) to canonical PascalCase AWS Smithy `X-Amzn-Errortype` values:

| `X-Amzn-Errortype` | Mapped internal codes | HTTP status / type fallback |
| --- | --- | --- |
| `ValidationException` | `invalid_request`, `invalid_value`, `invalid_input`, `unsupported_parameter`, `target_capability`, `content_filter`, `policy_conflict`, `media_too_large`, `request_exceeds_token_limit`, `invalid_end_user`, `caller_cost_policy_mismatch`, `provider_credential_required`, `provider_credential_scope`, `priority_increase_forbidden`, `validationException` | `400`, `413`, `415`, `422`, or `invalid_request_error` |
| `ResourceNotFoundException` | `route_not_found`, `not_found` | `404` |
| `AccessDeniedException` | `invalid_api_key`, `missing_api_key`, `authentication_failed`, `unauthorized`, `unauthenticated`, `permission_denied`, `forbidden`, `route_forbidden`, `end_user_blocked`, `key_revoked` | `401`, `403`, `authentication_error`, or `permission_error` |
| `ThrottlingException` | `rate_limit_exceeded`, `upstream_rate_limit`, `throttlingException` | `429` or `rate_limit_error` |
| `ServiceUnavailableException` | `request_admission_overloaded`, `supply_budget_exhausted`, `upstream_unavailable`, `media_admission_overloaded`, `media_spool_unavailable`, `distributed_limits_unavailable`, `cost_accounting_incomplete`, `serviceUnavailableException` | `503` |
| `ModelTimeoutException` | `gateway_timeout`, `multipart_parser_timeout`, `modelTimeoutException` | `408`, `504` |
| `ModelStreamErrorException` | `modelStreamErrorException` | — |
| `InternalServerException` | `internal_error`, `upstream_error`, `provider_protocol_error`, `ambiguous_upstream_result`, `upstream_response_too_large`, `guardrail_unavailable`, `debit_ledger_unavailable`, `upstream_authentication_failed`, `upstream_permission_denied`, `internalServerException` | `500`, `502`, or default fallback |
| `ConflictException` | — (explicit code mappings such as `policy_conflict` take precedence) | `409` |

- **Path error envelopes**: Requests to `POST /bedrock/model/{path...}` with an invalid route slug return HTTP `400` with `X-Amzn-Errortype: ValidationException` and `code: "invalid_value"`. Unmatched `/bedrock/` paths and unknown operations (anything other than `/converse`, `/converse-stream`, `/invoke`, or `/invoke-with-response-stream`) resolve to the `bedrock` surface and return HTTP `404` with `X-Amzn-Errortype: ResourceNotFoundException` and `code: "not_found"`.

#### EventStream failures and credential redaction

On `/converse-stream` and `/invoke-with-response-stream`, gateway failures before OLP commits the response use the unary HTTP error contract above. A valid native upstream error or exception can itself be the first frame. OLP forwards that frame after credential redaction and returns HTTP 200, so clients must check the stream for failures even when the HTTP request succeeds.

After committing the response (`HTTP 200`, `Content-Type: application/vnd.amazon.eventstream`), OLP reports a gateway failure with an AWS EventStream exception frame unless the client disconnected or OLP already delivered a terminal failure frame. The synthesized frame has the following headers and payload.

- `:message-type`: `exception`
- `:content-type`: `application/json`
- `:exception-type`: canonical camelCase AWS Smithy exception name
- Payload: JSON object `{"message": "...", "code": "..."}`

| `:exception-type` | Mapped codes | HTTP status fallback |
| --- | --- | --- |
| `validationException` | `validationException`, `ValidationException` | `400`, `422` |
| `throttlingException` | `throttlingException`, `ThrottlingException` | `429` |
| `serviceUnavailableException` | `serviceUnavailableException`, `ServiceUnavailableException` | `503` |
| `internalServerException` | `internalServerException`, `InternalServerException` | `500`, `502`, `504` |
| `modelStreamErrorException` | `modelStreamErrorException`, `ModelStreamErrorException`, `model_stream_error`, `model_stream_error_exception` | All other statuses (default) |

- **Streamed failure credential redaction**: Before forwarding a native upstream EventStream failure frame, OLP scrubs sensitive credentials from the outer JSON failure envelope, redacts decoded inner JSON documents and rebuilds base64 `/bytes` payloads whenever either layer changed, and redacts EventStream `StringValue` and `BytesValue` headers. If a JSON member name or EventStream header name itself contains a credential, OLP refuses to forward the raw frame and falls back to a generic gateway failure.

### Native surface

| Endpoint | Operation | Route kind | Qualified providers and profiles |
| --- | --- | --- | --- |
| `POST /native/{dialect}/models/{route}` | generation or unary | strict | Native generation (`mistral-fim`, `cohere-chat-v2`, plugins) and unary dialects (`cohere-embed-v2`, `cohere-rerank-v2`, `voyage-embeddings`, `voyage-rerank`, `tei-embeddings`, `tei-sparse-embeddings`, `tei-multivector-embeddings`, `tei-rerank`, `tei-classification`, `tei-scoring`, `tei-tokenize`, OCR, Search, Decisions) |
| `GET /native/{dialect}/sessions/{route}` | realtime | strict | `xai-realtime`, `vertex-realtime`, `bedrock-realtime` |
| `/native/{dialect}/batch-jobs*` (create, list, get, cancel) | batch | transformed | `vertex-batch-prediction` (`gs://`), `bedrock-batch-inference` (`s3://` + `role_arn`) |
| `POST/GET/cancel /native/vertex-tuning/jobs*` | fine_tuning | strict or transformed | `vertex-gemini` with `allow_provider_state` and `options.tuning_dataset_uri_prefixes` |
| `{METHOD} /native/{dialect}/routes/{route}/{path...}` | passthrough | passthrough | Single bound connection with explicit method/path/query/header allowlists |

## Provider-retained state and batches

Every retained provider resource (files, batches, stored Responses, fine-tuning jobs, vector stores, conversations, containers, evals, Anthropic skills, Gemini context caches and agents, Vertex tuning jobs) gets a gateway-owned ID pinned to its creation route revision, target, slot, and credential version. Follow-up calls route directly to that pinned credential with no failover (`provider_resource_credential_unavailable` if revoked), and foreign IDs appear as missing. Creation without a `model` field requires `X-OLP-Route`, and stateful APIs (`store: true`, `background: true`, `previous_response_id`, `/v1/responses/compact`, non-batch files, native Anthropic/Gemini/cloud batch and resource APIs) require key policy `allow_provider_state`.

Top-level retained resource list endpoints paginate locally over owned resources and fan out clean per-resource `GET /{id}` reads with no list query parameters attached. Each surface accepts only its supported pagination parameters: `limit`, `after`, and `order` on OpenAI; `limit`, `page` (skills) or `after_id`, and `order` on Anthropic; `pageSize`, `pageToken`, `order`, and `key` on Gemini context caches (`page_size`, `page_token`, and `key` on Gemini agents); and `pageSize`, `pageToken`, and `order` on native Vertex tuning jobs. Any other query parameter (such as `before`, `before_id`, `purpose`, `source`, `filter`, or unknown keys) is refused at ingress with HTTP 400 (`invalid_parameter`) before reserving leases or issuing upstream requests.

### Batch styles

| Provider and surface | Mode | Scope |
| --- | --- | --- |
| OpenAI and Azure OpenAI (`/v1/files`, `/v1/batches`) | Native or strict | Native/strict OpenAI-shaped files and batches |
| Groq (`/v1/files`, `/v1/batches`) | Reviewed native | `groq-files-batches` contract |
| Together, Mistral, Gemini (`/v1/files`, `/v1/batches`) | Managed adapter | OpenAI-shaped files/batches on transformed routes |
| Anthropic (`/anthropic/v1/files`, `/anthropic/v1/messages/batches`) | Native | Native Anthropic files and Messages batches on transformed routes |
| Gemini (`/gemini/upload/v1beta/files`, `/gemini/{version}/batches`, `:batchGenerateContent`) | Native | Native resumable uploads and `batchGenerateContent` on transformed routes (JSONL requires single-chunk `upload, finalize`) |
| Vertex AI and Bedrock (`/native/{dialect}/batch-jobs`) | Cloud batch | Transformed-only with operator `batch_storage` |

Batch creation refuses caller-supplied credentials, refuses unbounded token/cost budgets (`400 unbounded_work_budget`), and refuses managed OpenAI batches for Anthropic, Vertex AI, and Bedrock (`422 target_capability`). OpenAI-shaped JSONL requires unique `custom_id` values and route/model alignment. See [batch guardrails](guardrails.md#batch-files) for upload and output checks. Pagination uses `nextPageToken` -> `pageToken` (Gemini), `last_id` -> `after` (cloud batches) or `after_id` (Anthropic), and `first_id` -> `before_id` (Anthropic reverse). Ambiguous creates stay `submission_unknown` (`502` on create, `409` on replay) until provider-correlated reconciliation adopts them; batch output/error files stay protected (`409 batch_settlement_pending`) until settlement completes. See [batch settlement recovery](../operate/operations.md#batch-settlement-recovery).

OpenAI-compatible `purpose=batch` uploads and batch output downloads support
`X-OLP-Batch-Guardrail-Action`. Strict uploads bind the checked bytes, including
any permitted edits, to the retained file contract. See [batch file checks](guardrails.md#batch-files)
and [batch jobs management](../operate/automation.md#batch-jobs-management)
for preview, cancellation and failed-line retry support.

### Realtime sessions

- **WebSocket (`GET /v1/realtime` on OpenAI/Azure; `GET /gemini/ws/...` on `gemini-live`; `GET /native/{dialect}/sessions/{route}` on `xai-realtime`, `vertex-realtime`, `bedrock-realtime`)**: Pins one target and slot before upgrade, enforces a 1-hour session bound and 5-second authority rechecks (closing the client with `1008` on revocation/expiry), refuses unbounded token/cost budgets, and records sessions without terminal usage as billing-uncertain.
- **OpenAI/Azure handshake** (`GET /v1/realtime`). Authenticate with a bearer key in `Authorization`. OLP dials the provider before upgrading the client connection, so a failed dial returns an HTTP error before `101 Switching Protocols`. See [handshake headers](#realtime-handshake-headers).
- **WebSocket close handling**: Across OpenAI/Azure `GET /v1/realtime`, Gemini Live, and native duplex routes, OLP normalizes resolved close codes to preserve valid RFC 6455 wire codes (`1000`-`1003`, `1007`-`1014`, `3000`-`4999`) and maps non-wire or reserved codes (`< 1000`, `1004`, `1005`, `1006`, `1015`, `1016`-`2999`, `>= 5000`) to `1011` (`StatusInternalError`). OLP sends a client close frame only when the client did not fail first, and forwards provider close-reason text only for upstream `websocket.CloseError` disconnects. Before sending, close reasons have sensitive credentials redacted, invalid UTF-8 replaced with `\uFFFD`, and payloads truncated to at most 123 bytes on a valid UTF-8 rune boundary. Peer close handshakes are bounded to 1 second before OLP forces an immediate close (`CloseNow`). Failed 5-second authority rechecks close upstream immediately and send a bounded `1008` (`StatusPolicyViolation`) close frame with a sanitized reason: `authority revoked` or `provider credential <eligibility>` on `GET /v1/realtime`, and `consumption budget changed` or `authority revoked` on Gemini Live and native duplex sessions. When `1000` or `1001` arrives while work is incomplete, OLP overrides the close code to `1011` for pending responses on strict `GET /v1/realtime` and `bedrock-realtime` (when the client did not fail first) and for provider closes with an in-flight turn on strict Gemini Live; provider error frames also trigger `1011` on strict Gemini Live and native duplex (`xai-realtime`, `vertex-realtime`, `bedrock-realtime`) sessions.
- **WebRTC (`POST /v1/realtime/calls` on OpenAI only)**: Requires certified `realtime`/`openai`/`webrtc`, opens a server control channel before returning the SDP answer with a gateway session `Location`, reserves bounded session cost durably before creation, and never logs SDP or media payloads. Azure WebRTC is unsupported.

A strict OpenAI Realtime session can close normally after a `response.done`
event with status `cancelled` or `failed` and no usage. OLP records any usage
that is present. Missing usage on completed turns, malformed usage and
unmatched pending responses still prevent a clean close.

#### Realtime handshake headers

For `GET /v1/realtime`, strict routes require exactly one `Authorization`
header and accept only the following header groups.

| Admission rule | Headers |
| --- | --- |
| One value per supplied header | `Authorization`, `Upgrade`, `Sec-WebSocket-Key`, `Sec-WebSocket-Version`, `Origin`, `User-Agent`, `X-OLP-Attribution`, `X-OLP-End-User`, `X-OLP-Provider-Credential`, `X-OLP-Agent-Identity`, `X-Forwarded-Host`, `X-Forwarded-Proto`, `Traceparent` |
| One or more values per supplied list header | `Sec-WebSocket-Extensions`, `Connection`, `Accept-Encoding`, `Accept-Language`, `Cache-Control`, `Pragma`, `Forwarded`, `X-Forwarded-For`, `Via`, `Tracestate` |
| Optional, repeated values validated together | `Sec-WebSocket-Protocol`, `OpenAI-Beta` |

`Sec-WebSocket-Protocol` must contain unique, nonempty RFC 6455 tokens
across all values. The gateway rejects credential-bearing tokens
case-insensitively, including `openai-insecure-api-key`,
`openai-insecure-api-key.*`, `bearer.*`, `authorization.*` and `api-key.*`.
OLP offers the validated protocols upstream and echoes the selected one
on the client upgrade if the provider negotiates one.

OLP checks `OpenAI-Beta` for valid RFC 9110 header characters, trims spaces
and tabs from each value and rejects empty values. It joins the values
with commas and limits the result to 2,048 bytes. The upstream dial forwards
that single value unless the provider credential already set the header.

Strict handshake admission runs first. An unknown header, repeated single-value
header, invalid subprotocol or invalid beta value returns HTTP 400
`realtime_control_unavailable`. On transformed routes, HTTP 400
`invalid_websocket_subprotocol` identifies parameter `Sec-WebSocket-Protocol`,
and `invalid_openai_beta` identifies parameter `OpenAI-Beta`.

## Explicit client defaults

Send JSON inference requests with `Content-Type: application/json`. The gateway
also accepts a concrete application subtype ending in `+json` (such as
`application/vnd.api+json`), `text/plain`, `text/json` or an omitted content
type. The body must still contain JSON. Supported request encodings are
`identity`, `gzip`, `deflate`, `br` and `zstd`. Both the encoded and decoded
body must fit the configured limit.

On transformed routes, clients can spell out common defaults. OLP keeps
supported native fields. When a translation or vendor contract has no
matching field, OLP can omit the following values. An explicit choice still
wins over a conflicting provider default.

| Client | Values that can be omitted |
| --- | --- |
| Chat Completions | `store: false`, `n: 1`, zero frequency and presence penalties, `logprobs: false`, `top_logprobs: 0`, empty `logit_bias` and `metadata` objects, `service_tier: "auto"`, `modalities: ["text"]` and empty assistant `annotations` |
| Responses | `store: false` on stateless translations, `background: false`, `truncation: "disabled"`, `service_tier: "auto"`, `top_logprobs: 0`, empty `metadata` and empty `annotations` or `logprobs` on output text |
| Messages | Empty `metadata` and the `type: "custom"` field on client tools |
| Gemini | Empty or text-only `responseModalities`, `responseLogprobs: false`, `logprobs: 0` and zero frequency and presence penalties |

For example, a Responses client can send `truncation: "disabled"` to a
Chat target. Requesting automatic truncation still requires a target that
can honor it. An unknown option can still cause `unsupported_parameter`
even when its value is `false`, zero or an empty collection.

## What translation drops or refuses

Function tools keep explicit `strict: true` and `strict: false` when translated
between OpenAI Responses, Chat Completions and Messages or into Bedrock
Converse. A Gemini GenerateContent target cannot guarantee strict function
arguments. OLP skips it for a strict tool. Native requests keep their wire
format.

If no candidate supports a requested parameter, OLP returns HTTP 400 with
`unsupported_parameter` and the field to check. An uncertified surface or
mode returns HTTP 400 with `capability_not_certified`. Choose a route that
supports the request or [certify the mode](../getting-started.md#connect-another-client).
Temporary failures such as unavailable credentials can still return HTTP 503.
Each surface uses its native error format.

- **Documented drops**: Anthropic `cache_control` blocks (use route [prompt caching](caching.md#provider-prompt-caching)), `eager_input_streaming`, `metadata` containing only string `user_id`, Anthropic `tool_result.is_error` when targeting OpenAI Chat/Responses (preserved on Gemini `functionResponse.response.error` and Bedrock `toolResult.status: error`), and positive reasoning token budgets when targeting OpenAI Chat/Responses (which have no budget field).
- **System messages**: Late system messages between turns pass through where supported and fail with `unsupported_parameter` on Anthropic, Gemini, and Bedrock Converse (which only accept leading system instructions).
- **Reasoning**:
  - Levels translate only when the target declares the exact level, including on Anthropic `count_tokens`, while Gemini `countTokens` drops reasoning controls (OpenAI: `none`, `minimal`, `low`, `medium`, `high`, `xhigh`, `max`; Anthropic: `low`, `medium`, `high`, `xhigh`, `max`; Gemini: `minimal`, `low`, `medium`, `high`, `xhigh`; Bedrock Converse and Bedrock token counting refuse affirmative reasoning levels, positive reasoning budgets, and visible reasoning requests, while the `amazon-bedrock` vendor contract omits `reasoning` and `reasoning_effort`).
  - Explicit off states (`none` on OpenAI, `thinking.type: "disabled"` on Anthropic, and a zero `thinkingBudget` on Gemini) map symmetrically to the target's off form and are allowed on Bedrock Converse and Bedrock token counting (omitted without refusal). Combining Anthropic `thinking.type: "disabled"` with `output_config.effort` is preserved on Anthropic targets and refused on non-Anthropic targets, while combining Gemini `thinkingLevel` with `thinkingBudget` refuses with an invalid request error. Missing or null controls, Anthropic `adaptive` without an effort level, and Gemini's dynamic `-1` budget introduce no cross-dialect control. Anthropic `count_tokens` keeps translated `thinking` and `output_config` controls without `display`.
  - Positive reasoning budgets are exact and never converted into a level. On translated requests, OLP enforces Anthropic's 1024-token minimum on Anthropic inputs and targets and enforces `budget_tokens < max_tokens` on generation writes targeting Anthropic, while native Anthropic passthrough leaves provider-specific budget validation and interleaved-thinking exceptions to Anthropic. Chat and Responses drop positive budgets as a documented exception while still applying the normal route max output cap; Bedrock Converse and Bedrock token counting refuse positive reasoning budgets with `unsupported_parameter`.
  - OLP shows provider-returned reasoning text and summaries by default in a separate reasoning field. It requests summaries when the model advertises reasoning support or a caller asks for reasoning, without raising effort or enabling thinking just to obtain text. Explicit off controls, `thinking.display: "omitted"` and `includeThoughts: false` suppress the translated text. Bedrock Converse and Bedrock token counting refuse requests for visible reasoning with `unsupported_parameter` while still allowing explicit off controls. Omission of the text does not discard replay state.
  - Translated Responses requests accept `store: false` and the optional `reasoning.encrypted_content` include. An unrelated include, a provider-specific binding policy or a nondefault context mode without an equivalent still requires a compatible native target.

### Reasoning across turns

Send back the complete assistant turn in the order OLP returned it, then append the new user message or tool results. Keep earlier messages, system instructions and tool declarations unchanged. Editing the history can invalidate reasoning that follows the edit. See the [Responses prefix guidance](https://developers.openai.com/api/docs/guides/keep-prefix-unchanged) and [Messages prefix checks](https://platform.claude.com/docs/en/build-with-claude/preserved-thinking/prefix-checks).

| Translated client | Readable reasoning | State to return unchanged |
| --- | --- | --- |
| Responses | `reasoning.summary[].text` | Full reasoning items including `encrypted_content`, even with an empty summary |
| Messages | `thinking.thinking` | Thinking blocks including `signature`, even with empty text |
| Gemini | Text parts with `thought: true` | Parts with `thoughtSignature`, including empty parts |
| Chat Completions | `reasoning_content` | `olp.reasoning_state` with the [opt-in client contract](clients.md#stateless-chat-reasoning) |

On a translated route, OLP seals the original assistant turn for replay to the same upstream. It preserves [Responses items](https://developers.openai.com/api/docs/guides/reasoning), [signed and redacted thinking](https://platform.claude.com/docs/en/build-with-claude/thinking), [Gemini signed parts](https://docs.cloud.google.com/gemini/platform/models/capabilities/thinking/thought-signatures) and [Converse reasoning blocks](https://docs.aws.amazon.com/bedrock/latest/userguide/conversation-inference.html). Bedrock ingress stays native. For compatible Chat upstreams, the vendor contract determines which reasoning fields can be sent back, including [plaintext history](https://api-docs.deepseek.com/guides/thinking_mode/), [structured reasoning details](https://openrouter.ai/docs/guides/best-practices/reasoning-tokens) and [encrypted Chat history](https://www.alibabacloud.com/help/en/model-studio/cot-summary).

OLP never decrypts provider reasoning or puts it into answer text. A provider can omit or reject state under its own rules. When OLP detects a loss before sending the response, it sets `X-OLP-Reasoning-State: dropped`. It keeps the visible conversation and does not retry the request to recover reasoning. Stream losses after headers have been sent are recorded in `olp_reasoning_state_dropped_total`. A client that omits every state field leaves no evidence that an earlier turn had state.

Genuine native fields pass through unchanged. Native targets on transformed routes discard stale OLP envelopes. Strict native routes refuse a request with an OLP envelope. The existing [negotiated tool continuation](clients.md#negotiated-tool-continuation) remains available for managed Chat tool loops.

### Cross-protocol media inputs

Chat and Responses preserve image `detail` when translating between them. Other targets accept `detail: "auto"` and choose the image resolution themselves. Fixed detail levels still require a target with a matching control.

Remote audio, video, or document URLs require HTTPS and route flag `provider_fetched_documents`. Provider file IDs, cloud URIs, and media in system/developer messages refuse translation.

| Target | Image | Document | Audio | Video | Media in tool result |
| --- | --- | --- | --- | --- | --- |
| Chat Completions | `image_url` | Inline PDF (`file.file_data`) | Inline WAV/MP3 (`input_audio`) | Refused | Text only |
| Responses | `input_image` | `input_file` (`file_data`/`file_url`) | Refused | Refused | `input_image`, `input_file` |
| Anthropic Messages | `image` (remote URL or base64 `image/jpeg`, `image/png`, `image/gif`, `image/webp`) | `document` (remote HTTPS URL; inline base64 `application/pdf` or valid UTF-8 `text/plain` only) | Refused | Refused | `image`, `document` |
| Gemini | `inlineData`/`fileData` | `inlineData`/`fileData` | `inlineData`/`fileData` | `inlineData`/`fileData` | Text only |
| Bedrock Converse | Inline `image` (PNG, JPEG, GIF, WebP) | Inline `document` (`pdf`, `csv`, `doc`, `docx`, `xls`, `xlsx`, `html`, `txt`, `md`; requires accompanying user text) | Inline `audio` (allowlisted MIME types) | Inline `video` (allowlisted MIME types) | Inline `image`, `document`, `video` (audio refused) |

### Target-specific translation rules

| Target | Key translation mappings and refusals |
| --- | --- |
| **Anthropic** | Translates `output_config.format` symmetrically with canonical `json_schema` (`json_object` refused; OpenAI targets send `strict: true` and reject schemas outside OpenAI's strict subset upstream). Translated requests use the caller’s token limit, the configured provider default or the gateway fallback in that order. Requests without `tools` still validate `parallel_tool_calls` (must be boolean) and refuse any `tool_choice` other than `"none"` or `"auto"`. When `tools` are present, Anthropic translation omits `disable_parallel_tool_use` if `tool_choice` is `"none"`. Inbound `tool_use` blocks require a present JSON object in `input` (missing, `null`, primitive, or array values fail with `unsupported_parameter`); translated tool calls targeting Anthropic require JSON object arguments (empty translated argument strings default to `{}` and non-object values fail with `unsupported_parameter`). Inline images accept only base64 `image/jpeg`, `image/png`, `image/gif`, and `image/webp` (remote URLs allowed); inline documents accept only base64 `application/pdf` and valid UTF-8 `text/plain` (remote documents require HTTPS URLs); missing or unlisted inline image or document MIME types and non-UTF-8 `text/plain` payloads fail with HTTP 400 `unsupported_parameter`. Refuses participant `name`, `seed`, `n > 1`, tool result without `tool_call_id`, fixed image `detail`, audio/video/refusal parts. |
| **Gemini / Vertex** | Routes schemas with JSON Schema keywords (`$ref`, `additionalProperties`, `oneOf`, etc.) to `parametersJsonSchema`/`responseJsonSchema` and OpenAPI-subset schemas to `parameters`/`responseSchema`. Rewrites tool-only `STOP` finish reason to tool-call finish reason. Restores signed function calls when available. Uses the documented `skip_thought_signature_validator` fallback for foreign function-call history without a signature. Refuses parallel tool selection, `name`, late system messages, non-text tool results, refusal parts, fixed image `detail`, and images without MIME types. Embeddings accept up to 100 strings (Gemini) or 5 strings (Vertex). |
| **Bedrock Converse** | Maps `json_schema` -> `outputConfig` (`json_object` refused). Accepts inline bytes only (no remote URLs or fixed `detail`): PNG/JPEG/GIF/WebP images; 9 inline document formats (`pdf`/`application/pdf`, `csv`/`text/csv`, `doc`/`application/msword`, `docx`/`application/vnd.openxmlformats-officedocument.wordprocessingml.document`, `xls`/`application/vnd.ms-excel`, `xlsx`/`application/vnd.openxmlformats-officedocument.spreadsheetml.sheet`, `html`/`text/html`, `txt`/`text/plain`, `md`/`text/markdown`), requiring accompanying user text in the same user message; inline audio MIME types `audio/wav`, `audio/wave`, `audio/x-wav`, `audio/vnd.wave`, `audio/mp3`, `audio/mpeg`, `audio/mp4`, `audio/m4a`, `audio/x-m4a`, `audio/aac`, `audio/x-aac`, `audio/ogg`, `audio/opus`, `audio/webm`, `audio/flac`, `audio/x-flac`, `audio/x-matroska`, `audio/mka`, `audio/mkv`, `audio/mpga`, `audio/pcm`; and inline video MIME types `video/mp4`, `video/mpeg`, `video/mpg`, `video/webm`, `video/x-matroska`, `video/mkv`, `video/quicktime`, `video/x-flv`, `video/x-ms-wmv`, `video/3gpp`. Refuses audio in tool results, `n > 1`, `seed`, parallel tool selection, named system messages, duplicate tool names or tool names outside `^[A-Za-z0-9_-]{1,64}$`, `tool_choice: "none"` with tools, non-finite numbers, and missing tool-result text/ID. |
| **OpenAI-compatible / Azure** | Refuses `generationConfig.topK` from Gemini. Azure supports OpenAI/Anthropic/Gemini generation and token counting plus legacy deployment media and qualified OpenAI retained ops (excluding WebRTC, conversations, evals, image edits/variations, audio translation, video). |

## Governed pass-through

A pass-through route (`/native/{dialect}/routes/{route}/...`) is a separate uncertified route kind bound to one provider connection for endpoints OLP does not model. It declares explicit HTTP methods, anchored path patterns (`*` matches one segment; encoded separators, dot segments, and fragments are refused), and query/header allowlists. `passthrough.query` is deny-by-default: omitting or leaving `query` empty rejects all query parameters, and any unlisted or malformed query parameter returns HTTP 400 `passthrough_query_refused`. OLP strips caller credentials and hop-by-hop headers, injects the bound connection credential, refuses redirects and WebSocket upgrades, enforces body/response bounds, and blocks fallbacks, mirroring, translation, caching, and guardrails. Publishing requires acknowledging opaque state and unmetered work; attempts charge the `passthrough` `per_request` price if configured or record as explicitly unpriced.

## Product boundaries

OLP is a gateway for official vendor SDKs (no embeddable Python SDK; Assistants and application `/memory` KV APIs are out of scope). Callers cannot pick arbitrary upstream base URLs. [Wildcard routes](routing.md#wildcard-routes) require explicit operator opt-in to serve uncataloged models. Extensions use confined WebAssembly plugins (never new dialects) or signed webhooks. Durable request history is content-free by default, while external capture and sealed response caching have separate explicit storage contracts. See [gateway architecture](../develop/gateway.md) and [qualification](../develop/qualification.md) for implementation and test scope.
