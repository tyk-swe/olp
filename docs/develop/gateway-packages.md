# Gateway packages

`internal/gateway/kernel` is the execution kernel. It owns the `Call`, the route
leg, the attempt loop, settlement, inference handler builders, `Anthropic-Beta`
header validation and forwarding, and the retained steps that read call or pin
state, which surfaces call without reaching into internal fields. A package
under `internal/gateway/surface/` owns the routes of one vendor or capability
surface and calls the kernel through its exported API. `internal/gateway` itself
is the assembly, whose `Register` mounts each surface and whose `RegisterCode`
mounts `code`. The other packages hold what the kernel uses and never import it
back.

| Package | Owns |
| --- | --- |
| `gateway/fault` | client-visible error values, per-surface error bodies, the overload and unknown endpoint replies, rate-limit headers and committed stream writing |
| `gateway/events` | the terminal request envelope, attempt facts and the log and accounting sinks |
| `gateway/quota` | limiter admission, typed key, route, target and aggregate reservations, cost reservations and supply |
| `gateway/ingress` | concurrency slots, API key authentication, Gemini client key parsing, attribution, end-user identity and bounded body reading |
| `gateway/health` | circuit state, credential cooldowns and fleet health |
| `gateway/code/research` | bounding, method filtering and event-ID sealing for the subscription research MCP surface |
| `gateway/code` | `/code/{slug}` forwarding and the research proxy |
| `gateway/traces` | OTLP trace ingest on `POST /v1/traces` |
| `gateway/models` | the model catalog on the OpenAI, Anthropic and Gemini surfaces |
| `gateway/guardstream` | streamed output guardrails, with the tool call and text framing of each wire family in its own file |
| `gateway/prompts` | replacing a published prompt reference with the rendered messages and defaults in each wire family's form |
| `gateway/refs` | where a generation request names provider resources, and rewriting the ones a result or a stored input item list returns to the caller's identifiers |
| `gateway/duplex` | shared bidirectional WebSocket relay loop, upgrade request detection, bounded single frame writes, bounded upstream writer, delegation reauth and abnormal teardown |
| `gateway/batch` | managed batch JSONL line translation and line identity digests, manifest metadata and OpenAI-compatible batch record projection, with shared Gemini lifecycle decoding in `resources/batches/upstream` |
| `gateway/kernel` | the `Call`, admission, the attempt loop, workflow execution, pinned exchanges, settlement, native and generation dispatch, `Anthropic-Beta` forwarding, and retained steps such as retained dispatch, page admission and result projection |
| `gateway/probes` | the health probe worker, which picks opted-in targets, claims each once per interval across the fleet, sends one small request through `kernel.ProbeGeneration`, and shares the result and the fleet circuit |
| `gateway/surface/openai` | OpenAI `/v1/` generation, embeddings, rerank, moderations, delegations, traces, model catalog, files, batches, stored responses, continuations, and preflight/unknown handlers |
| `gateway/surface/anthropic` | Anthropic `/anthropic/v1/` messages, token counting, model catalog, files, message batches, and preflight/unknown handlers |
| `gateway/surface/gemini` | Gemini `/gemini/v1/` and `/gemini/v1beta/` generation, token counting, embeddings, decisions, model catalog, files, resumable uploads, batches (including `:batchGenerateContent`), Interactions, and Gemini Live WebSocket sessions under `/gemini/ws/` and `/ws/` |
| `gateway/surface/native` | Native `/native/{dialect}/models/{model}` generation and unary operations, plus `/native/{dialect}/sessions` duplex sessions |
| `gateway/surface/bedrock` | Bedrock Converse and Invoke under `/bedrock/model/{model}` |
| `gateway/surface/batches` | Vertex and Bedrock batch jobs under `/native/{dialect}/batch-jobs` |
| `gateway/surface/media` | OpenAI images, audio and video jobs under `/v1/images`, `/v1/audio` and `/v1/videos`, including media execution, delivery and video job lifecycles |
| `gateway/surface/realtime` | OpenAI realtime WebSocket sessions, WebRTC calls, and response usage tracking under `/v1/realtime` |
| `gateway/surface/retrieval` | Cloud retrieval queries under `/v1/retrieval/{binding_id}/query` |
| `gateway/surface/guardrails` | Standalone guardrail evaluation under `/v1/guardrails/apply` |
| `gateway/surface/passthrough` | Pass-through routes under `/native/{dialect}/routes/{route}/` |
| `gateway/surface/retained` | Retained provider resources from the `domain/retained` catalog, such as fine-tuning jobs, vector stores, conversations, containers, evals, Anthropic skills, Gemini cached contents and agents, and Vertex tuning jobs, plus `/v1/vector_stores/{id}/search` and `/v1/responses/compact` |
| `gateway/surface/playground` | The console playground, which runs a route for a caller through `kernel.MemberGeneration` and exposes `Handle` and `Stream` for `cmd/olp` to adapt onto the management API |

Most surface packages follow `surface/anthropic`, exporting one `Register` that
takes the kernel, the mux and each collaborator the surface calls itself, as
`anthropic.Register(k, mux, catalog, store, spool)` takes the catalog, resource
store and staging spool. Handlers stay on unexported surface types that hold the
kernel and those collaborators, and a surface with nothing more to call takes
only `k` and `mux`. `gateway.Register` receives the `kernel.Dependencies` that
built the kernel, passes each surface its typed fields in
`internal/gateway/gateway.go`, and takes assembly-only collaborators such as the
trace store explicitly. The kernel keeps its own copy private, so a new surface
cannot read dependencies from it. `retained.Register` also takes the retrieval
query handler for vector store search. `gateway.Register` passes its
`*media.Deps` argument to `media.Register`, which mounts media routes when the
bundle is present. `gateway.RegisterCode` mounts `code` when code-mode services
are present. The playground wires into management, where
`playground.New(k *kernel.Server) *Runner` builds the runner whose `Handle` and
`Stream` methods `cmd/olp` adapts onto the management API mux.

The kernel never names a surface or a vendor flag for one. A surface that needs
something from a shared step sets a general field on the `Call`, as
`PinnedHeaders` carries the Anthropic file header. A kernel step that differs by
provider asks the provider's `connectors.Config` or its `domain/vendors`
contract, as `ResponsesPath` and `BatchWindowFor` do. The refusal matrix in
`internal/gateway/surfaces_test.go` registers the same assembly, so it covers a
surface's routes after it moves.

A handler in a surface reads as a list of steps. The Interactions handlers in
`surface/gemini` are the example for a request that admits, pins, sends and
answers. They call one named kernel step per stage, such as `ReserveGeneration`
and `GatePinnedGeneration` in `kernel/pinned_generation.go` and
`SettlePinnedAdmission` in `kernel/pinned_exchange.go`, without reading or
writing the `Call`'s admission or settlement fields. When a surface needs a
stage the kernel does not name yet, add the step to the kernel and call it.

Every `Call` is built by `newCall` in `kernel/call.go`. It takes the request
identity, the wire family, the caller, the lineage that ties a child call to its
parent, and the work to run, so a new entry point has to supply each of them.

A step takes what it needs as arguments and returns what it found, so its
dependencies appear in its signature. The request value is built once and never
written again, as `surface/retained/request.go` shows. The only state a handler
writes is what its deferred settlement must still read when a step panics, such
as the pin and the status, and that state lives in one small type that says so,
like `retainedEnd`.

Put new code in the kernel only when every surface needs it. Code that reads a
few values from the `Call` takes them as a config struct and moves beneath the
kernel, as `guardstream.Config` does. A handler that can be built from its own
collaborators belongs in its own package, as `code.Forwarder`, `traces.Ingester`
and `models.Handler` are. Session reauthentication for delegated calls stays in
the kernel because it reads the `Call` it reauthenticates.
