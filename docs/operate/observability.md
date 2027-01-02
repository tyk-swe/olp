# Observability

Observability covers OLP's content-free exports, Prometheus metrics, distributed traces, inbound OTLP trace ingestion, and notifications. Ordinary request facts and accounting records never contain prompts, responses, or credentials. Payload capture is a separate owner-enabled feature governed by the explicit storage contract below.

Use [Operations](operations.md) during incidents and recovery, [FinOps](finops.md) for FOCUS, metering, and invoice formats, and [Console](../use/console.md) for browser controls.

| API | Purpose | Delivery |
| --- | --- | --- |
| `/api/v1/observability/sinks` | Multi-transport facts, usage rollups, runs, trace spans, FOCUS, metering, and capture destinations | Durable metadata queue, in-memory capture delivery and optional time-limited retention of redacted payloads |
| `/api/v1/sinks` | Scoped HTTPS JSON fact exports with exact-byte HMAC signing | Independent durable queue and delivery history |

These two sink APIs are independent, and neither aliases or migrates the other's definitions. Ordinary traces and accounting remain content-free, while payload capture requires its own explicit opt-in and storage boundaries.

## Observability sinks

An observability sink defines a destination for durable facts scoped either to the installation or to a single project using the same authorization rules as notification destinations. Manage up to 1,000 of these sinks per installation through `/api/v1/observability/sinks`.

| Field | Contract |
| --- | --- |
| `type` | `otlp_logs`, `otlp_traces`, `s3`, `gcs`, `azure_blob`, `https`, or `stripe_meter` |
| `destination` | Endpoint, bucket, or container validated against the provider egress policy on creation and on every dial |
| `credential` | Write-only secret sealed under the `sink_credential` purpose, or workload identity where supported |
| `streams` | Between 1 and 6 distinct streams chosen from `requests`, `attempts`, `usage_rollups`, `guardrail_decisions`, `audit`, `runs`, `trace_spans`, `metering`, and `focus`. `otlp_traces` accepts only trace-compatible streams (`requests`, `attempts`, `guardrail_decisions`, and `trace_spans`), `cloudevents` and `stripe` formats accept only `metering`, and `focus` requires a `csv_gzip` object sink carrying only `focus` |
| `format` | `jsonl` or `csv_gzip` for object stores, `otlp` for `otlp_logs` and `otlp_traces`, `json` or `cloudevents` for `https`, and `stripe` for `stripe_meter`. Parquet is unsupported |
| `filter` | Optional project, route, and outcome filters |

The `export_delivery` worker task delivers transactional fact snapshots from PostgreSQL using per-sink acknowledgements and stream cursors so late commits cannot be skipped by a timestamp checkpoint. Object stores receive deterministic object names per event so redelivery overwrites rather than creating duplicates, and HTTPS deliveries include `X-OLP-Event-ID` plus `X-OLP-Signature` when a signing secret is configured. Delivery is at least once.

Retryable failures use exponential backoff and never block inference or accounting. Retention holds pending snapshots until all subscribed sinks acknowledge them or the retention period expires, recording an export gap if expiry happens first. Exported records preserve the content-free schema of durable facts so audit exports can feed security tools over OTLP collectors or HTTPS. Monitor export backlog and delivery outcomes through the `olp_export_*` and `olp_focus_*` series described under [Business and operational metrics](#business-metrics) alongside task checkpoint readiness.

The `otlp_traces` sink sends request spans as **server** spans and provider attempts as **client** spans. Guardrail decisions and client-supplied trace spans become **internal** spans. Request and attempt spans include available GenAI attributes such as the operation, provider, model and token counts. For captured prompt and response content use the separate [payload capture](#payload-capture) flow with an eligible destination.

### Delivery bounds and credentials

For OTLP log and trace sinks, only HTTP 429, 502, 503 and 504 responses trigger a retry. For 429 and 503 the worker honors a longer `Retry-After` delay up to one hour. Other non-2xx responses and explicit collector rejections are permanent. In the `otlp_traces` sink a successful HTTP request normally has unset span status. HTTP 4xx marks a provider attempt as an error and leaves the server span unset. HTTP 5xx marks either kind as an error.

Observability object exports write stable `stream/YYYY-MM-DD/event_id.jsonl` keys. Two-minute claim leases commit before network calls, retries back off from one minute to one hour, and rotating 20-second passes prevent sink starvation. Expiry creates `olp.export_gaps` rows and increments `olp_export_gap_total`, which records retention expiry rather than proving the receiver never got the event. Receivers should deduplicate immutable event IDs. Neither delivery path adds remote waits to inference.

Changing a sink destination requires explicitly replacing or removing its credential. An update's `credential` replaces the whole stored credential. For `https` sinks, `credential_patch` instead changes only the `signing_secret` and named `headers` it carries, and cannot accompany `credential`. It cannot move a sink that has a stored credential to a new destination. GCS and Azure tokens stay bound to their public HTTPS port 443 storage hosts and cannot be widened by provider egress exceptions. A sink's type, streams, format, and project scope are fixed at creation, while updates may modify its name, destination, filters, settings, enabled flag, and credentials. Credentials store transport headers or workload-identity material and are never read back. FOCUS basis is immutable, and CloudEvents source and Stripe mapping settings are documented in [FinOps](finops.md).

### Test observability sink delivery

Call `POST /api/v1/observability/sinks/{export_sink_id}/test` to verify connectivity and credentials synchronously against a saved observability sink without waiting for live traffic. Testing uses the same scope authorization as editing the sink (`settings` for installation-wide sinks, or `keys` plus project access for project-scoped sinks) and enforces a limit of 5 tests per minute per sink on each management process, returning HTTP 429 (`sink_test_rate_limit`) when exceeded.

Each test sends a synthetic `olp.export_sink.test` event (`test: true`) with a 15-second delivery timeout (writing to `olp-test/YYYY-MM-DD/<event_id>.jsonl` on object stores) and leaves live delivery counters, stream cursors, and export gaps unchanged. The HTTP 200 response returns `ExportSinkTestResult` with `status` (`delivered` or `failed`), `duration_ms`, and an optional `error_code` when `status` is `failed`.

| `error_code` | Meaning |
| --- | --- |
| `endpoint` | Destination URL failed validation, was rejected by the provider egress policy, or targets a sink mode that does not support direct test delivery (such as FOCUS) |
| `credential` | Stored credential is invalid, incomplete, or could not be loaded for the sink transport |
| `timeout` | Destination did not respond within the 15-second delivery timeout |
| `network` | Connection, DNS, TLS, or network reachability failure before receiving an HTTP response |
| `status` | Destination returned a non-2xx HTTP status code |
| `otlp_response` | OTLP endpoint returned an unreadable protobuf response |
| `otlp_rejected` | OTLP collector rejected the synthetic test log record or trace span |
| `authentication` | Cloud storage authentication failed for the configured credentials or workload identity |
| `unmapped` | Sink could not map or format the synthetic test record (for example, missing Stripe meter project mapping or reportable value) |

For browser vendor presets and interactive test controls, see [Exports in the console](../use/console.md#exports).

## Managed export sinks

A managed export sink delivers durable metadata to an operator-controlled HTTPS JSON endpoint. It supports `requests`, `attempts`, `guardrail_decisions`, `audit`, `runs`, and `trace_spans`, allowing each sink to subscribe to between 1 and 6 distinct streams. Manage these sinks through `/api/v1/sinks` or the generated management clients. An installation supports at most 1,024 managed sinks that have not been retired, including disabled sinks, and active names must be unique inside their installation or project scope.

Managed export sinks keep their own durable delivery queue and signing credentials. Project sinks require the `keys` operation and project-change authority, installation sinks require `settings`, and reads require `read` plus project visibility. Project sinks receive only facts linked to keys belonging to that project, while keyless facts and `audit` exports are installation-only. Replacements (`PUT`) and retirement (`DELETE`) record audit entries. Two optional headers protect these writes. Send the observed `ETag` in `If-Match` to reject concurrent changes, and reuse the same `Idempotency-Key` on identical retries to replay a completed response for up to 24 hours. Project scope and sink type cannot change after creation.

```json
{
  "name": "Security facts",
  "type": "https",
  "destination": "https://collector.example.com/olp",
  "streams": ["requests", "attempts", "guardrail_decisions", "audit"],
  "enabled": true
}
```

An optional write-only `credential` string (1 to 4,096 bytes) signs requests with HMAC-SHA256. OLP seals it under `sink_credential` and returns only `has_credential` on reads. Omitting `credential` during replacement keeps the current secret, while sending `null` removes it. Retiring a sink disables delivery, cancels pending rows, and removes signing material while keeping the sink identity and historical counters. An attempt already in flight may finish without resurrecting a cancelled row. Independent installations must keep separate keys and destinations.

The [provider egress policy](configuration.md#provider-egress-policy) applies to managed export endpoints. In strict mode the client rechecks redirect destinations and permits plain HTTP only for explicitly allowed hosts.

### Delivery and privacy

Fact insertion enqueues deliveries inside the same asynchronous accounting transaction so uncommitted or duplicate sources cannot escape. Each sink receives a durable event ID so late-committing rows are never skipped by polling timestamps, and inference admission incurs no extra query or network call. Workers process bounded passes with 5-second HTTP deadlines, expiring leases, and exponential retries, keeping facts queued with a content-free error category when a receiver is unreachable.

Each delivery posts a JSON object containing `version: 1`, `id`, `stream`, `occurred_at`, and `data`. The `Idempotency-Key` header matches `id`, and when a signing secret is configured, `X-OLP-Signature` carries `sha256=` followed by the lowercase hex HMAC-SHA256 of the exact request body bytes. Retries preserve both `id` and exact bytes so receivers can deduplicate safely after crashes or ambiguous responses.

Requests export routing, operation, status, and timing facts. Attempts export usage completeness, token counts, and exact decimal cost strings, emitting a separate event for any later pricing correction. Guardrail evidence exports rule IDs, phases, actions, and outcomes. Runs export agent run lifecycle facts, and trace spans export content-free metadata ingested via `/v1/traces`. Audit exports omit actor identities, resource IDs, network addresses, and user-agent strings. Arbitrary attribution labels, credential identities or secrets, prompts, outputs, and tool arguments are never exported.

Queued delivery payloads expire after seven days independently of source retention. Workers remove expired payloads in bounded batches and count expired pending deliveries as gaps. Disabling a sink pauses pending rows and re-enabling resumes eligible rows before expiry, while removing a stream stops its delivery. Reads expose `delivered`, `failed`, and `expired` totals plus `last_delivered_at`. The PostgreSQL-only worker task `managed_export_delivery` reports health in worker checkpoints and operational metrics.

### Test managed sink delivery

Call `POST /api/v1/sinks/{sink_id}/test` to send a synchronous test delivery to an active managed export sink. Testing requires write permission for the sink's scope (`settings` for installation sinks, or `keys` plus project-change authority for project sinks). Retired sinks cannot be tested and return HTTP 409 (`sink_retired`). A limit of 5 tests per minute per sink on each management process returns HTTP 429 (`sink_test_rate_limit`) when exceeded.

Each test posts a synthetic JSON envelope with `test: true` and `data.event: "olp.sink.test"` under a 15-second delivery timeout without modifying live `delivered`, `failed`, or `expired` counters. The request includes `Idempotency-Key` and `X-OLP-Event-ID` matching the synthetic event ID, plus `X-OLP-Signature: sha256=<hex>` when a signing credential is configured. The HTTP 200 response returns `SinkTestResult` with `status` (`delivered` or `failed`), `duration_ms`, and an optional `error_code` when `status` is `failed`.

| `error_code` | Meaning |
| --- | --- |
| `endpoint` | Destination URL failed validation or was rejected by the installation egress policy |
| `credential` | Stored signing credential could not be loaded |
| `timeout` | Destination did not respond within the 15-second delivery timeout |
| `network` | Connection, DNS, TLS, or network reachability failure before receiving an HTTP response |
| `status` | Destination returned a non-2xx HTTP status code |

### Configuration promotion

Promotion artifacts carry logical scope and name, destination, streams, enabled state, and an opaque `credential_ref`, without local sink, delivery, or secret IDs or raw signing bytes. Supply destination signing secrets through `secret_bindings`, noting that external provider-credential bindings do not apply to sink signing material. An unbound reference blocks apply, existing matching credentials can be reused, unchanged definitions preserve ETags, and removing `credential_ref` removes destination signing material. Queued deliveries, counters, and history remain local.

Promoting sinks requires both configuration authority and the normal sink scope's write permission, sharing endpoint and stream validation with direct API writes. See [configuration promotion](automation.md#configuration-promotion) and [Terraform integration guidance](automation.md#terraform-and-opentofu). For FOCUS datasets, CloudEvents metering, and Stripe meter sinks under `/api/v1/observability/sinks`, see [FinOps](finops.md).

## Audit exports

Use `GET /api/v1/audit/export.csv` or `GET /api/v1/audit/export.jsonl` with the same filters as `GET /api/v1/audit`. Each download includes redacted `before_value` and `after_value` fields when recorded. An export exceeding 10,000 events or 32 MiB returns HTTP 422. Narrow the date range or filters and retry. The [Console audit log](../use/console.md#check-an-unexpected-result) also shows individual diffs.

## Payload capture

Payload capture requires an installation-owner switch (`GET` and `PATCH /api/v1/observability/capture`) and an enabled, installation-owned sink in `json`, `jsonl` or `otlp` format. For `otlp`, only `otlp_logs` accepts captured payloads. List eligible sinks through `GET /api/v1/observability/capture-sinks`, which returns each eligible sink's `export_sink_id`, `name`, and `type`. Manage capture policies through `/api/v1/observability/capture-policies`. Project managers can manage policies for their own projects, whereas route-only policies require installation settings authority. Capture delivery runs best-effort from bounded memory, and `payload_captured` means queued rather than confirmed delivered. By default, captured payloads stay out of PostgreSQL. Capture never writes them to Valkey, durable export staging, logs or trace spans.

To retain redacted payloads for search, individual reads and JSONL export, set `local_retention_enabled` to `true` on the capture policy, configure at least one redactor, and set `local_retention_ttl_seconds` to 60–2592000 seconds (up to 30 days). PostgreSQL stores a separate copy of the selected fields after redaction. Review who has `read_payloads` access to the project before enabling this option. To stop storing new copies, set `local_retention_enabled` to `false` and `local_retention_ttl_seconds` to `null`. Previous copies keep their original expiration times.

Set `expires_at` to an RFC 3339 timestamp to bound how long a policy captures. The API normalizes and returns the deadline in UTC. At that timestamp, each replica stops matching the policy and discards in-flight payloads not yet queued without affecting inference. Expired payloads do not increment `olp_capture_dropped_total`, and records queued before the deadline may still be sent. Expiry never deletes previously delivered records or alters sink retention.

Policies without `expires_at` stay active while enabled. Send `PATCH` with a new `expires_at` timestamp to change the deadline, send `null` to clear it, or omit the field to keep the stored deadline unchanged when toggling or editing other fields. Every `PATCH` records `capture_policy.update` in the audit log, and changing the stored deadline also records `capture_policy.expiry.update`.

### Access to locally retained payloads

Request detail reports `local_payload_available` and `local_payload_expires_at`. Use `GET /api/v1/requests/{request_id}/payload` with `read_payloads` access to the project to retrieve the retained redacted fields. Every successful read records a `request.payload.read` audit event. Missing or expired payloads return HTTP 404, even before background cleanup removes expired copies.

The request list, CSV and JSONL exports and session summary accept two filters for locally retained payloads.

- `has_payload=true` selects requests with an unexpired local copy. Use `false` to select requests without one.
- `search` requires `read_payloads` in addition to `usage`. It accepts up to 200 characters of PostgreSQL web search syntax and matches string values in redacted input, output and tool calls. It cannot be combined with `has_payload=false`.

A search window bounded by `started_after` and `started_before` can span at most 31 days. Supply both bounds when combining `search` with status, error, cache result, operation, provider, model or feedback filters unless the query also specifies `route`, `project_id`, `api_key_id`, `session_id`, `request_id` or `trace_id`. On a session summary, the session ID in the path does not satisfy this query check. For example, a search filtered only by status also needs both time bounds.

`GET /api/v1/requests/export.jsonl` accepts `format=eval_record` (default) or `format=openai_messages`. Including retained payload fields requires `read_payloads` in addition to `usage` and records a `request.payload.read` audit event for each exported request with a retained payload. Callers with `usage` alone, as well as rows with missing or expired payloads, receive metadata-only rows with `payload_available` set to `false`. Narrow the filters if the export exceeds 10,000 requests or 32 MiB uncompressed.

### Publish and refresh redactors

`redact` accepts an ordered array of up to 128 distinct guardrail definition names. Creating a policy, or sending `redact` explicitly in a `PATCH`, resolves each name to its active immutable revision inside the policy's project. A route-only policy resolves definitions in the route's project, and an unassigned route cannot publish redactors. Name matching is case-insensitive inside the project, and missing, ambiguous, inactive, retired, or unsupported definitions are rejected. Only `builtin.regex`, `builtin.pii`, `builtin.secrets`, and `builtin.keywords` are eligible for capture redaction, excluding external, model, webhook, plugin, schema, tool-governance, and masking definitions.

```json
{
  "project_id": "01900000-0000-7000-8000-000000000001",
  "sink": "01900000-0000-7000-8000-000000000002",
  "sample_ratio": "0.05",
  "include": ["input", "output", "tool_calls"],
  "redact": ["customer-pii", "credentials"],
  "max_bytes": 65536
}
```

The read-only `redactor_revisions` array lists each pinned name, guardrail ID, revision ID, revision number, and detector type in execution order without exposing configuration or captured text. Later detector activation, renaming, or retirement leaves existing pins unchanged. Unrelated `PATCH` updates must omit `redact`, while sending the same names explicitly refreshes every pin. Passing `[]` removes redaction, and `null` is rejected. In the console, operators manage ordered selections, inspect pins, and use **Refresh pinned revisions on save**.

Redactor bindings are ordered and linked to immutable revisions by foreign keys. Detector compilation happens when the policy cache reloads outside the inference request path. Invalid or unavailable bindings suppress capture completely and never fall back to unredacted capture.

### Capture behavior and bounds

Selected input reflects the prepared request available to capture, including serving transformations. Capture runs its own independent inspection pass so serving-time redaction never proves capture redaction. Input JSON values and tool argument JSON strings are decoded before inspection and re-serialized after replacements without modifying the caller's request, provider call, or response stream. An empty `redact` list performs **unredacted capture** even when serving guardrails exist. Built-in detectors offer bounded pattern coverage and cannot guarantee catching every secret or personal detail.

Streaming capture reconstructs text and tool arguments by native choice, content block, item, or tool index across Chat Completions, legacy text completions, Responses, Anthropic, Gemini GenerateContent, Bedrock ConverseStream, Mistral FIM, and Cohere Chat. Terminal Responses snapshots deduplicate matching items and drop capture on conflicting snapshots. Completion signals are required, and truncated, malformed, unsupported, or incomplete streams drop the entire capture. Gemini partial-argument extensions, opaque media, and unrecognized output shapes are excluded from capture.

Policy `max_bytes` accepts values from 1 KiB to 1 MiB. Runtime bounds enforce 64 KiB per input field, output, and combined tool calls, 1 MiB per record (or the policy's smaller `max_bytes`), 256 active collectors, 64 queued records, 4 MiB per project per minute, and 4,096 tracked projects, plus JSON nesting depth 64 and 2,048 decoded segments. Redaction shares a 100 ms total deadline bounded further by per-detector timeouts and caller cancellation. Elapsed deadlines are checked cooperatively between detector evaluations rather than preempting an in-progress RE2 call.

Capture always enforces `fail_closed` even when a detector serves with `fail_open`. Invalid spans, missing fields, malformed tool arguments, deadline expiry, or exceeded inspection bounds drop the whole record and increment content-free drop and redaction-failure counters. Final redacted fields must still stay within original bounds, and only the final redacted serialized record can enter the queue. Inference status, response bytes, and usage accounting remain isolated from capture.

Each replica uses four delivery workers and one 64-record queue. A slow upload occupies one worker. Sustained delays can still fill the shared queue and cause drops across destinations. On shutdown, workers have up to ten seconds together to finish pending captures.

Any policy or sink disable, deletion, revision refresh, or other ETag change marks queued records stale. The sender rechecks the active policy, ETag, and owner switch before delivering, with no durable retry queue. Policy caches refresh every five seconds with a 15-second freshness ceiling. Queue and project-budget drops keep best-effort behavior. Monitor `olp_capture_queued_total`, `olp_capture_delivered_total`, `olp_capture_dropped_total`, `olp_capture_failed_total`, and `olp_capture_redaction_failed_total` together.

### Qualification

Unit tests cover capture limits and redaction. The end-to-end capture journey checks policy expiry changes and their audit records. Verify sink delivery and the `capture.delivered` audit event separately. See [capture qualification](../develop/qualification.md#guardrail-and-capture-qualification) for current status and validate other capture flows directly.

## Distributed tracing

Configure outbound tracing through the [runtime tracing variables](configuration.md#runtime-variables) using a full OTLP/HTTP `/v1/traces` endpoint and a private JSON headers file. Start production sampling low (such as `0.01`), remembering that inbound trace acceptance and upstream context propagation are independent toggles. Trace export runs asynchronously. The root request span reports `OK` on success and `ERROR` for HTTP 4xx or 5xx responses, a terminal error class, or client cancellation.

Request and attempt spans use OpenTelemetry GenAI v1.41.0 attributes. When observed, `gen_ai.usage.cache_read.input_tokens` and `gen_ai.usage.cache_creation.input_tokens` count input tokens read from or written to the provider cache. `gen_ai.usage.reasoning.output_tokens` counts reasoning tokens and `gen_ai.response.time_to_first_chunk` measures seconds from each span's request start until the first streaming chunk.

Set `OLP_TRACE_KEEP_ERRORS=true` to retain locally rooted requests ending in an error, including HTTP refusals. Set `OLP_TRACE_KEEP_SLOWER_THAN` to a duration such as `2s` to retain requests exceeding that wall time. Either setting makes the gateway record locally rooted requests that miss the sampling ratio and decide at completion. The upstream sampled flag stays clear for these requests, so a provider that honors it omits its side of the trace. The gateway honors an inbound parent’s sampling decision.

Held traces can use up to 64 spans each, including the request span. Retention holds up to 2,048 spans separately from the 2,048-slot export queue. Head-sampled spans can use the full queue while requests are in flight. Compare the `olp_trace_export_queue_depth` and `olp_trace_export_queue_capacity` gauges on the same replica to see queue usage. The `olp_trace_retention_held_traces` and `olp_trace_retention_held_spans` gauges show how many traces and spans await a retention decision.

`olp_trace_retention_decisions_total` counts held traces by outcome, either `retained` or `discarded`. A policy discard does not increment the export drop counter. `olp_trace_exported_spans_total` counts spans in OTLP export batches that succeeded without error. Inspect `olp_trace_export_dropped_total` by `reason` to distinguish spans lost during export (`export_error`), when either buffer is full (`queue_full`), or beyond the per-trace limit (`trace_limit`).

Both retention settings default to off. To measure their cost on your build,
compare `tracing_off`, `ratio_only` and `retain_errors` against the same
local provider. The benchmark measures successful unary calls. Actual memory
use depends on the number of recorded spans per request.

```sh
go test -run '^$' -bench '^BenchmarkUnaryTraceRetention$' -benchmem -count=5 ./internal/gateway/kernel
```

For local development with Jaeger, start the tracing Compose overlay.

```console
docker compose -f deploy/compose.yaml -f deploy/compose.tracing.yaml up -d
```

A recorded request shows each provider `attempt` as a child. Look at `admission.queue` for time spent waiting for a slot, including the priority class and whether the wait ended in admission, timeout or cancellation. A `cache.lookup` span records the lookup result and reason. Each evaluated guardrail has a `guardrail` span with its definition ID, revision number, phase, action and outcome. Each gateway-dispatched MCP tool call has an `execute_tool` span with the toolset ID and published tool alias.

Open `http://127.0.0.1:16686` to inspect memory-only local traces collected at full sampling, and tear down the stack with the same Compose files and `down`. Never place prompts, tool payloads, raw headers, provider error bodies, or secrets into production traces or incident bundles.

With tracing enabled, request details and the `requests` and `attempts` export streams include the lowercase hex `trace_id`, even for unsampled requests. Contextual JSON logs include the active `trace_id` and `span_id`. The request span and contextual logs use the durable request ID from request history. On the terminal `inference request` log, `request_id` is the ID returned to the caller and `accounting_id` identifies the request row. These IDs differ when the gateway echoes a caller-supplied request ID.

Set **Trace URL template** in Settings to an HTTPS URL such as `https://traces.example.org/trace/{trace_id}`. The request detail includes the resulting URL, which opens the trace viewer in a new tab. Leave the template empty to display the ID as text. Your trace backend can only display traces it received.

## Inbound OTLP trace ingestion

The inference gateway exposes `POST /v1/traces` (`internal/gateway/traces`) so agent runtimes and instrumented applications can send content-free OTLP trace batches directly into OLP for correlation with agent runs and downstream export.

Callers authenticate with `Authorization: Bearer <api_key>` or `X-Api-Key: <api_key>` using a project-owned API key granted the `traces_write` scope for that project. Keys lacking `traces_write`, unassigned keys, or keys forbidden for the project receive HTTP 401 or 403. Ingestion requires both PostgreSQL and the Valkey limiter, returning HTTP 503 when either store is unavailable. In addition to the key's and budget group's configured RPM and concurrency limits, OLP enforces a built-in per-key ingestion cap of 60 requests per minute (returning HTTP 429 when exceeded).

Send an OTLP `ExportTraceServiceRequest` with `Content-Type: application/x-protobuf` or `Content-Type: application/json`. Both accept uncompressed bodies or a single compression encoding (`gzip`, `x-gzip`, `deflate`, `br` or `zstd`). In OTLP/HTTP JSON, encode `traceId`, `spanId`, and any `parentSpanId` as hex strings. Success responses and `google.rpc.Status` errors use the request’s supported content type.

Decoded bodies are capped at 4 MiB (HTTP 413 when exceeded) and batches at 2,048 spans (HTTP 400 when exceeded). Each span must carry a non-zero 16-byte `trace_id`, a non-zero 8-byte `span_id`, either an empty or 8-byte `parent_span_id`, and `end_time_unix_nano >= start_time_unix_nano`, with at most 32 allowlisted attributes and string values of at most 256 bytes.

OLP drops every attribute outside its content-free allowlist so prompts, outputs, and arbitrary tags are never stored.

| Allowlisted span attribute | Stored handling |
| --- | --- |
| `olp.run_id` | UUID correlated to `olp.agent_runs` only when the run belongs to the same project, API key, and principal digest |
| `olp.attempt_id` | UUID correlated to `olp.agent_steps.dispatch_id` only when its parent run belongs to the same project, API key, and principal digest |
| `gen_ai.operation.name` | Normalized into span category `chat`, `embeddings`, `text_completion`, `execute_tool`, `invoke_agent`, `create_agent`, or `other` |
| `gen_ai.usage.input_tokens` | Non-negative integer input token count |
| `gen_ai.usage.output_tokens` | Non-negative integer output token count |
| `http.response.status_code` | HTTP status integer between 100 and 599 |

Accepted spans insert idempotently into `olp.trace_spans` deduplicated by `(project_id, api_key_id, principal_digest, trace_id, span_id)`. Retained spans expire after `retention.requests_days` (default 30 days) and can be streamed to external backends through the `trace_spans` stream on `/api/v1/observability/sinks` or `/api/v1/sinks`.

| Ingestion metric | Type | Meaning |
| --- | --- | --- |
| `olp_trace_ingest_requests_total` | Counter | Batches by `outcome` (`accepted`, `unauthenticated`, `forbidden`, `rate_limited`, `invalid`, `too_large`, `unsupported_media_type`, or `unavailable`) |
| `olp_trace_ingest_spans_total` | Counter | Spans by `outcome` (`accepted`, `deduplicated`, or `rejected`) |
| `olp_trace_ingest_duration_seconds` | Histogram | Time spent handling inbound trace requests, in seconds |

## Request history, trace waterfall, and session APIs

The management API exposes project-scoped read endpoints under the `usage` scope for inspecting request history, unified trace waterfalls, and session rollups.

### Request list versus request detail projection

`GET /api/v1/requests` returns paginated `RequestListItem` rows (`RequestListResponse`), whereas `GET /api/v1/requests/{request_id}` returns `RequestDetailResponse` with a full `RequestSummary` header plus attempt timelines.

| Schema | Endpoint | Contract |
| --- | --- | --- |
| `RequestListItem` | `GET /api/v1/requests` (and `TraceResponse.requests`) | Lean list projection that includes `trace_id`, `session_id`, `cache_result`, token, cost, and feedback counters, and omits `attribution`, `guardrail_decisions`, and `container_sessions` |
| `RequestSummary` | `GET /api/v1/requests/{request_id}` | Full request header extending `RequestListItem` with `attribution`, `guardrail_decisions`, and `container_sessions` |

Callers that need `attribution`, `guardrail_decisions`, or `container_sessions` must fetch `GET /api/v1/requests/{request_id}` rather than expecting those fields on list rows.

### Filtering by response cache result

`GET /api/v1/requests`, `GET /api/v1/requests/export.csv`, `GET /api/v1/requests/export.jsonl`, and `GET /api/v1/sessions/{session_id}/summary` accept the optional `cache_result` query parameter:

| `cache_result` value | Matches |
| --- | --- |
| `hit` | Exact response cache hits |
| `semantic-hit` | Semantic response cache hits |
| `miss` | Response cache misses |
| `bypass` | Requests that bypassed response caching |
| `any_hit` | Either exact (`hit`) or semantic (`semantic-hit`) cache hits |

### Unified trace waterfall (`GET /api/v1/traces/{trace_id}`)

`GET /api/v1/traces/{trace_id}` requires the `usage` scope and accepts a 32-character hex `trace_id` path parameter plus an optional `project_id` query parameter to narrow results to one authorized project. It returns `TraceResponse` combining correlated gateway requests and ingested OTLP spans for the trace:

| Field | Description |
| --- | --- |
| `trace_id`, `trace_url` | Lowercase 32-hex trace ID and optional external viewer URL built from **Trace URL template** |
| `requests` | Correlated gateway `RequestListItem` rows, bounded by `request_limit` (default `200`) |
| `spans` | Ingested OTLP `TraceSpanItem` rows, bounded by `span_limit` (default `500`) |
| `totals` | Server-computed `TraceTotals` (`request_count`, `span_count`, `error_count`, `total_duration_ms`, `input_tokens`, `output_tokens`, `cached_input_tokens`, `estimated_cost`, `charge`, `currency`, `unpriced`) calculated across the full authorized trace |
| `requests_truncated`, `spans_truncated` | Boolean flags set to `true` when matching requests exceed `request_limit` (200) or spans exceed `span_limit` (500) |
| `request_limit`, `span_limit` | Effective bounds applied to `requests` and `spans` |

### Session summary rollup (`GET /api/v1/sessions/{session_id}/summary`)

`GET /api/v1/sessions/{session_id}/summary` requires the `usage` scope and aggregates all matching requests for one `session_id` within the caller's authorized projects. The path determines the session. Use the same [payload filters](#access-to-locally-retained-payloads) and request filters as `GET /api/v1/requests` (`route`, `provider_id`, `model`, `api_key_id`, `operation`, `status_code`, `status_class`, `error_class`, `started_after`, `started_before`, `project_id`, `attribution_key`, `attribution_value`, `attribution`, `attribution_match`, `cache_result`, `request_id`, `trace_id`, `has_feedback`, `feedback_min`, `feedback_max`, `guardrail_id`, and `guardrail_outcome`).

`SessionSummaryResponse` returns `session_id`, `request_count`, `error_count`, `total_latency_ms`, `avg_latency_ms`, `max_latency_ms`, `wall_duration_ms`, `first_started_at`, `last_completed_at`, `input_tokens`, `output_tokens`, `cached_input_tokens`, `cache_write_input_tokens`, `estimated_cost`, `charge`, `currency`, and `unpriced_count`.

## Business metrics

For budget incidents, correlate these metrics with
[`GET /api/v1/health/ready`](operations.md#accounting-delivery-and-shutdown).
A healthy consumer and zero backlog describe delivery now. Check
`cost_admission`, `cost_gap_window` and `cost_gap_until` for earlier loss
that still affects admission.

Outbound trace spans carry the OpenTelemetry GenAI attributes for operation, provider, requested model (the route slug), response model, token usage, and finish reasons at the schema version documented in the [configuration reference](configuration.md#runtime-variables). Content stays out of trace spans, while payload-capture policies targeting OTLP send captured data as separate OTLP log records.

Prometheus scrapes on private port 9090 expose bounded process-local business series (`internal/platform/telemetry/business.go`). Opt in to `project`, `key`, or `end_user` tenant labels through `OLP_METRICS_TENANT_LABELS`. Active sample series stay bounded by `OLP_METRICS_SERIES_CAP` (default 20,000, where each histogram counts its buckets plus three series), refusing new series once full and incrementing `olp_metrics_series_overflow_total`. Cost series approximate the exact-decimal ledger stored in PostgreSQL and must not replace accounting totals.

Scrape `/metrics` with `Accept: application/openmetrics-text` to receive trace exemplars on `olp_request_duration_seconds`, `olp_attempt_duration_seconds`, and `olp_time_to_first_token_seconds`. A sampled observation supplies a `trace_id` for opening that trace from a latency panel. Unsampled requests contribute to the histogram without attaching a trace ID. Classic text and protobuf scrapes carry the same duration samples without exemplars.

| Metric | Type | Labels | Purpose |
| --- | --- | --- | --- |
| `olp_requests_total` | Counter | `route`, `operation`, `status_class`, `error_kind` (plus opt-in tenant labels) | Completed requests, including refusals before dispatch |
| `olp_request_duration_seconds` | Histogram | `route`, `outcome` | Request wall time, including streaming, queue wait and fallback |
| `olp_attempts_total` | Counter | `route`, `provider_kind`, `outcome_class`, `upstream_status_class` (plus opt-in tenant labels) | Upstream attempts including retries and fallback |
| `olp_attempt_duration_seconds` | Histogram | `route`, `provider_kind`, `outcome_class` | Wall time of individual attempts |
| `olp_gateway_overhead_seconds` | Histogram | `route` | Time outside upstream attempts and admission queue waits for requests that dispatched |
| `olp_tokens_total` | Counter | `route`, `provider_kind`, `direction` (plus opt-in tenant labels) | Observed provider attempt tokens (`input` or `output`), omitting unknown usage |
| `olp_token_breakdown_total` | Counter | `route`, `provider_kind`, `kind` (plus opt-in tenant labels) | Observed provider attempt token subsets (`cache_read`, `cache_creation`, or `reasoning`), emitted only when positive; subsets of `olp_tokens_total` |
| `olp_reasoning_state_dropped_total` | Counter | `route`, `reason` (plus opt-in tenant labels) | [Translated reasoning state](../use/compatibility.md#reasoning-across-turns) lost during replay or delivery, including after stream headers were sent |
| `olp_cost_total` | Counter | `route`, `currency` (plus opt-in tenant labels) | Approximate process-local cost from pinned attempt prices |
| `olp_time_to_first_token_seconds` | Histogram | `route` (plus opt-in tenant labels) | Time to first meaningful streaming output token, with trace exemplars on sampled OpenMetrics observations |
| `olp_output_tokens_per_second` | Histogram | `route` (plus opt-in tenant labels) | Observed streaming output throughput after first meaningful output |
| `olp_guardrail_decisions_total` | Counter | `route`, `phase`, `action`, `outcome` (plus opt-in tenant labels) | Guardrail evaluations by phase, action, and outcome |
| `olp_guardrail_duration_seconds` | Histogram | `route`, `phase`, `action`, `outcome` (plus opt-in tenant labels) | Guardrail evaluation latency by phase, action, and outcome |
| `olp_cache_requests_total` | Counter | `route`, `result` (plus opt-in tenant labels) | Response cache lookup counts by result |
| `olp_cache_bytes_stored_total` | Counter | `route` (plus opt-in tenant labels) | Response payload bytes written to the response cache |
| `olp_cache_errors_total` | Counter | `route` (plus opt-in tenant labels) | Response cache operations that encountered backend failures |
| `olp_cache_writes_dropped_total` | Counter | `route` (plus opt-in tenant labels) | Eligible writes skipped when all eight background slots are busy or the gateway is shutting down |
| `olp_metrics_series_active` | Gauge | None | Business metric sample series currently admitted under `OLP_METRICS_SERIES_CAP` |
| `olp_metrics_series_overflow_total` | Counter | None | Observations refused because admitting new series would exceed the series cap |

Request and overhead series count caller traffic. Internal work such as a shadow request contributes its provider attempts. A request refused before route resolution has an empty `route`. Client disconnects count as `4xx` and successful WebSocket upgrades as `2xx`. The `error_kind` label is empty on success. Failures use `client`, `auth`, `limit`, `budget`, `guardrail`, `upstream`, `timeout`, `cancelled` or `internal`. An attempt with no upstream response has an empty `upstream_status_class`. Cache replays and refused target reservations create no upstream attempt sample.

With 50 routes reporting both request outcomes, the request histogram uses 50 × 2 × 15 = 1,500 series. Three provider kinds with one attempt outcome per route use another 50 × 3 × 15 = 2,250 series. Each additional attempt outcome consumes another 15 per route and provider kind that observes it. Overhead costs 50 × 13 = 650 series. These three histograms omit tenant labels.

The Grafana route panels aggregate rates across replicas. Availability is the fraction of all completed requests that succeeded, including client errors and cancellations in the denominator. To alert on availability, set `monitoring.rules.slo.availability.enabled` in the Helm values. The `objective` is the desired success fraction, default 0.999. Fast burn fires above 14.4 times the allowed failure fraction over both 1h and 5m, slow burn above 6 times over both 6h and 30m. Set `monitoring.rules.slo.latency.enabled` to alert when a route's 5m latency quantile stays above its objective for 5m. The default `quantile` is 0.95 and the default `seconds` is 5. Both require `monitoring.enabled` and `monitoring.rules.enabled`.

### Operational metrics

Managed export, notification, and pending FOCUS dataset metrics report shared database state. Take the maximum across replicas of the same installation for each set of metric labels before adding counts across sinks. For process-local counters, take the rate on each replica before summing. Sum queue depths and connection counts for fleet totals. To find a saturated replica, take the maximum of the per-replica usage ratios.

| Metric | Type | Labels | Purpose |
| --- | --- | --- | --- |
| `olp_export_lag_seconds` | Gauge | `sink`, `stream` | Age in seconds of the oldest undelivered export record per sink and stream |
| `olp_export_deliveries_total` | Counter | `sink`, `outcome` | Durable export records `delivered` or `failed` per sink |
| `olp_export_gap_total` | Counter | `sink` | Export records expired by retention before a sink delivered them |
| `olp_export_pending` | Gauge | None | Total export records currently awaiting delivery across sinks |
| `olp_export_delivery_attempts_total` | Counter | None | Process-local export delivery attempts claimed by this worker |
| `olp_export_delivery_failed_total` | Counter | None | Process-local export delivery attempts that failed in this worker |
| `olp_managed_export_pending` | Gauge | `sink` | Records awaiting delivery for each `/api/v1/sinks` sink |
| `olp_managed_export_lag_seconds` | Gauge | `sink` | Age in seconds of the oldest unexpired pending export for a stream still selected by an enabled sink |
| `olp_managed_export_deliveries_total` | Counter | `sink`, `outcome` | Managed export deliveries recorded as `delivered`, `failed`, or `expired` |
| `olp_notification_deliveries` | Gauge | `status` | Notification deliveries currently `pending`, `delivered`, `failed`, or `cancelled` |
| `olp_notification_deliveries_oldest_pending_age_seconds` | Gauge | None | Age in seconds of the oldest retryable notification delivery for enabled rules and destinations |
| `olp_focus_pending_datasets` | Gauge | `sink` | FOCUS datasets awaiting initial delivery or restatement per sink |
| `olp_focus_dataset_deliveries_total` | Counter | `sink`, `outcome` | Process-local FOCUS dataset deliveries (`delivered` or `failed`) per sink |
| `olp_capture_queued_total` | Counter | None | Payload captures accepted into the process-local memory queue |
| `olp_capture_delivered_total` | Counter | None | Payload captures successfully delivered to their sink |
| `olp_capture_dropped_total` | Counter | None | Payload captures dropped due to memory, rate, or staleness bounds, or client opt-out |
| `olp_capture_dropped_by_reason_total` | Counter | `reason` | Dropped captures by cause (`redaction_unavailable`, `redaction_failed`, `collector_limit`, `too_large`, `budget_exceeded`, `queue_full`, `spoiled`, `empty`, `stale`, or `client_opt_out`) |
| `olp_capture_queue_depth` | Gauge | None | Captures waiting in the local delivery queue |
| `olp_capture_active_collectors` | Gauge | None | Active payload collectors on this replica |
| `olp_capture_failed_total` | Counter | None | Payload capture sink deliveries that failed |
| `olp_capture_redaction_failed_total` | Counter | None | Payload captures refused because redaction could not complete safely |
| `olp_admission_queue_depth` | Gauge | `class` | Inference requests waiting in the admission queue by priority class (`critical`, `high`, `normal`, `low`) |
| `olp_admission_queue_wait_seconds` | Summary | `class` | Time admitted requests spent waiting in the admission queue by priority class |
| `olp_admission_queue_rejections_total` | Counter | `class` | Queued inference requests refused because their queue timeout, route deadline, or caller context expired |
| `olp_shadow_requests_total` | Counter | `outcome` | Mirrored shadow attempts `mirrored` or `dropped` because the shadow pool was full |
| `olp_code_beta_refusals_total` | Counter | `profile`, `beta` | Newly refused `Anthropic-Beta` header tokens recorded by the code-mode beta guard (`beta` is the managed beta token name or `other` for unknown passthrough tokens) |
| `olp_code_beta_suppressed_active` | Gauge | None | Active non-expired suppressed `Anthropic-Beta` token entries in the process-local code-mode beta guard cache |
| `olp_db_lock_wait_seconds` | Histogram | `kind`, `outcome` | Time to acquire an advisory lock set or a planned row lock, including failed waits |
| `olp_management_transaction_duration_seconds` | Histogram | `command`, `outcome` | Transaction time through commit or rollback, including preflights |
| `olp_db_sessions` | Gauge | `kind`, `purpose` | Dedicated runtime listeners and detached maintenance, reconciliation, refresh and discard sessions outside the pool |
| `olp_db_pool_connections` | Gauge | `pool`, `state` | Connections currently `acquired`, `idle`, or `constructing` |
| `olp_db_pool_max_connections` | Gauge | `pool` | Connection limit for this replica's pool |
| `olp_db_pool_acquire_count_total` | Counter | `pool` | Successful connection acquisitions |
| `olp_db_pool_empty_acquire_count_total` | Counter | `pool` | Successful acquisitions that waited for a connection |
| `olp_db_pool_acquire_duration_seconds_total` | Counter | `pool` | Total seconds spent acquiring connections |
| `olp_build_info` | Gauge | `version`, `mode`, `region`, `go_version` | Constant 1 identifying the running build and process |

#### Readiness and runtime metrics

The private `/health/ready` and `/metrics` responses include `X-Olp-Observability-Snapshot-Age-Seconds` and `X-Olp-Observability-Snapshot-Fresh` for their respective snapshots. The age is `unknown` before the first successful refresh and the corresponding age gauge reports `+Inf`. Freshness is `1` only when the latest refresh succeeded and is at most 30 seconds old. A failed refresh sets freshness to `0` immediately. Readiness returns HTTP 503 without a fresh snapshot. Metrics retain the last successful snapshot alongside live process metrics.

| Metric | Type | Labels | Purpose |
| --- | --- | --- | --- |
| `olp_ready` | Gauge | None | `1` when the process satisfies the HTTP `/health/ready` contract, `0` when unready |
| `olp_observability_readiness_snapshot_age_seconds` | Gauge | None | Age in seconds of the last successful readiness snapshot |
| `olp_observability_readiness_snapshot_fresh` | Gauge | None | `1` when the readiness snapshot is within its freshness window, `0` otherwise |
| `olp_observability_metrics_snapshot_age_seconds` | Gauge | None | Age in seconds of the last successful metrics snapshot |
| `olp_observability_metrics_snapshot_fresh` | Gauge | None | `1` when the metrics snapshot is within its freshness window, `0` otherwise |
| `olp_runtime_generation` | Gauge | None | Current immutable runtime generation installed on this replica (`0` if none is loaded) |
| `olp_runtime_desired_generation` | Gauge | None | Latest observed desired runtime generation from PostgreSQL |
| `olp_api_key_authority_age_seconds` | Gauge | None | Seconds since the current API-key authority read began (`+Inf` before the first successful read; admissions fail closed at 60 seconds) |
| `olp_provider_transports_ready` | Gauge | None | `1` when a runtime generation is loaded and all pinned providers have valid transports, `0` when any pinned provider transport is unusable (degraded while `/health/ready` stays HTTP 200) |
| `olp_provider_metrics_complete` | Gauge | None | `1` when provider health metric collection completed without truncation or query failure, `0` otherwise |
| `olp_provider_metrics_emitted` | Gauge | None | Number of providers emitted in the current metrics snapshot |

#### HTTP admission and limits metrics

| Metric | Type | Labels | Purpose |
| --- | --- | --- | --- |
| `olp_http_admission_capacity` | Gauge | `surface` | Configured process-local HTTP request admission capacity per surface (`inference` or `management`) |
| `olp_http_admitted_requests` | Gauge | `surface` | Current process-local admitted HTTP requests whose responses have not completed, per surface (`inference` or `management`) |
| `olp_http_admission_rejections_total` | Counter | `surface` | HTTP requests rejected because the process-local admission pool was full, per surface (`inference` or `management`) |
| `olp_distributed_limiter_available` | Gauge | None | `1` when a healthy Valkey distributed limiter connection is installed, `0` otherwise |
| `olp_limits_fail_open_total` | Counter | None | Rate- or concurrency-limited requests admitted without a lease under the fail-open outage policy |
| `olp_key_budget_rejections_total` | Counter | `window` | Hard budget rejections and soft cost exhaustion events when a cost budget (`daily`, `weekly`, or `monthly`) was exhausted or could not hold the request's estimated cost |
| `olp_key_budget_throttled_total` | Counter | `window` | Requests admitted under a throttled cost budget (`daily`, `weekly`, `monthly`, or `total`) after cost exhaustion in `throttle` enforcement mode |
| `olp_open_target_circuits` | Gauge | None | Number of upstream target circuits currently open or half-open |

#### Media spool and reconciliation metrics

| Metric | Type | Labels | Purpose |
| --- | --- | --- | --- |
| `olp_media_reconciliation_pending` | Gauge | None | Metadata-only media jobs awaiting reconciliation |
| `olp_media_reconciliation_stale` | Gauge | None | Media reconciliation jobs past their grace period |
| `olp_media_reconciliation_failed` | Gauge | None | Media jobs whose latest autonomous reconciliation attempt failed |
| `olp_media_reconciliation_gaps_total` | Counter | None | Upstream media side effects that could not be durably recorded |
| `olp_media_spool_capacity_bytes` | Gauge | None | Configured capacity in bytes of the private local media spool (omitted when no spool is configured) |
| `olp_media_spool_used_bytes` | Gauge | None | Bytes currently reserved in the private local media spool (omitted when no spool is configured) |

#### Async worker plane metrics

| Metric | Type | Labels | Purpose |
| --- | --- | --- | --- |
| `olp_async_worker_observability_available` | Gauge | None | `1` when all PostgreSQL-backed asynchronous worker summaries were available, `0` otherwise |
| `olp_async_plane_current` | Gauge | None | `1` when every replicated worker responsibility has a current successful checkpoint, `0` otherwise |
| `olp_async_plane_drained` | Gauge | None | `1` when request-metadata backlogs are drained, `0` otherwise |
| `olp_async_plane_healthy` | Gauge | None | `1` when the asynchronous plane is both current and drained, `0` otherwise |
| `olp_async_plane_last_progress_timestamp_seconds` | Gauge | None | Unix timestamp in seconds of the latest durable worker progress across tasks |
| `olp_worker_task_healthy` | Gauge | `task` | `1` when a fixed worker responsibility has a current successful checkpoint, `0` otherwise |
| `olp_worker_task_heartbeat_age_seconds` | Gauge | `task` | Age in seconds of the latest checkpoint for a fixed worker responsibility (`+Inf` if never recorded) |
| `olp_worker_task_last_success_age_seconds` | Gauge | `task` | Age in seconds of the latest successful checkpoint for a fixed worker responsibility (`+Inf` if never succeeded) |
| `olp_worker_task_runs_total` | Counter | `task`, `outcome` | Durable checkpoint outcomes (`success`, `failure`, or `skipped`) across all worker replicas per task |

#### Request metadata pipeline metrics

| Metric | Type | Labels | Purpose |
| --- | --- | --- | --- |
| `olp_request_metadata_events_dropped_total` | Counter | None | Metadata events dropped from the process-local bounded buffer |
| `olp_request_metadata_events_abandoned_total` | Counter | None | Accepted metadata events abandoned during shutdown or writer failure |
| `olp_request_metadata_events_pending` | Gauge | None | Accepted metadata events not yet written to the Valkey stream |
| `olp_request_metadata_stream_retrying` | Gauge | None | `1` when the local metadata writer is retrying Valkey, `0` otherwise |
| `olp_request_metadata_persistence_available` | Gauge | None | `1` when a request metadata sink is active, `0` otherwise |
| `olp_request_metadata_consumer_pending_events` | Gauge | None | Delivered request metadata stream events awaiting consumer acknowledgement |
| `olp_request_metadata_consumer_lag_events` | Gauge | None | Request metadata stream events not yet delivered to the persistence consumer |
| `olp_request_metadata_consumer_heartbeat_age_seconds` | Gauge | None | Age in seconds of the last durable metadata consumer checkpoint (`+Inf` if unavailable) |
| `olp_request_metadata_consumer_healthy` | Gauge | None | `1` when the durable metadata consumer is current and fully drained, `0` otherwise |
| `olp_request_metadata_consumer_stale` | Gauge | None | `1` when the durable metadata consumer missed its heartbeat threshold, `0` otherwise |
| `olp_request_metadata_consumer_oldest_pending_age_seconds` | Gauge | None | Age in seconds of the oldest delivered metadata entry awaiting acknowledgement |
| `olp_request_metadata_gateway_open_epochs` | Gauge | None | Gateway process epochs still emitting metadata checkpoints |
| `olp_request_metadata_gateway_unresolved_epochs` | Gauge | None | Unclean gateway epochs awaiting operator acknowledgement |
| `olp_request_metadata_historical_uncertain_gaps` | Gauge | None | Retained exactness gaps across raw and hourly metadata evidence |
| `olp_request_metadata_gateway_unresolved_event_lower_bound` | Gauge | None | Last durable in-flight event lower bound across unresolved gateway epochs |
| `olp_request_metadata_loss_reported_total` | Counter | `kind` | Local buffer loss durably reported by gateway checkpoints (`events`, `dropped`, or `abandoned`) |
| `olp_request_metadata_events_reclaimed_total` | Counter | None | Metadata stream entries transferred from stale consumer ownership |
| `olp_request_metadata_events_recovered_total` | Counter | None | Pending metadata entries durably resolved by a recovery pass |
| `olp_request_metadata_persistence_duplicates_total` | Counter | None | Duplicate metadata persistence outcomes accepted idempotently |
| `olp_request_metadata_events_processed_total` | Counter | None | Stream metadata entries durably resolved by the replicated consumer group |

#### Operational rollups

| Metric | Type | Labels | Purpose |
| --- | --- | --- | --- |
| `olp_operational_metrics_available` | Gauge | None | `1` when the PostgreSQL operational rollup query succeeded, `0` otherwise |
| `olp_requests_5m` | Gauge | None | Metadata requests observed during the trailing five minutes |
| `olp_request_success_ratio_5m` | Gauge | None | Successful request ratio during the trailing five minutes (`1.0` when idle) |
| `olp_request_latency_seconds` | Gauge | `quantile` | Request latency quantiles (`0.95`, `0.99`) during the trailing five minutes |
| `olp_upstream_cancellations_5m` | Gauge | None | Cancelled upstream attempts during the trailing five minutes |
| `olp_provider_health` | Gauge | `provider_id`, `provider_name`, `provider_kind`, `status` | Constant `1` classifying each provider's health over the trailing fifteen minutes |
| `olp_provider_attempts_15m` | Gauge | `provider_id`, `provider_kind` | Number of sampled provider attempts in the trailing fifteen minutes |
| `olp_provider_success_ratio_15m` | Gauge | `provider_id`, `provider_kind` | Provider attempt success ratio over the trailing fifteen minutes (emitted when attempts > 0) |
| `olp_provider_latency_seconds_15m` | Gauge | `provider_id`, `provider_kind` | Provider average attempt latency in seconds over the trailing fifteen minutes (emitted when attempts > 0) |
| `olp_billing_imports_total` | Counter | `provider`, `outcome` | Process-local provider billing imports by provider ID and outcome (`success` or error code) |
| `olp_billing_capture_rate` | Gauge | `provider` | Attributed-to-invoiced spend ratio per provider ID over the last 7 closed covered days |

The bundled [Grafana dashboard](../../deploy/monitoring/grafana-dashboard.json) covers availability, worker health, metadata completeness, and export lag and gaps. It also shows gateway overhead and attempt latency, guardrails and cache results, trace export and ingestion, capture drops by reason, admission queues and shadow traffic, managed export and notification backlogs, pending FOCUS datasets, and database pool usage.

The Helm PrometheusRule warns on trace export drops, capture redaction failures (`redaction_unavailable` or `redaction_failed`), and database pools that stay at least 90% acquired for five minutes. Gateway rules also warn on admission queue rejections. Worker rules check delivery failures and pending exports per managed sink, and the age of the oldest retryable notification for enabled rules and destinations. Under `monitoring.rules`, `traceExportDroppedThreshold` defaults to zero spans in ten minutes and `notificationPendingAgeSecondsThreshold` defaults to 600 seconds. See [Metric aggregation and incidents](operations.md#metric-aggregation-and-incidents) for multi-replica aggregation rules.

## Notifications

Open the bell in the console header or go to **Notifications → Alerts** to review findings visible to your account. Filter by status or event, inspect the evidence, then resolve or dismiss a finding. Reopen it if needed. A signal recovery automatically resolves an open incident.

Rules can run with **In-app only** selected. Omit `destination_id` on creation or set it to `null` when editing a rule to stop external notifications. An enabled webhook, Slack, Teams, Discord, PagerDuty or SMTP email destination also receives outbound deliveries. Defaults cover provider error rate, route latency, model retirement and daily project spend spikes where there is room within the 1,000-rule limit on evaluated and `key.rotated` rules. Adjust or disable them in **Notifications → Rules**.

Use `GET /api/v1/notifications/alerts` with optional `status`, `event` and `project_id` filters. `GET /api/v1/notifications/alerts/count` returns the visible open count. To triage, send `PATCH /api/v1/notifications/alerts/{alert_finding_id}` with `{"status":"resolved"}`, `{"status":"dismissed"}` or `{"status":"open"}`. Include the current ETag in `If-Match` to detect concurrent changes. The API records triage actions in the audit log.

Destination secrets are sealed and write-only, and changing a destination URL requires explicit credential replacement or removal. Webhooks time out after five seconds, typed chat and incident channels time out after fifteen seconds, and PagerDuty must respond with HTTP 202. Email requires SMTPS or STARTTLS. HTTP deliveries follow the provider egress policy and record `redirect` when they hit the redirect limit. Email uses quoted-printable text, and SMTP errors record `smtp_4xx` or `smtp_5xx`.

Use **Send test** on a saved, enabled webhook or email destination (or `POST /api/v1/notifications/destinations/{notification_destination_id}/tests/{action_id}`) to verify connectivity without triggering a rule. Testing uses the same permissions as editing the destination, records results and audit entries separately from incident delivery history, and allows three new tests per minute per destination. When the console displays **Result pending**, it polls `GET .../tests/{action_id}` with the original action UUID, and replaying the `POST` with the same UUID avoids sending a duplicate message. **Delivery unconfirmed** indicates the receiver may already have accepted the test, so starting a fresh test can send a second message.

Rules subscribe to immutable events defined in the [OpenAPI contract](../../management/management.json), which owns all event schemas and defaults. Project-scoped events require project manager authority and matching ownership of the subject and any attached destination, while installation-wide events require `settings` authority. Missing fresh measurements evaluate as `UNKNOWN` rather than recovery. Budget threshold alerts fire once per calendar window, and budget delivery evidence freezes the subject, window, and measured amounts at enqueue time so editing a rule cannot relabel retries. Key expiry reminders deduplicate by rule, key, reason, and date and cancel superseded pending reminders. Retired unused grants never emit lapse notifications.

For `report.spend`, choose `daily` (the default), `weekly` or `monthly` in
`configuration.period`. The worker reports the most recently completed UTC
period whose end falls after the rule was created. Weeks start on Monday,
independent of the budget time zone. Each rule has its own delivery key for
the period, even when two rules share a destination. The payload includes
the summary and breakdowns by project, route and API key.

A `spend.spike` rule requires a project and compares the most recent complete UTC day of priced spend against the mean of complete priced days inside its trailing `baseline_days` window (default 14). It fires once per rule and day only when at least `minimum_history_days` days qualify (default 7) and the day clears both `increase_percent` (default `50`) and `minimum_increase` in the pricing currency (default `10`). Days with unpriced or incomplete usage never count as zero, and incompletely priced days re-evaluate on later worker passes instead of firing early. Any day overlapping a request-metadata ingestion gap is excluded from the baseline mean and cannot trigger a spike alert. The payload freezes actual spend, baseline, increase, and a relative `usage_path` for that project and day. Spike rules only notify and never modify budgets or block traffic.

Webhook requests carry HMAC-SHA256 signatures over exact body bytes in `X-OLP-Signature: sha256=<hex>`. Payloads remain metadata-only, and failure records keep safe error categories without response bodies, URLs, or secrets. Disabling a rule or destination pauses unsent deliveries. Grant-lapse notifications identify the affected credential version, slots, and observed principal without exposing token material or refresh errors.

Example payload for creating a `budget.threshold` rule through `POST /api/v1/notifications/rules`.

```json
{
  "name": "API key 80 percent monthly warning",
  "project_id": "01900000-0000-7000-8000-000000000001",
  "event": "budget.threshold",
  "subject_kind": "api_key",
  "subject_id": "01900000-0000-7000-8000-000000000020",
  "window_kind": "month",
  "threshold_percent": 80,
  "destination_id": "01900000-0000-7000-8000-000000000010",
  "enabled": true
}
```

Example payload for creating a project-scoped `route.latency` rule through `POST /api/v1/notifications/rules`.

```json
{
  "name": "Chat route p95 TTFT alert",
  "project_id": "01900000-0000-7000-8000-000000000001",
  "event": "route.latency",
  "destination_id": "01900000-0000-7000-8000-000000000010",
  "enabled": true,
  "configuration": {
    "metric": "ttft",
    "window_seconds": 300,
    "minimum_samples": 20,
    "threshold": "1500",
    "recovery_threshold": "1000",
    "cooldown_seconds": 900
  }
}
```

During planned maintenance, edit a project-scoped `route.latency` webhook rule via `PATCH /api/v1/notifications/rules/{notification_rule_id}` (optionally sending the current `ETag` in `If-Match` to detect concurrent edits) or the **Notification silence** controls in the console to configure a UTC silence window. The start instant is inclusive and the end instant is exclusive, and sending `{"silence": null}` cancels a scheduled or active silence early.

```json
{
  "silence": {
    "starts_at": "2026-11-28T02:00:00Z",
    "ends_at": "2026-11-28T04:00:00Z"
  }
}
```

Silenced rules continue evaluating measurements in the background. New triggers and cooldown repeats are suppressed during the window, whereas already queued deliveries and recoveries for previously announced incidents still send. Once the silence expires, a fresh breaching measurement announces any incident still open, while incidents that opened and recovered strictly inside the silence send neither a trigger nor a recovery.

Notifications depend on Valkey only for limiter-backed signals. Monitor `notification_delivery` task checkpoints and delivery status counts to track live delivery health.

| Event | Fires when |
| --- | --- |
| `budget.threshold` | An `api_key`, `budget_group`, `installation`, `organization`, or `project` budget reaches or exceeds a configured percentage (1 to 100) of its effective daily, weekly, or monthly cost or charge budget, including active increases and rollover credit |
| `budget.exhausted` | A key, group, installation, project, organization, or end-user budget reaches its effective cost or charge cap, including named tiers, rollover credit and applicable increases. This covers calendar, custom-duration and lifetime windows |
| `key.expiring` | An API key approaches expiry or its rotation interval within the configured `lead_time_seconds` (default 86,400) |
| `key.rotated` | A due `auto_rotate` API key is rotated |
| `provider.grant.lapsed` | An active enrolled provider grant lapses and can no longer refresh its access token |
| `provider.circuit.open` | Fleet-shared health ([fleet health](../use/routing.md#explain-and-observe)) opens a provider's circuit |
| `provider.circuit.closed` | Fleet-shared health closes a previously opened provider circuit |
| `provider.error_rate` | A provider's failure ratio meets or exceeds `threshold` (default `0.1`) over `window_seconds` (default 300) with at least `minimum_samples` (default 20) |
| `route.latency` | A route's p95 total latency (`latency`) or time to first token (`ttft`) in milliseconds meets or exceeds `threshold` (default `1000`) over `window_seconds` (default 300) with at least `minimum_samples` (default 20) |
| `provider.credential.failing` | A credential version records at least `threshold` (default `3`) authentication failures over `window_seconds` (default 300) |
| `model.retirement` | A routed model approaches its [catalog](../develop/catalog.md#maintenance) retirement date within `lead_days` (default 30) |
| `runtime.install_failed` | A gateway cannot install the newest runtime generation |
| `worker.stale` | A worker task misses its checkpoint stale bound |
| `report.spend` | A scheduled `daily`, `weekly`, or `monthly` spend digest is due |
| `spend.spike` | A project's last complete UTC day of priced spend exceeds its trailing baseline by both `increase_percent` and `minimum_increase` |
