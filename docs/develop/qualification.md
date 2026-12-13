# Qualification

For code changes, pre-merge validation runs the unit, integration and end-to-end tiers in
[testing](../../tests/README.md) plus formatting, vet, lint, type checks,
contract generation and a full build. Release qualification builds the
candidate image and runs the image mode and service smokes, the vulnerability
scan, a Compose quickstart smoke that creates the first owner through
`olp setup-token` and verifies persistence across a restart, and the code-mode
fixture lanes below. Paid live-provider suites and automated performance
benchmarks do not run in CI, so validate live vendor behavior or performance
directly on the target revision and record the command and raw output with any
claim.

## Providers and token estimates

Paid live-provider checks do not run in CI, including token comparisons against
a live API. The token estimator runs in the unit tier against its offline
oracle fixtures, which verify output against the reference encoder without any
provider account. Provider certification through the management API remains an
explicit operator workflow.

### Provider qualification tiers

| Tier | What it adds | Evidence required |
| --- | --- | --- |
| Reviewed preset | A catalog entry over an existing dialect and hosting composition | Vendor contract fixtures in the unit tier pinning documented endpoints, unsupported parameters, usage shape, stream terminal events, and error envelopes |
| First-party profile or codec | A new profile, hosting composition, authentication mode, or dialect codec in `internal/connectors`, `internal/domain/protocols`, or `internal/domain/operations` | Conformance fixtures in the unit tier, pricing coverage, and a recorded manual run against a stub or real provider |
| Plugin | Authentication and hosting around a built-in dialect supplied by an operator ([plugins](../use/plugins.md)) | The plugin's own manifest review and origin approval |

No tier certifies a model automatically, because certification remains a live,
exact-tuple probe run by the server.

### Declined presets and media limits

Reviewed on 2026-10-05 against each vendor's own documentation. Custom endpoints
and plugins remain subject to the same contract and certification rules.

| Candidate | Reason | Source |
| --- | --- | --- |
| Lambda | The Lambda Inference API was sunset on 2025-09-25. | [Lambda announcement](https://deeptalk.lambda.ai/t/sunsetting-chat-sunsetting-inference/4744) |
| Hyperbolic | The serverless inference API is retired, leaving only GPU rental. | [Hyperbolic FAQ](https://www.hyperbolic.ai/docs/faq/inference-models) |
| GitHub Models | Retired on 2026-07-30, including its inference API. | [GitHub changelog](https://github.blog/changelog/2026-07-30-github-models-is-now-retired/) |
| Xinference | Its documented chat result reports token usage as `-1`, which OLP refuses as unmeterable. | [Xinference guide](https://inference.readthedocs.io/en/latest/getting_started/using_xinference.html) |
| Perplexity (withdrawn chat preset) | Sonar Chat Completions ended on 2026-09-27, and its replacement router is in private preview. Perplexity Search ships separately under `perplexity-search`. | [Perplexity migration](https://docs.perplexity.ai/docs/agent-api/migrate-from-sonar/overview) |
| Codestral endpoint | `codestral.mistral.ai` is absent from current Mistral documentation, and fill-in-the-middle is served at `api.mistral.ai` through the `mistral-fim` profile. | [Mistral FIM API](https://docs.mistral.ai/api/endpoint/fim) |

The same review declined Bedrock Cohere embeddings (no usable metering), Bedrock
Nova Canvas (2026-09-30 end of life), Fireworks audio (2026-06-10 retirement),
Mistral rerank (no API), and NVIDIA hosted rerank (raw logits and model-specific
endpoints do not fit the normalized score contract). NIM embeddings remain
served. See [providers](../use/providers.md) and [media](../use/media.md) for
supported cloud and media contracts. Reopening a decline needs a stable wire
contract, representable pricing and usage, and executable certification, and
generic endpoint registration does not reopen it.

## Guardrail and capture qualification

Guardrail detection, masking and streaming behavior run in the unit tier
through the guardrails package and the gateway slice. Against the real binary in
`tests/e2e`, `testGuardrailJourney` covers guardrail credentials, definitions,
revisions, policies, attachments, evaluation, synthetic fixture runs, retirement
and audit records, while its `testGuardrailPluginPins` helper verifies that a
confined guardrail plugin digest pinned by an active or retired guardrail
definition refuses uninstall with `plugin_pinned`. For capture,
`tests/integration/capture_delivery_test.go` verifies capture admission,
delivery and `capture.delivered` auditing against real PostgreSQL, while
`TestCapturePolicyExpiryLifecycle` in `tests/e2e/capture_journey_test.go`
exercises enabling capture, setting and updating capture policy expiry in UTC,
clearing expiry and verifying audit rows against the real binary. In the browser
tier, one Playwright journey builds a keyword guardrail and tries it. Validate
other capture and guardrail flows by running the affected functionality
directly.

### Guardrail vendor inventory

Aggregate vendor coverage is implemented within the recorded scope, with live
qualification pending. This inventory freezes the LiteLLM v1.105.0 comparison
baseline at commit `80b9556dd312d18c535ae06884faa97d1fdb8f46`, enumerating all
60 values in
[`SupportedGuardrailIntegrations`](https://github.com/BerriAI/litellm/blob/80b9556dd312d18c535ae06884faa97d1fdb8f46/litellm/types/guardrails.py)
in source order (SHA-256
`6614ced8eb1db5a8845c862c4ad0b992139c3a14f5e1e955c4beacf445dfbb15`). It tracks
local implementation mapping and scope decisions rather than LiteLLM config
compatibility or live-service proof.

| Evidence key | Local coverage |
| --- | --- |
| **V** | [`TestCloudContracts`](../../internal/guardrails/vendor/cloud_test.go), covering six local fake request, auth and verdict contracts. |
| **B** | [`engine_test.go`](../../internal/guardrails/engine_test.go) and [`registry_test.go`](../../internal/guardrails/registry_test.go), covering bounded built-in detector, engine and `typesafe` workflow fixtures. |
| **M** | [`guardrails_test.go`](../../internal/gateway/kernel/guardrails_test.go) and [`runner_test.go`](../../internal/guardrails/external/runner_test.go), covering `model` and `decision_model` routing, child accounting, deduplication, authorization and recursion checks. |
| **W** | [`runner.go`](../../internal/guardrails/external/runner.go) shared webhook implementation and parallel evaluation fixtures in [`guardrails_test.go`](../../internal/gateway/kernel/guardrails_test.go). |
| **N** | [`vendor_test.go`](../../internal/guardrails/vendor/vendor_test.go) and family tests in [`vendor`](../../internal/guardrails/vendor), testing native HTTP authentication, phase, request, verdict, replacement and malformed-response contracts locally. |
| **L** | [`tool_permission_test.go`](../../internal/guardrails/tool_permission_test.go) and [`code_execution_test.go`](../../internal/guardrails/code_execution_test.go), testing local ordered permission rules and executable-code detection. |
| **S** | [`semantic_test.go`](../../internal/guardrails/semantic_test.go) and gateway regression checks covering bounded embedding batches, cosine comparison, authorization, accounting and recursion. |

Actions below are engine capabilities on admitted surfaces (`mask` is
synchronous input only, enforcing transforms require transformed routes, and
capture permits only the four local types in
[payload capture](../operate/observability.md#payload-capture)). Adapter setup
lives in [guardrails](../use/guardrails.md#external-and-model-integrations).

| Registry integration | OLP mapping and status | Supported OLP actions | Local evidence | Live qualification | Follow-up owner |
| --- | --- | --- | --- | --- | --- |
| `aporia` | `aporia` native text contract | block, annotate | N | Not run | Connector maintainers (aporia) |
| `bedrock` | `bedrock` (ApplyGuardrail) | block, redact, mask, annotate | V | Not run | Connector maintainers (Bedrock) |
| `dynamoai` | `dynamoai` native text contract | block, annotate | N | Not run | Connector maintainers (dynamoai) |
| `guardrails_ai` | `guardrails_ai` native text contract | block, redact, mask, annotate | N | Not run | Connector maintainers (guardrails_ai) |
| `lakera` | `lakera_v1` native text contract, input phases only | block, annotate | N | Not run | Connector maintainers (lakera) |
| `lakera_v2` | `lakera` (`/v2/guard`) | block, annotate | V | Not run | Connector maintainers (Lakera) |
| `presidio` | `presidio` (analysis spans with local replacement or optional `anonymizer_endpoint` `/anonymize`) | block, redact, mask, annotate | V | Not run | Connector maintainers (Presidio) |
| `hide-secrets` | Local analogue `builtin.secrets` | block, redact, mask, annotate | B | Not applicable, local comparison pending | Guardrail maintainers (corpus comparison) |
| `hiddenlayer` | `hiddenlayer` native text contract | block, redact, mask, annotate | N | Not run | Connector maintainers (hiddenlayer) |
| `aim` | `aim` native text contract | block, redact, mask, annotate | N | Not run | Connector maintainers (aim) |
| `cato_networks` | `cato_networks` native text contract | block, redact, mask, annotate | N | Not run | Connector maintainers (cato_networks) |
| `pangea` | `pangea` native text contract | block, redact, mask, annotate | N | Not run | Connector maintainers (pangea) |
| `crowdstrike_aidr` | `crowdstrike_aidr` native text contract | block, redact, mask, annotate | N | Not run | Connector maintainers (crowdstrike_aidr) |
| `lasso` | `lasso` native text contract | block, redact, mask, annotate | N | Not run | Connector maintainers (lasso) |
| `pillar` | `pillar` native text contract | block, redact, mask, annotate | N | Not run | Connector maintainers (pillar) |
| `grayswan` | `grayswan` native text contract | block, annotate | N | Not run | Connector maintainers (grayswan) |
| `panw_prisma_airs` | `panw_prisma_airs` native text contract | block, redact, mask, annotate | N | Not run | Connector maintainers (panw_prisma_airs) |
| `cisco_ai_defense` | `cisco_ai_defense` native text contract | block, redact, mask, annotate | N | Not run | Connector maintainers (cisco_ai_defense) |
| `azure/prompt_shield` | `azure.prompt_shields` | block, annotate | V | Not run | Connector maintainers (Azure) |
| `azure/text_moderations` | `azure.content_safety` | block, annotate | V | Not run | Connector maintainers (Azure) |
| `model_armor` | `model_armor` (verdict only) | block, annotate | V | Not run | Connector maintainers (Google) |
| `openai_moderation` | `openai_moderation` native text contract | block, annotate | N | Not run | Connector maintainers (openai_moderation) |
| `noma` | `noma` native text contract | block, redact, mask, annotate | N | Not run | Connector maintainers (noma) |
| `noma_v2` | `noma_v2` native text contract | block, redact, mask, annotate | N | Not run | Connector maintainers (noma_v2) |
| `tool_permission` | `builtin.tool_permission` ordered RE2 rules on captured function tools | block, annotate | L | Not applicable | Guardrail maintainers |
| `zscaler_ai_guard` | `zscaler_ai_guard` native text contract | block, annotate | N | Not run | Connector maintainers (zscaler_ai_guard) |
| `javelin` | `javelin` native text contract, input phases only | block, annotate | N | Not run | Connector maintainers (javelin) |
| `enkryptai` | `enkryptai` native text contract | block, annotate | N | Not run | Connector maintainers (enkryptai) |
| `ibm_guardrails` | `ibm_guardrails` native text contract | block, annotate | N | Not run | Connector maintainers (ibm_guardrails) |
| `litellm_content_filter` | Local analogue `builtin.keywords` and `builtin.regex` | block, redact, mask, annotate | B | Not applicable, local comparison pending | Guardrail maintainers (rule comparison) |
| `mcp_security` | Shared MCP execution checks live registered server, pinned publication and caller authority | Gateway fixture, JSON and MCP | Identity | Bounded attempt decision | MCP and access maintainers |
| `onyx` | `onyx` native text contract | block, annotate | N | Not run | Connector maintainers (onyx) |
| `promptguard` | `promptguard` native text contract | block, redact, mask, annotate | N | Not run | Connector maintainers (promptguard) |
| `xecguard` | `xecguard` native text contract | block, annotate | N | Not run | Connector maintainers (xecguard) |
| `prompt_security` | `prompt_security` native text contract | block, redact, mask, annotate | N | Not run | Connector maintainers (prompt_security) |
| `generic_guardrail_api` | `generic_guardrail_api` native text contract | block, redact, mask, annotate | N | Not run | Connector maintainers (generic_guardrail_api) |
| `qualifire` | `qualifire` native text contract | block, annotate | N | Not run | Connector maintainers (qualifire) |
| `custom_code` | `plugin` approved confined WASM (Python source requires a port) | block, redact, mask, annotate | Existing plugin implementation | WASM conformance remains separate | Plugin and guardrail maintainers |
| `ovalix` | `ovalix` native text contract | block, redact, mask, annotate | N | Not run | Connector maintainers (ovalix) |
| `microsoft_purview` | `microsoft_purview` native text contract | block, annotate | N | Not run | Connector maintainers (microsoft_purview) |
| `semantic_guard` | `semantic_guard` accounted embedding similarity against configured utterances | block, annotate | S | Not run | Guardrail and accounting maintainers |
| `mcp_end_user_permission` | Shared personal-grant resolver checks exact live caller and server binding | Gateway fixture, missing and revoked grants | Identity | Bounded attempt decision | MCP and access maintainers |
| `block_code_execution` | `builtin.code_execution` fenced languages and execution intent | block, redact, mask, annotate | L | Not applicable | Guardrail maintainers |
| `akto` | `akto` native text contract | block, annotate | N | Not run | Connector maintainers (akto) |
| `mcp_jwt_signer` | Dedicated sealed Ed25519 key signs short-lived server, project and individual claims for the configured audience | Gateway fixture, signature and cross-audience rejection | Identity | Bounded attempt decision | MCP and access maintainers |
| `llm_as_a_judge` | `model` via operator-configured evaluator route | block, annotate | M | Not run | Guardrail maintainers (judge mapping) |
| `deepkeep` | `deepkeep` native text contract | block, redact, mask, annotate | N | Not run | Connector maintainers (deepkeep) |
| `qostodian_nexus` | `qostodian_nexus` native text contract | block, redact, mask, annotate | N | Not run | Connector maintainers (qostodian_nexus) |
| `rubrik` | `rubrik` native text contract with separate input and output endpoints | block, annotate | N | Not run | Connector maintainers (rubrik) |
| `vigil_guard` | `vigil_guard` native text contract | block, redact, mask, annotate | N | Not run | Connector maintainers (vigil_guard) |
| `repelloai` | `repelloai` native text contract | block, annotate | N | Not run | Connector maintainers (repelloai) |
| `singulr` | `singulr` native text contract | block, annotate | N | Not run | Connector maintainers (singulr) |
| `headroom` | `headroom` native text contract with synchronous input compression and request-local workflow recovery | block, redact, mask, annotate | N | Not run | Connector maintainers (headroom) |
| `compresr` | `compresr` native text contract with synchronous input compression and request-local workflow recovery | block, redact, mask, annotate | N | Not run | Connector maintainers (compresr) |
| `typesafe` | Gateway workflow pruning of complete prior tool exchanges through an accounted System One decision route | input pruning | B | Not run | Agent and accounting maintainers |
| `straiker` | `straiker` native text contract | block, redact, mask, annotate | N | Not run | Connector maintainers (straiker) |
| `alice` | `alice` native text contract | block, redact, mask, annotate | N | Not run | Connector maintainers (alice) |
| `agent_365` | Shared consumer Entra OBO user, issuer and audience checks (fixture-qualified) | Refuse before exchange or dispatch | MCP grant owner | Content-free identity decision | MCP and access maintainers |
| `conduct` | `conduct` native text contract, input phases only | block, annotate | N | Not run | Connector maintainers (conduct) |
| `decision_model` | `decision_model` accounted model route with explicit JSON verdict rule | block, annotate | M | Not run | Guardrail and accounting maintainers |

The five execution hooks outside text inspection (`mcp_security`,
`mcp_end_user_permission`, `mcp_jwt_signer`, `agent_365`, and `typesafe`) run in
their MCP, personal-grant, or agent workflow owners rather than as text
scanners. Compression adapters (`headroom`, `compresr`) retain pre-compression
segments only in request-local memory during gateway workflows so recovery calls
can retrieve them without persisting content. Xecguard covers its scan endpoint
without paired grounding, Purview uses an operator-rotated Graph token, and
confined WASM remains the only custom-code contract. Connector maintainers own
live vendor qualification for each HTTP adapter.

## Operator ecosystem

Management contract generation and the in-process authorization golden matrix
run pre-merge, keeping contract shape and route admission covered. The
end-to-end API tier in [testing](../../tests/README.md#end-to-end-tier) covers
port collision retries and split-mode listener boundaries, restricted runtime
database role grants and Valkey-less epoch recovery, first-run bootstrap setup,
origin and CSRF transport guards, route publication to durable usage, playground
streaming, management write idempotency, ETag preconditions and audit trails,
secured owner read and cross-project isolation sweeps with guardrail and
configuration promotion journeys, plus provider lifecycle, billing imports,
capture policy expiry, code accounts and budgets, route fixture comparisons,
identity writes, key overlap and pause, and SCIM provisioning. The browser
end-to-end tier also covers first-run setup, provider activation, route
publishing, sign-in, bookmarks, branding, API keys, usage, touch and keyboard
inspection of hourly traffic on Overview, unary and streamed playground
requests and keyword guardrails. Other operator workflows against
real services have no automated coverage.

## Code-mode qualification

Fixture qualification lanes for code mode run as a release gate. Run them
with `make qualify-code`, which builds the real `olp` binary, starts disposable
PostgreSQL and Valkey containers, and runs `tests/qualification` behind the
`qualification` build tag through `scripts/qualification.sh`. The lanes live
outside the three tiers in [testing](../../tests/README.md), so pre-merge test
runs do not execute this suite.

Each [fixture lane](../../tests/qualification/lanes_test.go) seeds one
subscription account, publishes a code route and drives an installed client
over HTTP against the real binary.

| Client | Ingress under `/code/{slug}/` | Native fixture | Translated fixture |
| --- | --- | --- | --- |
| Codex CLI | `responses` | Codex | GLM Coding Plan, including a tool loop |
| Claude Code | `v1/messages` | GLM Coding Plan | Codex, including a tool loop |
| OpenCode | `v1/chat/completions` | OpenCode Go | Codex |

The driver runs each installed client in isolation. It seeds the account,
credential, grant and plugin provider in the database so the fixture run
needs no live vendor account. The frozen connection keeps the adapter's own vendor
address, as production requires. Its network options route through a fixture
CONNECT proxy that terminates TLS for the vendor hostnames under a test CA and
serves the scripted vendor, which pins the upstream paths and credential headers
each adapter must produce. A regression in an adapter's endpoint, credential
placement or profile therefore fails its lane. The run needs outbound DNS for
the vendor hostnames because egress resolves the destination before it tunnels
through the proxy. Fixture evidence must never be presented as live acceptance
of a client, an adapter or a vendor service.

Every lane writes one run record as a JSON line, to `OLP_QUALIFY_REPORT` when
set and to stdout otherwise, and `scripts/qualification.sh` prints the report
before it cleans up, pass or fail. A record carries client, client version,
platform, adapter, profile, model, protocol, transport, result and evidence,
where evidence is always `fixture` in this suite. The adapter is the domain
adapter the lane exercises. The record also carries `driver` as `client-fixture`
and `client_executed` as `true` when the journey starts the client. A lane whose
client binary is unavailable or whose journey fails reports `no_signal` and
fails the run.

The fixture gate needs Linux, Python 3, Bubblewrap, Docker and native Codex,
Claude Code and OpenCode executables on `PATH`. Bubblewrap must be able to
create network and PID namespaces. `scripts/qualification-clients.sh <directory>`
installs the client versions pinned in
`tests/qualification/clients/pnpm-lock.yaml` and links their native Linux amd64
binaries into that directory, which then goes on `PATH`. The release workflow
sets up these prerequisites on Linux amd64. Each version probe and journey runs
in an isolated network namespace with a temporary home and a cleared environment.
A Unix socket connects the namespace only to the local OLP server, and the
upstream proxy serves scripted responses.

The Codex streaming fixture uses the event and message fields defined by the
OpenAI SDK for
[output item events](https://github.com/openai/openai-python/blob/main/src/openai/types/responses/response_output_item_added_event.py),
[content part events](https://github.com/openai/openai-python/blob/main/src/openai/types/responses/response_content_part_added_event.py),
[text delta events](https://github.com/openai/openai-python/blob/main/src/openai/types/responses/response_text_delta_event.py)
and
[output messages](https://github.com/openai/openai-python/blob/main/src/openai/types/responses/response_output_message.py).

To reproduce the release fixture gate on Linux amd64, run these commands
from the repository root. The Make target expects the clients on `PATH`.

```sh
./scripts/qualification-clients.sh "$PWD/.local/qualification-clients"
PATH="$PWD/.local/qualification-clients:$PATH" make qualify-code
```

The fixture journeys exercise the combinations above. Unit tests also cover
generated configuration and translation without launching the clients. Behavior against real
subscription services is covered only by the live lanes below, and only where a
lane has actually run green.

### Live lanes

Live lanes run the same real binary against real vendor accounts and real vendor
upstreams. Run them with `make qualify-code-live`, which runs
`scripts/qualification-live.sh` and the live tests in `tests/qualification`
behind the `qualification` and `qualificationlive` build tags. Run
`make qualify-code` separately for the fixture lanes. There are ten required
live lanes, one per adapter and profile in stage one. Each lane reads its
account key and its native model from the environment variables in the table
below. Only the variable names appear in the repository and in workflow files.
Values are never printed, logged or committed, and run records and check details
name variables and status codes only.

| Adapter | Profile | Key variable | Model variable |
| --- | --- | --- | --- |
| Codex | `codex-subscription` | `OLP_LIVE_CODEX_AUTH_JSON` | `OLP_LIVE_CODEX_MODEL` |
| GLM Coding Plan | `zai-coding-plan` | `OLP_LIVE_GLM_GLOBAL_KEY` | `OLP_LIVE_GLM_GLOBAL_MODEL` |
| GLM Coding Plan | `bigmodel-coding-plan` | `OLP_LIVE_GLM_CN_KEY` | `OLP_LIVE_GLM_CN_MODEL` |
| MiniMax M Plan | `minimax-plan` | `OLP_LIVE_MINIMAX_GLOBAL_KEY` | `OLP_LIVE_MINIMAX_GLOBAL_MODEL` |
| MiniMax M Plan | `minimax-plan-cn` | `OLP_LIVE_MINIMAX_CN_KEY` | `OLP_LIVE_MINIMAX_CN_MODEL` |
| Kimi Code | `kimi-code` | `OLP_LIVE_KIMI_GLOBAL_KEY` | `OLP_LIVE_KIMI_GLOBAL_MODEL` |
| Kimi Code | `kimi-code-cn` | `OLP_LIVE_KIMI_CN_KEY` | `OLP_LIVE_KIMI_CN_MODEL` |
| Qwen Token Plan | `qwen-token-plan` | `OLP_LIVE_QWEN_GLOBAL_KEY` | `OLP_LIVE_QWEN_GLOBAL_MODEL` |
| Qwen Token Plan | `qwen-token-plan-cn` | `OLP_LIVE_QWEN_CN_KEY` | `OLP_LIVE_QWEN_CN_MODEL` |
| OpenCode Go | `opencode-go` | `OLP_LIVE_OPENCODE_GO_KEY` | `OLP_LIVE_OPENCODE_GO_MODEL` |

The Codex key variable holds the contents of the account `auth.json` document
described in the code mode guide. Every other key variable holds the coding plan
key for its profile. The optional `OLP_LIVE_CODEX_AUTH_JSON_2` variable holds a
second Codex account, which gives the route a recovery target for the failover
check. A model variable names one native model the account serves because vendor
model catalogues change outside this repository and no lane pins one.

Each lane creates its code account, pool and route through the management API
and publishes the route, then sends one real inference request through the
gateway to the adapter vendor address. There is no scripted vendor and no proxy
in the live path. The provider and grant rows are inserted in the database in
the form grant enrollment stores because headless plugin enrollment is outside
this harness, and the credential is encrypted under the test master key like any
enrolled grant. Dispatch, observation, the ledger and diagnostics all run in the
real binary against the real upstream. A missing client binary, a missing
variable or a failed setup reports `no_signal` for that lane, and a lane never
reports a pass it did not earn.

Every live record carries client, client version, platform, adapter, profile,
model, protocol, transport, result and evidence (where evidence is always
`live`), plus a checks list. The inference check passes only when the journey
returns success and attempt diagnostics show the settled attempt. The Codex
allowance check passes only when account diagnostics carry passive allowance
windows after inference, while active reads remain disabled pending live
qualification. Other adapters record `no_signal` for allowance in stage one. The
cooldown and failover checks pass only on evidence the lane actually observed in
diagnostics. The lane induces neither exhaustion nor rejection, so both normally
record `no_signal`, withholding the matching claim instead of passing it. A lane
result is `pass` only when inference passes and, for Codex, the allowance check
passes.

The last report line is a claims summary. It names the adapter and profile pairs
allowed to claim live inference, cooldown evidence and failover evidence from
this run. When lanes are missing or red, the matching lists are empty, and an
empty list means no claim. The full reliability gate requires every live lane to
execute its client, record its scope and pass inference, cooldown and failover
checks, and the Codex lane also needs its allowance check. The current live
lanes send protocol requests without executing the clients, so the full gate
cannot pass yet, while the report still preserves the scoped partial
observations. The script exits non-zero whenever this evidence is missing or a
required lane is red. The live report goes to `OLP_QUALIFY_LIVE_REPORT`, the
harness refuses a live report path that matches the fixture report path, and the
script fails if fixture evidence appears in the live report. Fixture evidence is
never substituted for a live record.

The `qualify-code-live` workflow runs on manual dispatch because push and pull
request runs have no account secrets. It maps repository secrets of the same
names to the variables above and runs `make qualify-code-live` with no step
allowed to continue on error. Dispatch it before making any reliability claim
for a release, and scope the claim to exactly the pairs the green run summary
names. A release with no green live run makes no such claim. The workflow is
also reusable through `workflow_call`. When the repository variable
`OLP_LIVE_QUALIFICATION` is set to `required`, the release workflow calls it and
forwards the live-lane secrets explicitly, and promotion needs it, so a red or
missing live run blocks the release. When the variable is unset, that release
job is skipped and claims remain fixture-scoped until a green live run is
recorded.

### Client versions and evidence

The fixture lanes execute each installed official client and record its version
against scripted upstreams. The live lanes record client versions through the
same sandboxed version probe, so the live gate has the same Bubblewrap and
native executable prerequisites, and no client process can read the live account
secrets. The live lanes send the live requests through protocol fixtures, so
they do not qualify the client program itself against a real account. Client
versions in the [fixture manifest](../../tests/qualification/clients/package.json)
identify the pinned packages. The generated configuration reports
`client_version` as `latest`. Use the run record for the version that actually
executed. Requalifying a client against a real account means running it by hand
against a local gateway and recording the client version, platform, adapter,
profile, model, protocol and transport with the result.
