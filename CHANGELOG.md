# Changelog

All notable changes to OpenLLMProxy are recorded here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/). Versions follow
semantic versioning and take their source from root `package.json`. The
`console/package.json`, `deploy/helm/Chart.yaml` and release image versions agree.

During 0.x, releases may change the management API, configuration and storage
formats without compatibility or upgrade guarantees.

## [Unreleased]

### Added

- Provider connections and credential slots support optional
  `input_tokens_per_minute` and `output_tokens_per_minute` limits alongside
  combined `tokens_per_minute`.
- Project notification rules support the `spend.spike` event.
- Installation branding supports an accessible brand color (`accent`) and
  displays installation identity on signed-out pages, browser tab titles and
  the favicon.
- `olp init-secrets` creates the master-key ring, authentication HMAC key,
  setup token, database password and `pgpass` without overwriting existing
  files, and `olp setup-token` prints the first-owner setup link and token.
- The Helm chart generates a setup token Secret when
  `config.bootstrapTokenSecretName` is empty, and `GET /api/v1/setup/status`
  reports `bootstrap_token_configured`.

### Changed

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
- Removed legacy backward-compatibility fallbacks, empty gate baselines,
  unreferenced PR assets, and nonexistent-version migration guides across
  scripts, CI and documentation.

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
