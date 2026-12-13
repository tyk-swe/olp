# Gateway

This guide covers the gateway package layout, request admission and response headers, and how ordinary, code-mode, media and agent requests execute.

## Gateway packages

`internal/gateway/kernel` coordinates one request. It chooses when to plan a route, try a credential, commit a response and settle the call. Packages under `internal/gateway/surface/` parse protocols and render responses. Only surfaces, assembly and probes import the kernel. The packages used by the kernel accept their own typed inputs and return results without importing the kernel.

| Package | Owns |
| --- | --- |
| `internal/gateway/fault` | Client-visible error values, per-surface error bodies, overload and unknown endpoint replies, rate-limit headers and committed stream writing |
| `internal/gateway/events` | Attempt evidence, terminal logs, tracing, metrics, capture, usage conversion and deferred HTTP completion |
| `internal/gateway/quota` | Key, route, provider, credential and aggregate reservations, cost and charge bounds, lease growth, refunds and settlement |
| `internal/gateway/ingress` | Concurrency slots, API key authentication, Gemini client key parsing, attribution, end-user identity and bounded body reading |
| `internal/gateway/health` | Circuit and probe decisions, credential cooldowns, sibling eligibility and fleet coordination |
| `internal/gateway/code/research` | Subscription research MCP proxy, including request bounds, method filtering, session handling and event ID sealing |
| `internal/gateway/code` | `/code/{slug}` forwarding and mounting the research proxy |
| `internal/gateway/traces` | OTLP trace ingest on `POST /v1/traces` |
| `internal/gateway/models` | Model catalog on the OpenAI, Anthropic and Gemini surfaces |
| `internal/gateway/guardstream` | Streamed output guardrails, with the tool call and text framing of each wire family in its own file |
| `internal/gateway/prompts` | Replacing a published prompt reference with rendered messages and defaults in each wire family's form |
| [`internal/gateway/reasoning`](../../internal/gateway/reasoning/carrier.go) | Sealing and restoring translated assistant turns, checking conversation history and reporting dropped state for both ordinary and code-mode requests |
| `internal/gateway/refs` | Stored response identity and projection, verified resource references, continuation claims, encrypted delivery and replay matching |
| `internal/gateway/duplex` | Shared bidirectional WebSocket relay loop, upgrade request detection, bounded single-frame writes, bounded upstream writer, delegation reauth and abnormal teardown |
| `internal/gateway/batch` | Managed batch JSONL line translation and line identity digests, manifest metadata and OpenAI-compatible batch record projection, with shared Gemini lifecycle decoding in `resources/batches/upstream` |
| `internal/gateway/kernel` | Request identity, planning, route changes, attempt order, streaming commitment and exactly-once settlement |
| `internal/gateway/pinned` | Historical resource resolution, current limits and permissions, retained pricing, page accounting and durable batch submission |
| `internal/gateway/workflow` | Model turns, durable execution debits, lease renewal, tool calls, approvals, exposure and recovery |
| `internal/gateway/respcache` | Response cache eligibility, lookup, admission, replay and storage |
| `internal/gateway/guardeval` | Guardrail binding, model and plugin evaluation, masking, input and output inspection, parallel checks and per-attempt evidence |
| `internal/gateway/probes` | Health probe worker, which picks opted-in targets, claims each once per interval across the fleet, sends one small request through `Inference.ProbeGeneration`, and shares the result and fleet circuit |
| `internal/gateway/surface/resourcehttp` | Shared resource HTTP handlers, staged downloads, multipart uploads and dispatch through the kernel |
| `internal/gateway/surface/openai` | OpenAI `/v1/` generation, embeddings, rerank, moderations, delegations, traces, model catalog, files, batches, stored responses, continuations, and preflight/unknown handlers |
| `internal/gateway/surface/anthropic` | Anthropic `/anthropic/v1/` messages, token counting, model catalog, files, message batches, and preflight/unknown handlers |
| `internal/gateway/surface/gemini` | Gemini `/gemini/v1/` and `/gemini/v1beta/` generation, token counting, embeddings, decisions, model catalog, files, resumable uploads, batches (including `:batchGenerateContent`), Interactions, and Gemini Live WebSocket sessions under `/gemini/ws/` and `/ws/` |
| `internal/gateway/surface/native` | Native `/native/{dialect}/models/{model}` generation and unary operations, plus `/native/{dialect}/sessions` duplex sessions |
| `internal/gateway/surface/bedrock` | Bedrock Converse and Invoke under `/bedrock/model/{model}` |
| `internal/gateway/surface/batches` | Vertex and Bedrock batch jobs under `/native/{dialect}/batch-jobs` |
| `internal/gateway/surface/media` | OpenAI images, audio and video jobs under `/v1/images`, `/v1/audio` and `/v1/videos`, including media execution, delivery and video job lifecycles |
| `internal/gateway/surface/realtime` | OpenAI realtime WebSocket sessions, WebRTC calls, and response usage tracking under `/v1/realtime` |
| `internal/gateway/surface/retrieval` | Cloud retrieval queries under `/v1/retrieval/{binding_id}/query`, using binding storage and backend codecs from `internal/retrieval` |
| `internal/gateway/surface/guardrails` | Standalone `POST /v1/guardrails/apply`, including key authentication and reply writing around shared evaluation |
| `internal/gateway/surface/passthrough` | Pass-through routes under `/native/{dialect}/routes/{route}/` |
| `internal/gateway/surface/retained` | Retained provider resources from the `domain/retained` catalog (fine-tuning jobs, vector stores, conversations, containers, evals, Anthropic skills, Gemini cached contents and agents, Vertex tuning jobs), plus `/v1/vector_stores/{id}/search` and `/v1/responses/compact` |
| `internal/gateway/surface/playground` | Console playground, which runs a route for a caller through `kernel.MemberGeneration` and exposes `Handle` and `Stream` for `cmd/olp` to adapt onto the management API |

## Wiring a surface

`kernel.New` constructs the execution services. `gateway.Register` uses the assembly once to wire the model catalog, shared resource HTTP service and protocol handlers. Each surface declares its dependencies next to its registration function. See `surface/anthropic/surface.go` for a surface that serves both inference and retained resources. Pass a function when a handler only needs one operation. The playground receives the member generation function and a response limit. The probe worker receives a generation function, the clock, logging, release access and quota admission.

`cmd/olp` supplies the workflow tools and run store at startup. The tool executor uses the same guardrail evaluator as inference. The inference handler, standalone evaluator and playground share the admission pool. The process keeps `Services` for fleet health, provider connection reuse, credential refresh notifications and shadow shutdown. A separate instance serves probes.

## Request ownership

| Owner | Responsibility |
| --- | --- |
| `Identity` | Caller-visible ID, accounting ID, start time, wire family, operation, surface and pinned release |
| `Admission` | Concurrency permits, authentication, priority, attribution and admission refusals |
| `Planner` | Route selection, candidate preparation, selectors, fallback traversal and the shared attempt budget |
| `Executor` | Target and slot dispatch, retries, upstream results and provider health observations |
| `Settlement` | Attempt evidence, quota reconciliation, usage, capture and terminal recording |
| `Retained` | Historical pins, resource operations, retained admission and exchanges |
| `Sessions` | Duplex connections, reauthorization, debits, exposure and session settlement |
| `Inference` | Orchestration of inference requests, guardrail evaluation, model steps and workflow execution |

Choose the endpoint's wire family at registration. For a dialect in the URL, resolve its operation before admission. An invalid body or a rejected credential still belongs to that endpoint. For an operation that depends on a stored object or a decoded body, resolve it before pricing or dispatch. An admission result of `true` means the request can proceed. Release the permit on every exit from that point.

`newRun` builds the request identity once. The current `RouteLeg` owns the selected route, targets and prepared representations. A selector or fallback replaces that leg. The original deadline, attempt allowance and walk stay on `RoutePlan`. `Accounting` retains the facts and holds across legs. Only the current leg can reuse a prepared request, and its source, target, model and provider revision must still match.

`RunAttempts` runs the shared dispatch loop. The adapter supplies token demand and a typed dispatch result. Canonical and native unary replies use the same header, commit, flush and delivery accounting steps. A committed stream cannot retry. Handlers defer settlement using the small result they need after a panic, as in `surface/retained/request.go`. Terminal recording and admission reconciliation each run once.

Keep protocol parsing and rendering in the surface. Ask the provider's `connectors.Config` or `domain/vendors` contract for provider behavior. Put reusable logic with its existing owner, such as `pinned` for resource resolution or `events` for terminal evidence. The refusal matrix in `internal/gateway/surfaces_test.go` exercises the production assembly.

## Request path

Clients authenticate using bearer tokens, Anthropic `X-Api-Key`, Gemini `X-Goog-Api-Key` or `key` query parameter, or Bedrock `X-OLP-API-Key` or non-SigV4 bearer tokens (see [gateway keys](security.md#gateway-keys)). Inference needs `inference`, and discovery needs `models_read`. The requested model is a published route slug inside the key's project and route or group allowlist.

Responses carry a safe `X-Request-Id` (and Anthropic `request-id`), `no-store` and configured gateway CORS. JSON requires `application/json` and must fit installation and route bounds before and after gzip inflation. Media also accepts bounded raw and multipart bodies. Ordinary inference body reads have a 15-second deadline. The [multipart parser](../../internal/gateway/surface/resourcehttp/file_multipart.go) sets a 60-second deadline and reserves spool capacity before parsing. See [body size caps](../operate/configuration.md#body-size-caps).

`X-OLP-Routing` is one local JSON object, for example `{"strategy":"price","allow_fallbacks":false,"max_attempts":1,"max_cost":"0.25"}`. It may narrow published constraints or budgets, never increase authority or deadlines. `max_cost` caps the worst-case attempt cost the reservation would hold. A request that every non-shadow candidate excludes for `max_cost` fails with `400` `cost_limit_exceeded` and `param: max_cost` before dispatch. `priority` is bounded by the key ceiling. Raw controls are neither persisted nor forwarded. `X-OLP-Attribution` accepts one object of at most 4096 bytes and four labels with bounded machine-token values and key allowlist permission. Project and key requirements and pins apply, and [end-user policy](../use/access.md#end-user-identity) stores only HMAC identity.

Attempts use priority and preferred-order tiers, selected strategy and key-stable weighted ordering. Each consumes the shared attempt and deadline budget and selected slot credential. Native calls preserve unknown fields, while translation refuses unrepresentable extensions. Eligible pre-commit connection, timeout, rate, credential and server failures may retry or fail over. Typed context-window errors may move to a larger target, and raw message text never triggers that decision. Typed content filtering is terminal without health penalty. Other client, protocol and cancellation failures are terminal. Fallbacks share the original budget, and no committed stream restarts. Retained resources, realtime and native Bedrock pin one provider and credential.

Upstream rejections preserve 400, 404, 405, 409, 413, 415 and 422 or return 502 with credential-redacted messages. Committed failures end in-band without success. Event bounds cover retained tool and text state, native Chat choices and Bedrock advertised lengths, while Bedrock SDK CRC checks still apply.

Five counted failures in a rolling 30-second window open a circuit for 30 seconds. Connection, timeout, protocol, server and strict or plugin ambiguous failures count. After the cooldown one half-open probe may run. A successful probe closes the circuit. A late success from an earlier request cannot close it. A counted probe failure starts another 30-second cooldown. Credential-only failure does not penalize siblings. Credential rejection cools its version for 60 seconds, while rate limiting cools the logical slot across rotation for `Retry-After` (default ten, maximum 60 seconds). Fleet circuits refresh through Valkey every two seconds, and local evidence remains available during outages.

| Status | Typical refusal |
| --- | --- |
| 400 | Invalid controls, oversized token estimate, local content block |
| 401/403 | Invalid key, denied scope, project, network or identity |
| 413/422 | Body or response bound, unsupported semantics or surface |
| 429 | Key rate, concurrency or known cost exhaustion |
| 502 | Upstream or protocol failure |
| 503 | Stale authority, overload, unavailable limits or budget evidence, or no target |
| 504 | Route deadline before commitment |

### Priority admission

`OLP_HTTP_MAX_IN_FLIGHT_INFERENCE_REQUESTS` bounds active work. A full pool returns `503 request_admission_overloaded` with `Retry-After: 1` unless a bounded `OLP_HTTP_ADMISSION_QUEUE_DEPTH` queue is configured. Critical, high, normal and low classes share slots in an 8:4:2:1 ratio. Queue waits end at the lower of the route deadline or `OLP_HTTP_ADMISSION_QUEUE_TIMEOUT` (default two seconds).

Keys set `priority` (default normal) and `max_priority` (default the chosen class). A higher caller class returns `priority_increase_forbidden`. System work runs at low priority. Metrics expose queue depth, wait and rejections by class.

### Per-route request sizes

Published `max_body_bytes` accepts 1 to 1,073,741,824 or null and can only lower installation limits. Bounds cover decompression, multipart overhead and epilogues, chunked uploads, fallbacks and selectors, and retained requests before dispatch. WebSockets apply the lower bound per message (oversize closes with code 1009), and sessions pin their starting revision. Responses have separate limits. Ordinary route promotion preserves the bound, and subscription refusals use `code_` errors.

## Response headers

Headers are produced from existing admission and attempt evidence before commitment without additional Valkey reads. Key rate allowances are automatic, while upstream metadata requires key opt-in.

### Rate-limit headers

| Surface | Requests | Tokens |
| --- | --- | --- |
| OpenAI | `x-ratelimit-limit-requests`, `-remaining-requests`, `-reset-requests` | `x-ratelimit-limit-tokens`, `-remaining-tokens`, `-reset-tokens` |
| Anthropic | `anthropic-ratelimit-requests-limit`, `-remaining`, `-reset` | `anthropic-ratelimit-tokens-limit`, `-remaining`, `-reset` |

Only key-limited dimensions appear. Concurrency-only and cost-only keys, failed-open reservations, and Gemini, Bedrock and native endpoints receive none. Values describe the admission's Valkey UTC-minute window after reservation rather than a fresh read at delivery. Dispatched token allowance is never refunded for smaller usage, and larger usage increases it. OpenAI reset is a duration rounded up to milliseconds, while Anthropic reset is UTC RFC 3339. Key rate and concurrency refusals include allowance and `Retry-After`, whereas upstream, supply, cost and overload refusals do not.

### Gateway metadata

Key `response_metadata` defaults off. When enabled, successful attempted operations and cache hits can include the following headers.

| Header | Meaning |
| --- | --- |
| `X-OLP-Attempts` | Attempts before commitment, including local connection or slot quota refusal, or `0` on a cache hit |
| `X-OLP-Route-Revision` | Serving route revision, with retained reads reporting the current ingress revision and job-record operations omitting it |
| `X-OLP-Provider` | Configured serving vendor, only when known and unambiguous |
| `X-OLP-Cost` | Unary pinned-price cost in installation currency, only with complete priced usage, with explicit zero and unary cache hits reported as `0` |

Streaming headers describe the serving attempt but cannot report final cost. Cache hits emit `X-OLP-Attempts: 0`, `X-OLP-Route-Revision`, and for unary responses `X-OLP-Cost: 0`. Video lists count refresh polls and name a vendor only if all items agree. Opt-in does not scrub vendor or model names from credential-redacted upstream errors.

### Which responses carry them

Successful inference, cache-hit, media, native and retained operations are eligible. No-attempt local reads (other than cache hits), model discovery, continuation replay, WebSocket upgrades and session-authenticated playground calls carry no key attempt metadata. Errors omit both header families except key-limit refusal allowances. Configured gateway CORS exposes `X-OLP-Reasoning-State`, `X-OLP-Cache`, `Age`, `X-OLP-Guardrails`, `X-Request-Id`, `Retry-After`, `X-Should-Retry`, `X-OLP-Delivery-Replay`, `X-OLP-Resource-ID`, `X-OLP-Mutation-Status`, `X-Goog-Upload-URL`, `X-Goog-Upload-Status`, `X-Goog-Upload-Size-Received`, `X-OLP-Attempts`, `X-OLP-Route-Revision`, `X-OLP-Provider`, `X-OLP-Cost`, the six OpenAI `x-ratelimit-*` headers, the six Anthropic `anthropic-ratelimit-*` headers, and `Request-Id` on Anthropic responses.

### Translated reasoning

`X-OLP-Client-Contract: chat-reasoning-v1` opts Chat Completions clients into
[stateless replay](../use/clients.md#stateless-chat-reasoning). The
[ordinary gateway](../../internal/gateway/kernel/reasoning.go) and
[code mode](../../internal/gateway/code/translate_request.go) supply their
own account identities to the same replay implementation. A detected loss
before commitment sets `X-OLP-Reasoning-State: dropped`. For streams that
have already sent headers, inspect `olp_reasoning_state_dropped_total`.

## Diagnostics

One content-free terminal envelope records request, actor, route, release, commitment, outcome, status, timing, observed usage and attempt identities and classes. Prompts, outputs, tools, headers and credentials never enter it. Management serves provider health, readiness, request and usage history, and media job metadata together with operator refresh, content download and delete actions.

Deferred financial events capture original submission separately from actual HTTP delivery, and delayed usage does not rewrite the immediate terminal log. See [accounting delivery](../operate/operations.md#accounting-delivery-and-shutdown) for durable completeness and shutdown. Keep health and metrics private, and note that `olp health-probe` fails unless ready. Deterministic [tests](../../tests/README.md) do not constitute live-provider proof.

## Execution models

### Ordinary execution

`routing.Select(..., routing.Options)` owns selection policy, constraints, stable ordering and slot budget. Gateway execution and `internal/routes/simulate` consume its `routing.Plan`, while request preparation is supplied explicitly by each operation. Gateway attempt state separates request transmission, upstream acceptance, validated native completion, durable mapping and client visibility. Typed upstream evidence applies uniformly to native and plugin traffic.

The request ID, accounting ID, client address, start time and release are fixed at entry. A client-supplied ID is echoed, while durable usage uses the gateway's own ID. Body measurements and the first binding of a caller credential are separate from that identity. A route transition replaces the prepared requests, affinity, selector, credential generation and remaining route budget together. The original route, request deadline, attempt history and spend survive the transition.

The call's settlement state keeps the attempt facts, leases, workflow debit, capture and deferred HTTP owner. The kernel records one terminal outcome and resolves request leases once, including when several cleanup paths run. Each admitted target has its own hold. A retry can release an unsent hold without releasing a previous attempt's spend. A committed stream never starts a fallback.

The bound exchange owns endpoint validation, authentication, signing, redaction and transmission evidence. A prepared protocol response codec uses the exact dispatched request. The provider response reader adds hosting envelopes, media types and forced-stream aggregation. Guardrails, durable persistence and client delivery remain gateway responsibilities.

Each preparation record belongs to one immutable source and route leg, keyed by target ID, provider ID, provider revision and model. Template lookup uses the exact target ID even when several targets share a provider and model pair. Estimates and dispatch read the same prepared document. The gateway retains at most four heavyweight plans, releases unused plans before streaming, and deterministically rebuilds evicted plans from the pinned source and release. A route transition replaces the entire leg.

Native usage is observed before projection, persistence or delivery. Validated terminal consumption survives failed writes or flushes, and partial or missing usage stays uncertain rather than zero. No retries run after ambiguous accepted work or client commitment. Multipart writers and both duplex tasks join before terminal accounting.

### Code-mode forwarding boundary

[Code mode](../use/code-mode.md) forwards `/code/{slug}` native models using their native protocol family, without ordinary translation or inference retries by default. Subscription dispatch applies the adapter-specific compatibility shaping implemented by `code/cloak` before upstream transmission. An explicit published initial recovery policy permits bounded additional attempts only after complete supported HTTP rejection and positive portable-state proof. `Snapshot.CodeRoutes` and `Snapshot.CodeConnections` freeze route and provider pairs (served through `routing.View`). Missing configuration refuses until republish, while pool, key and grant eligibility remains live. `wire.PortableInitialRequest` in `internal/code/wire` owns the shared complete-request proof for initial recovery. Unknown or account-owned state remains on its original account, and the native first dispatch remains unchanged.

| Owner | Contract in | Invariant |
| --- | --- | --- |
| `code` | Shared account, route, binding, usage and allowance types | Observations never decide the serving adapter or its compatibility profile |
| `code/adapter`, fed by `code/plans` and `code/auth/{codex,claude,antigravity}` | Subscription profiles, client and upstream paths, operations, transports, conversation identity, credentials and observation rules | Families sharing a client path agree on semantics, checked by `adapter.Validate` during snapshot validation |
| `code/cloak` | Adapter compatibility profiles for upstream headers, envelope identity, beta suppression and payload shaping | Shaping is scoped to the selected subscription adapter, never applies to paid targets, and response uncloaking restores caller-facing names where the implementation supports it |
| `routing`, installed by `release` | Endpoint and model eligibility compiled from the frozen revision | A failed compile leaves the previous release serving |
| `code/wire` | Native request classification and response observation on copies | Observation does not decide which bytes `code/cloak` sends upstream |
| `internal/gateway/code`, `code/sessions.Store`, `limits` | Dispatch, durable conversation pinning, admission and settlement, hard token budgets | One `MarkDispatched` per attributed attempt, atomic initial rebinding only after proven nonexecution, no replay of accepted or ambiguous work |
| `code/client`, `code/admin`, `code/sessions/accounts.Authorizer` | Generated client configuration, project authority, upstream credential construction | Generated configuration never contains an OLP or vendor key |

`gateway/code/attempt.go` shares dispatch, observations, settlement and workload binding across HTTP, SSE and WebSockets. Transport files own copying and handshakes, `transport.go` shares endpoint credentials, and `refusal.go` records refusals. `accounts.Authorizer` implements the `gateway/code.Authorizer` interface, checking frozen plugin configuration plus current grant and credential eligibility before delegating credential construction to the adapter. The forwarder validates the principal, credential header and extra single-valued headers before dispatch. Upgrade alone does not admit a generation, so the gateway reauthorizes each generation and retains the credential generation used at handshake for upstream refusals.

`code/client` owns client and model reachability and renderers using the published revision. `internal/code/admin` checks project authority, gets account offers from `internal/code/sessions` and returns the generated client configuration. Console editors own typed payloads and validation and use shared mutation intent, cancellation and stale-callback fences. Secrets clear on abandonment.

Research uses a separate `/code/{slug}/mcp/{service}` proxy. The published `code.ResearchTools` binding selects one global Z.ai account without model or conversation admission. `internal/gateway/code/research` filters methods and discovery and preserves native tool definitions and results, using bounded SSE decoding and raw egress with no replay. `code/sessions.Store` rechecks live key, pool and account authority and stores only opaque session metadata bound to key, revision, service, account, credential and grant generation. Research errors do not update inference health. This proxy is separate from the management MCP endpoint and project-owned MCP certification.

The forwarder matches the observed principal before one `MarkDispatched`. Prepared aborts can refund, while dispatched unknown usage cannot. Equal settlement is idempotent, conflicting totals refuse and proven overruns record `bound_violation`. Rate estimates, provider allowance and hard token reservations remain independent. No bodies, tools or authentication headers persist.

To add a subscription family, declare its profiles, endpoints, credential and observation contract in `code/adapter`, add an enrollment plugin, and reuse a family for profiles in the same subscription system. New protocols require a native parser and observer rather than translation, and new clients need `code/client` renderers. Extend `code.Adapter` and the public `CodeAccount.adapter`, `CodeRoute.adapters` and `CodeClientConfiguration.adapters` enums, then regenerate contracts and console types. Preserve controlled latest-client continuation, refusals, usage, subagents, model selection and mixed-subscription behavior. Verify live entitlement, allowance, cross-vendor history and any hard bound separately by hand. See [Qualification](qualification.md#code-mode-qualification).

### Media and durable video jobs

OpenAI image, audio and video endpoints share key, route, admission and accounting contracts. Raw and multipart uploads reserve bounded spool capacity. Cancellation releases files, and restart cleanup never removes live work. Content stays outside persistent diagnostics. See [media providers](../use/media.md).

Video creation durably pins route, provider, slot, credential and prices before work can outlive a client. Ambiguous creates never blindly retry. Worker polling resolves historical credentials with current revocation guards and settles original usage. Jobs remain key-owned. `/v1/videos` supports create, list, read, content and delete. Management `/api/v1/media-jobs` (`internal/media/jobs/admin`) and the console Media Jobs feature (`console/src/lib/features/media/`) expose job list and detail along with operator `POST /api/v1/media-jobs/{job_id}/refresh` for polling, `GET /api/v1/media-jobs/{job_id}/content` for downloading `video`, `thumbnail` and `spritesheet` variants, and ETag-fenced `DELETE /api/v1/media-jobs/{job_id}` for deleting content and reconciling upstream removal. Video jobs created with caller-supplied credentials still require the caller's own `/v1/videos` requests for refresh, content and delete. Video generation remains absent from the console Playground, while `AudioTranslationPlayground.svelte` handles audio translation uploads.

### Agent execution

Pure `internal/domain/agent` and `internal/domain/prompts` definitions stay separate from execution and management. Published contracts join immutable runtime snapshots whose copies own their OAuth configuration and task bounds. Live authority independently checks keys, project and resource allowlists, retirement and pinned MCP eligibility. Runtime arguments, rendered prompts, transcripts and results are never persisted by these foundations, and prompt templates remain explicit operator configuration.

`internal/agents` owns the typed execution API and shared send lifecycle. Unary and streaming sends share authorization, credential resolution, admission, dispatch fencing and settlement. A task is settled before its public identifier is returned. Failures before dispatch refund admission, and uncertain acceptance after dispatch remains unknown and is never automatically resent.

`agents/a2a` owns HTTP, JSON-RPC, SSE, pinned cards and the official SDK transports for A2A 1.0. It converts each incoming request once into canonical SDK types. Card validation and dispatch use the same resolved credential. Protocol adapters map execution failures to client responses and replace upstream task identifiers with public identifiers.

`agents/tasks` owns task admission, persistence, settlement and cancellation claims. `release` reads and counts callback capabilities, authenticates live owners and authorizes pinned callback resources. Consumer requests, operator requests and the bounded background monitor share remote task operations while retaining their own authorization rules.

`agents/publications` owns draft changes, immutable revisions, credentials and trust changes. Saving and publishing return new values. `agents/runs` owns run and step accounting, approvals and sealed workflow continuations shared by agents, MCP and gateway execution. `agents/investigations` owns investigation evidence and management. `internal/agents/delegation/admin` owns delegation views and consent endpoints. `internal/release` supplies live delegation authority.
