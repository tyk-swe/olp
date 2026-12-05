# Gateway packages

`internal/gateway/kernel` is the execution kernel. It owns the `Call`, the route
leg, the attempt loop, settlement, inference handler builders, and the retained
steps that read call or pin state, which surfaces call without reaching into
internal fields. A package under `internal/gateway/surface/` owns the routes of
one surface and calls the kernel through its exported API. `internal/gateway`
itself is the assembly, whose `Register` mounts each surface and whose
`RegisterCode` mounts `codeforward`. The other packages hold what the kernel
uses and never import it back.

| Package | Owns |
| --- | --- |
| `gateway/fault` | client-visible error values, per-surface error bodies, the overload and unknown endpoint replies, rate-limit headers and committed stream writing |
| `gateway/events` | the terminal request envelope, attempt facts and the log and accounting sinks |
| `gateway/quota` | limiter admission, typed key, route, target and aggregate reservations, cost reservations and supply |
| `gateway/ingress` | concurrency slots, API key authentication, Gemini client key parsing, attribution, end-user identity and bounded body reading |
| `gateway/health` | circuit state, credential cooldowns and fleet health |
| `gateway/codeforward/coderesearch` | bounding, method filtering and event-ID sealing for the subscription research MCP surface |
| `gateway/codeforward` | `/code/{slug}` forwarding and the research proxy |
| `gateway/traceingest` | OTLP trace ingest on `POST /v1/traces` |
| `gateway/delegation` | delegation grant creation on `POST /v1/delegations` |
| `gateway/models` | the model catalog on the OpenAI, Anthropic and Gemini surfaces |
| `gateway/guardstream` | streamed output guardrails, with the tool call and text framing of each wire family in its own file |
| `gateway/realtimeresponses` | which responses a realtime session still owes usage for, and the usage each terminal frame reports |
| `gateway/publishedprompt` | replacing a published prompt reference with the rendered messages and defaults in each wire family's form |
| `gateway/generationrefs` | where a generation request names provider resources, and rewriting the ones a result or a stored input item list returns to the caller's identifiers |
| `gateway/anthropicbeta` | validating and forwarding `Anthropic-Beta` headers across compatible route targets |
| `gateway/duplexrelay` | shared bidirectional WebSocket relay loop, upgrade request detection, bounded single frame writes, bounded upstream writer, delegation reauth and abnormal teardown |
| `gateway/managedbatch` | managed batch JSONL line translation and line identity digests, manifest metadata and OpenAI-compatible batch record projection, with shared Gemini lifecycle decoding in `batches/upstream` |
| `gateway/kernel` | the `Call`, admission, the attempt loop, workflow execution, pinned exchanges, settlement, native and generation dispatch, and retained steps such as retained dispatch, page admission and result projection |
| `gateway/healthprobes` | the health probe worker, which picks opted-in targets, claims each once per interval across the fleet, sends one small request through `kernel.ProbeGeneration`, and shares the result and the fleet circuit |
| `gateway/surface/openai` | OpenAI `/v1/` generation, embeddings, rerank, moderations, delegations, traces, model catalog, and preflight/unknown handlers |
| `gateway/surface/anthropic` | Anthropic `/anthropic/v1/` messages, token counting, model catalog, and preflight/unknown handlers |
| `gateway/surface/gemini` | Gemini `/gemini/v1/` and `/gemini/v1beta/` generation, token counting, embeddings, decisions, model catalog, and `models/{model}:{action}` dispatch |
| `gateway/surface/native` | Native `/native/{dialect}/models/{model}` generation and unary operations |
| `gateway/surface/anthropicstate` | Anthropic files and message batches |
| `gateway/surface/bedrock` | Bedrock Converse and Invoke under `/bedrock/model/{model}` |
| `gateway/surface/geminilive` | Gemini Live sessions under `/gemini/ws/` and `/ws/` |
| `gateway/surface/media` | OpenAI images, audio and video jobs under `/v1/images`, `/v1/audio` and `/v1/videos`, including media execution, delivery and video job lifecycles |
| `gateway/surface/nativeduplex` | Native duplex sessions under `/native/{dialect}/sessions` |
| `gateway/surface/openaistate` | OpenAI files, batches, stored responses and continuations |
| `gateway/surface/realtime` | OpenAI realtime WebSocket sessions and WebRTC calls under `/v1/realtime` |
| `gateway/surface/retrieval` | Cloud retrieval queries under `/v1/retrieval/{binding_id}/query` |
| `gateway/surface/cloudbatches` | Vertex and Bedrock batch jobs under `/native/{dialect}/batch-jobs` |
| `gateway/surface/geminiinteractions` | Gemini Interactions under `/gemini/v1beta/interactions`, whole and streamed |
| `gateway/surface/geministate` | Native Gemini files, resumable uploads and batches, including `:batchGenerateContent` |
| `gateway/surface/guardrails` | Standalone guardrail evaluation under `/v1/guardrails/apply` |
| `gateway/surface/passthrough` | Pass-through routes under `/native/{dialect}/routes/{route}/` |
| `gateway/surface/retained` | Retained provider resources from the `retainedapi` catalog, such as fine-tuning jobs, vector stores, conversations, containers, evals, Anthropic skills, Gemini cached contents and agents, and Vertex tuning jobs, plus `/v1/vector_stores/{id}/search` and `/v1/responses/compact` |
| `gateway/surface/playground` | The console playground, which runs a route for a caller through `kernel.MemberGeneration` and exposes `Handle` and `Stream` for `cmd/olp` to adapt onto the management API |

Most surface packages follow `surface/anthropicstate`, exporting one `Register`
that takes the kernel, the mux and each collaborator the surface calls itself,
as `anthropicstate.Register(k, mux, store, spool)` takes the resource store and
the staging spool. Handlers stay on an unexported `surface` type that holds the
kernel and those collaborators, and a surface with nothing more to call takes
only `k` and `mux`. `gateway.Register` receives the `kernel.Dependencies` that
built the kernel, passes each surface its typed fields in
`internal/gateway/gateway.go`, and takes assembly-only collaborators such as the
trace store explicitly. The kernel keeps its own copy private, so a new surface
cannot read dependencies from it. `retained.Register` also takes the
retrieval query handler for vector store search. `gateway.Register` passes its
`*media.Deps` argument to `media.Register`, which mounts media routes when the
bundle is present. `gateway.RegisterCode` mounts `codeforward` when code-mode
services are present. The playground wires into management, where
`playground.New(k *kernel.Server) *Runner` builds the runner whose `Handle` and
`Stream` methods `cmd/olp` adapts onto the management API mux.

The kernel never names a surface or a vendor flag for one. A surface that needs
something from a shared step sets a general field on the `Call`, as
`PinnedHeaders` carries the Anthropic file header. A kernel step that differs by
provider asks the provider's `connectors.Config` or its `domain/vendors`
contract, as `ResponsesPath` and `BatchWindowFor` do. The refusal matrix in
`internal/gateway/surfaces_test.go` registers the same assembly, so it covers a
surface's routes after it moves.

`surface/gemini` owns the `/gemini/{version}/models/{model}:{action}` routes
and dispatches built-in generation actions alongside custom actions. A surface
that serves one of those custom actions returns it from an `Actions` method on
a constructed surface, as `surface/geministate` does for `batchGenerateContent`,
and the assembly passes the map to `surface/gemini`.

A handler in a surface reads as a list of steps. `surface/geminiinteractions` is
the example for a request that admits, pins, sends and answers. Its handler
calls one named kernel step per stage, such as `ReserveGeneration` and
`GatePinnedGeneration` in `kernel/pinned_generation.go` and
`SettlePinnedAdmission` in `kernel/pinned_exchange.go`, and a surface calls
kernel steps without reading or writing the `Call`'s admission or settlement
fields. When a surface needs a stage the kernel does not name yet, add the step
to the kernel and call it.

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
collaborators belongs in its own package, as `codeforward.Forwarder`,
`traceingest.Ingester`, `delegation.Handler` and `models.Handler` are. The
delegation handler takes the ingress gate, the key authority and the kernel
header preamble through its constructor, so it tests without a `Server` while
its responses keep the request identity and CORS headers every inference
response carries. Session reauthentication for delegated calls stays in the
kernel because it reads the `Call` it reauthenticates.
