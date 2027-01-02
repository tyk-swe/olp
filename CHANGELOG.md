# Changelog

All notable changes to OpenLLMProxy are recorded here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/). Versions follow
semantic versioning and take their source from root `package.json`. The
`console/package.json`, `deploy/helm/Chart.yaml` and release image versions agree.

During 0.x, releases may change the management API, configuration and storage
formats without compatibility or upgrade guarantees.

## [Unreleased]

### Added

- The provider wizard can activate and publish one selected model in a single
  action. **Models** now supports editing capabilities in the console.
- Managed containerized [Code Mode provider plugins](docs/use/code-provider-plugins.md)
  (Magpie, OpenCode and pi) can be installed from **Plugins** and **Code mode**
  and run on Docker (`olp plugin-docker-proxy`), Kubernetes or paired local
  computers via `olp-runner`.
- [OpenDesign Go](internal/code/plans/opendesign-go/README.md) coding plan
  support and signed plugin index entry.
- Guided [Code Mode](docs/use/code-mode.md) client setup checks client
  compatibility before publication, creates route-scoped API keys inline and
  links routes and accounts to filtered activity diagnostics.
- [Overview](docs/use/console.md#overview) shows hourly request counts, recent
  requests and gateway status. Open Usage for the same window or select a
  request to inspect its timeline.
- [Translated generation](docs/use/compatibility.md#reasoning-across-turns)
  can carry private reasoning across turns in the client's conversation
  history. Chat Completions clients can opt in with `chat-reasoning-v1`.
- [OTLP ingestion](docs/operate/observability.md#inbound-otlp-trace-ingestion)
  accepts JSON as well as protobuf. Outbound traces include span status
  and the metrics endpoint reports trace pipeline activity.
- Code-mode translation carries an upstream's private reasoning through tool
  loops for Claude Code and Codex CLI. Codex encrypted reasoning and Claude
  thinking blocks return to the same account and model inside a sealed
  envelope the client echoes, and OLP stores none of it.
- Provider connections and credential slots support optional
  `input_tokens_per_minute` and `output_tokens_per_minute` limits alongside
  combined `tokens_per_minute`.
- Project notification rules support the `spend.spike` event.
- Installation branding supports an accessible brand color (`accent`) and
  displays installation identity on signed-out pages, browser tab titles and
  the favicon.
- `olp init-secrets` creates the master-key ring, authentication HMAC key,
  setup token, `olp_plugin_proxy_token`, database password and `pgpass` without
  overwriting existing files, and `olp setup-token` prints the first-owner
  setup link and token.
- The Helm chart generates a setup token Secret when
  `config.bootstrapTokenSecretName` is empty, and `GET /api/v1/setup/status`
  reports `bootstrap_token_configured`.

### Changed

- **Breaking change.** Permitting a native MCP executable and creating a
  delegation consent now require an owner or manager browser session with
  recent authentication. Without it both answer `428`, and management tokens
  can no longer call either operation.
- **Breaking change.** `PUT /api/v1/sinks/{sink_id}` without `enabled` answers
  `422` instead of enabling the sink. `GET /api/v1/code/accounts` with
  `pool_id` requires `project_id`, plugin approval requires `origins`, and
  media content downloads require `variant`.
- Organization member updates enforce `If-Match`, creating the OIDC
  configuration answers `201`, and a refused A2A task cancellation answers
  `409 a2a_task_not_cancelable`.
- The prompt editor has separate required and optional variable inputs, and
  the Personal keys tab can choose the default budget group.
- `PATCH` on an HTTPS webhook sink accepts `credential_patch`, which rotates
  the signing secret or a header and keeps the rest of the stored credential.
- Secret-store lookups are limited to five seconds.
- **Breaking change** for users of the [generated inference Go client](inference/client.gen.go).
  `StreamGeminiContentWithPromptResponse.JSON200` and `GetJSON200()` now use
  `*[]map[string]any` for [Gemini's streamed JSON array](docs/use/compatibility.md#gemini-surface).
  Implementations of `ClientInterface` and `ClientWithResponsesInterface` need
  the JSON trace methods `ExportTraces` and `ExportTracesWithResponse`, respectively.
- The management client, CLI and MCP now require the server's
  [idempotency key for retrying failed batch lines](docs/operate/automation.md#generated-commands).
- **Breaking change** for clients of `GET /api/v1/pricing/revisions` and
  `GET /api/v1/rate-cards/{rate_card_id}/revisions`. Both endpoints now return
  summaries with `price_count` and `currency` by default. Add
  `include_prices=true` to the query to keep receiving the `prices` array.
- Route targets now support paged model search. Routing previews identify the
  published release and report the local installation sequence. Health shows
  the cost accounting check and the end of an affected budget window.
- Run `olp migrate` before starting this version. Key-only authority refreshes
  can reuse unchanged data, and new video jobs can resolve historical targets
  from indexed release entries.
- Guardrail compilation sizes key indexes by project. Editing a field in a
  long conversation skips building pointers for unchanged messages, and
  per-million token pricing avoids converting charges to decimal text.
- The [reviewed plugin index](docs/use/plugins.md#reviewed-plugin-index)
  includes a rebuilt Codex module. Its manifest version is unchanged.
  Moving a provider to the new digest requires approval and re-enrollment.
- **Breaking**. New [API keys](docs/use/access.md) default to inference and
  model discovery. Creating keys or editing route grants requires named routes,
  groups or explicit `allow_all_routes: true`. Existing keys keep their grants.
- **Breaking**. New [generation routes](docs/use/routing.md#route-fidelity)
  and configuration imports default to compatible translation. Specify
  `{"mode":"strict"}` for native execution. Direct replacements preserve
  fidelity when omitted.
- Translated generation routes use OpenAI Responses by default where supported,
  accept both `/gemini/v1/interactions` and `/gemini/v1beta/interactions`,
  preserve strict tool settings, replay, streaming events and usage across
  current SDKs, and reject unsupported requests before dispatch.
- [Code mode](docs/use/code-mode.md#automatic-request-handling) preserves
  native client requests in pass-through mode across coding plans when client
  format, endpoint and request structure match, applying compatibility shaping
  only when required.
- Hardened the Codex subscription plugin, account pooling and proxying with
  Chrome uTLS egress, deterministic per-account `codex-tui` user-agent and
  originator profiles, account-scoped `X-Codex-Turn-State`, dispatch pacing,
  headroom/load-aware pooling, and updated Claude, Codex and Antigravity
  provider formats.
- Simplified provider, model, route and API key setup across the console.
- Compose checks liveness during setup. The default `olp health-probe` still
  checks inference readiness.
- Building from source requires Go 1.27 or newer for the Kubernetes client.
  The [provider runner](docs/use/code-provider-plugins.md) now uses Bun 1.5.0.
  Update Bun on hosts that run the standalone runner.
- Compose accepts [`OLP_EGRESS_STRICT`](docs/operate/configuration.md#provider-egress-policy).
  Set it to `true` to restrict outbound requests to public HTTPS destinations
  and configured exceptions. The default remains `false`.
- The gateway accepts JSON media types ending in `+json` under `application`
  and a null Chat token limit alongside an explicit one. Transformed routes
  accept [common client defaults](docs/use/compatibility.md#explicit-client-defaults)
  such as zero penalties, empty metadata and automatic image detail.

- Management writes coordinate by scope. Configuration promotion commits all
  sections together and publishes at most one runtime generation. Gateways
  refresh authority independently of release installation. Unavailable
  diagnostic summaries can leave readiness at HTTP 200 with `degraded` status.
- Compose generates its own secrets into the `olp-secrets` and
  `olp-database-secret` named volumes on first start.
- `GET /api/v1/branding` is public for signed-out screens, `PUT /api/v1/branding`
  requires `accent`, and the session response omits installation branding fields.
- `OLP_BOOTSTRAP_TOKEN_FILE` is read on each setup attempt rather than only at
  startup.
- Configuration promotion exports and imports `openllmproxy.dev/config/v2` with
  guardrail definitions, policies and attachments.
- The console models page lives at `/models`, with the published catalog tab at
  `/models/catalog` and public project catalogs at `/catalog/public/{projectId}`.
- Code-mode routes use one `translation` policy for HTTP requests from Claude
  Code, Codex CLI and OpenCode. When enabled, OLP translates images, documents,
  function tools, Codex freeform tools such as `apply_patch` and reasoning
  levels across protocols.
- Removed legacy backward-compatibility fallbacks, empty gate baselines,
  unreferenced PR assets, and nonexistent-version migration guides across
  scripts, CI and documentation.

### Fixed

- Agents no longer exceed their own total cost limit, budget duration or
  enforcement mode through delegation, and delegated spend in background,
  batch and code-mode paths counts against the agent.
- Credentials held in an external secret store no longer answer `503` for a few
  seconds after each one-minute cache expiry.
- Streaming: Anthropic `ping` events reach clients and keep the idle timer
  alive. The playground offers mock results for streamed inline tool calls.
- Gateway: strict batch jobs report `guardrail_summary`, a provider-deleted
  Gemini file leaves the listing, a concurrent duplicate upload chunk answers
  `409`, and workflow responses omit `usage` when a turn reports none.
- Budgets: a zero-cost debit is refused once a budget is spent to its limit,
  and routing preview applies budget group limits.
- Evaluation runs cancelled on one replica stop on the replica running them,
  and a failed cancellation is reported.
- Console: saved history views keep search, payload and guardrail filters,
  exported Anthropic and Gemini snippets use working paths, batch retries reuse
  their idempotency key until the outcome is known, and clearing the
  CloudEvents source or turning off route pass-through now takes effect.
- Smaller fixes to usage reports and drill-downs, search wildcards, audit
  project attribution, grant re-enrollment cleanup, password file permissions,
  plugin staging errors and the published API contract.
- [Management readiness](docs/operate/operations.md#accounting-delivery-and-shutdown)
  returns `null` for `cost_gap_until` when no end time is known.
- Health probes use the configured guardrail plugins. Budget health checks
  can share successful results again after accounting recovers from a loss.
- The provider runner image includes the plugin ABI package needed to build
  the runner from a clean checkout.
- Building the [Compose quickstart](docs/getting-started.md#install-olp)
  includes the console source for provider credential pools and guardrail
  credentials. The previous build context omitted both directories.
- [Route previews](docs/use/routing.md#explain-and-observe) follow selectors
  and pre-dispatch fallbacks within the original attempt budget. Estimates
  account for streaming mode, output bounds and multiple completions.
- Gemini model discovery lists the native embedding methods supported by
  each strict route.
- Transformed video detail reads preserve accepted job progress and terminal
  state. Transcription accounting also uses duration reported in `usage.seconds`.
- FOCUS backlog metrics include eligible days awaiting their first claim.
  Concurrent workers skip a day if another worker already published the
  selected revision.
- Scheduled spend reports use distinct delivery keys for each rule and
  reporting period.
- Translated Responses requests keep parallel function calls of one turn in a
  single assistant message, so Chat upstreams accept the follow-up tool
  results, and accept `output_text` parts that carry an empty `annotations`
  list, as replies echoed back by clients do.

### Security

- A successful MCP tool result that echoes the stored server credential is now
  withheld, including base64-encoded blobs.
- Listing code-mode pool accounts always checks the caller is an approver on the
  project. Omitting `project_id` previously exposed other users' paired
  accounts.
- MCP grant enrollment request bodies are limited to 1 MiB.
- [Azure Key Vault](docs/operate/external-secrets.md#azure-key-vault-urls)
  secret and wrapping key URLs require a recognized vault host. Requests
  follow provider egress policy and refuse redirects.
- [MCP server edits](docs/use/agents.md#upstream-mcp-servers) and configuration
  promotion no longer reuse saved bearers or delegation keys after an endpoint
  change. Changing the issuer or audience also requires a new signing key
  binding.
- [Paid HTTP targets](docs/use/code-mode.md#paid-api-targets-and-paid-fallback)
  decode compressed event streams before scrubbing credentials from failure
  events and stop forwarding on decoder errors.

## [0.2.0] - 2026-11-03

### Added

- Multi-surface inference gateway covering OpenAI, Anthropic, Gemini and Bedrock
  surfaces, strict and transformed routing, native dialects, media codecs,
  files and batches, OCR, web search, Decisions and legacy text completions. See
  [compatibility](docs/use/compatibility.md).
- Guardrail platform with immutable definitions, policies, attachments,
  built-in detectors, external and model evaluators, confined WebAssembly
  plugins, streaming enforcement and payload capture redaction. See
  [guardrails](docs/use/guardrails.md).
- FinOps and accounting plane with multi-component list prices, commitments,
  discounts, rate cards, metering and FOCUS 1.4 exports, provider billing
  imports and spend reconciliation. See [pricing](docs/operate/pricing.md) and
  [finops](docs/operate/finops.md).
- Governed agent and MCP tool workflows, A2A JSON-RPC adapters, cloud retrieval
  bindings, opt-in encrypted response caching and signed reference catalog and
  plugin index verification.
- Subscription-backed code mode supporting Codex, OpenCode Go, Z.ai GLM Coding
  Plan, MiniMax M Plan, Kimi Code and Qwen Token Plan adapters with opt-in
  research tools and generated coding client configurations. See
  [code mode](docs/use/code-mode.md).
