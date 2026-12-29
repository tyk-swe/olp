# Code mode

Code mode lets authorized coding clients (Codex CLI, Claude Code, OpenCode, Kimi Code CLI, Qwen Code, Pi, or generic protocol clients) use enrolled subscription accounts, or explicitly configured paid API targets, behind OLP access controls at `https://olp.example/code/{slug}`. Requests keep native model identifiers by default rather than using the route slug as the model name, and one route can mix multiple subscription families.

> [!NOTE]
> **Qualification status**: Code mode fixture lanes in [qualification](../develop/qualification.md#code-mode-qualification) test lockfile-pinned official clients (`tests/qualification/clients/package.json`) against scripted upstreams. Fixture passes do not establish live vendor acceptance, entitlement, cooldown, or failover claims. Active Codex and MiniMax allowance reads remain disabled pending live qualification, and no native Codex hard token bound is proven yet.

Use [Code Mode provider plugins](code-provider-plugins.md) to install Magpie, OpenCode or pi providers, including accounts that require a local browser, CLI or desktop app. These accounts can share a pool with the native adapters below.

## Set up a client

Open **Code mode**, select your project and choose **Set up a client** on **Routes**. If someone has already published a route for you, choose **Connect** on that route instead.

Choose your coding client and an account. To add a subscription, choose its service, create the connection and sign in. If the service is missing, [install and approve its plugin](plugins.md) first. Select the model IDs your plan supports or enter them manually. Suggestions come from similar accounts in this project and do not confirm access on your account.

Choose **Just me** for your own keys, **Selected project keys** to share access, or **Use existing pool** to keep an existing pool's assignments. Review the address before publishing. You can edit it under **Route settings** until the route is created. If the client needs [protocol translation](#adapters-compatibility-shaping-and-mixed-routes), review the limitations before continuing.

![Code mode showing the account, route address and access choices before publication](../images/code-mode-access.png)

Select an existing inference key, choose to create one after publication, or select **Assign keys later**. Choose **Create and publish**. If you requested a new key, choose **Create key for this route** and copy the secret before closing the dialog. The key grants inference on this route only. If assignment fails, **Retry assignment** reuses the same key. You can also assign a key later by editing the pool in **Pools**.

Set `OLP_API_KEY` in the shell that starts your client and follow the [client instructions](#client-configuration). Publishing a route does not start the client or send a test request. To check a request, open **View activity** from the route's actions menu or the account row. **Connect** always uses the published revision, even when you have unpublished edits.

For [runner accounts](code-provider-plugins.md), choose **Connect a Magpie / community provider** to browse plugins in setup. Use **Discover** to install a provider, then **Add account** to connect it. Choose **Pair a runner** for a local computer. For paid targets, fallback or custom routing, choose **Create route manually**.

## Adapters, compatibility shaping, and mixed routes

Each native account belongs to a subscription adapter derived from its provider's plugin profile. A published route freezes its connections and serves the paths of every adapter in its revision; unqualified paths refuse before dispatch.

| Adapter | Plugin & profiles | Client paths under `/code/{slug}/` | Upstream base and paths | Clients (default first) |
| --- | --- | --- | --- | --- |
| Codex | [`codex`](../../internal/code/auth/codex/plugin/README.md) (`codex-subscription`) | `responses`, `responses/compact`, WS `responses` | `https://chatgpt.com/backend-api/codex` (`responses`, `responses/compact`) | Codex CLI |
| Claude subscription | [`claude`](../../internal/code/auth/claude/plugin/README.md) (`claude-subscription`) | `v1/messages` | `https://api.anthropic.com` (`v1/messages`) | Claude Code |
| Antigravity | [`antigravity`](../../internal/code/auth/antigravity/plugin/README.md) (`antigravity-subscription`) | `v1/chat/completions` (when `translation` is enabled) | `https://daily-cloudcode-pa.googleapis.com` (`v1internal:generateContent`, `:streamGenerateContent`) | OpenCode |
| OpenCode Go | [`opencode-go`](../../internal/code/plans/opencode-go/README.md) (`opencode-go`) | `v1/chat/completions`, `v1/messages`, `responses`, `v1/responses` | Enrolled base `https://opencode.ai/zen/go/v1`; [Go inference](https://opencode.ai/docs/console/harnesses) dispatches under `https://opencode.ai/inference/go` (`openai/v1/chat/completions`, `anthropic/v1/messages`, `openai/v1/responses`) | OpenCode, Claude Code, Codex CLI, Pi |
| OpenDesign Go | [`opendesign-go`](../../internal/code/plans/opendesign-go/README.md) (`opendesign-go`) | `v1/chat/completions`, `v1/messages`, `responses`, `v1/responses` | [OpenDesign Cloud](https://open-design.ai/help/cloud-api/) at `https://amr-link.open-design.ai` (`v1/chat/completions`, `v1/messages`, `v1/responses`) | OpenCode, Claude Code, Codex CLI |
| GLM Coding Plan | [`zai-coding`](../../internal/code/plans/zai-coding/README.md) (`zai-coding-plan`, `bigmodel-coding-plan`) | `v1/chat/completions`, `v1/messages`, `responses`, `v1/responses` | [Z.ai](https://docs.z.ai/devpack/tool/others) or [BigModel](https://docs.bigmodel.cn/cn/coding-plan/tool/others) under `/api` (`anthropic/v1/messages`, `coding/paas/v4/chat/completions`, `v1/responses`) | Claude Code, OpenCode, Codex CLI, Pi |
| MiniMax M Plan | [`minimax-plan`](../../internal/code/plans/minimax-plan/README.md) (`minimax-plan`, `minimax-plan-cn`) | `v1/chat/completions`, `v1/messages`, `responses`, `v1/responses` | [MiniMax](https://platform.minimax.io/docs/m-plan/codex) at `api.minimax.io` or `api.minimax.cn` (`anthropic/v1/messages`, `v1/chat/completions`, `v1/responses`) | Claude Code, OpenCode, Codex CLI, Qwen Code, Pi |
| Kimi Code | [`kimi-code`](../../internal/code/plans/kimi-code/README.md) (`kimi-code`, `kimi-code-cn`) | `v1/chat/completions`, `v1/messages`, `responses`, `v1/responses` | [Kimi](https://www.kimi.com/code/docs/en/kimi-code/models.html) under `api.kimi.ai/coding` or `api.kimi.com/coding` (`v1/messages`, `v1/chat/completions`, `v1/responses`) | Claude Code, OpenCode, Codex CLI, Kimi Code CLI, Pi |
| Qwen Token Plan | [`qwen-token-plan`](../../internal/code/plans/qwen-token-plan/README.md) (`qwen-token-plan`, `qwen-token-plan-cn`) | `v1/chat/completions`, `v1/messages`, `responses`, `v1/responses` | [Model Studio](https://www.alibabacloud.com/help/en/model-studio/codex) in Singapore or [Beijing](https://help.aliyun.com/zh/model-studio/codex) (`apps/anthropic/v1/messages`, `compatible-mode/v1/chat/completions`, `compatible-mode/v1/responses`) | Claude Code, OpenCode, Codex CLI, Qwen Code, Pi |

### Automatic request handling

OLP checks the request against the account selected for each attempt. For example, Claude Code sending Messages to GLM keeps its own prompts and tools. The same client reaching a Codex subscription needs a route with translation enabled.

- **Pass-through mode** applies when the client headers, native endpoint and decoded request structure agree with a supported combination. OLP preserves the original body bytes and compression, query string and client headers. It skips identity generation, prompt and tool rewriting, and beta suppression. Unknown native fields are preserved.
- **Compatibility mode** applies to other valid requests. OLP runs the selected adapter's compatibility profile and translates only when the published route allows it. Antigravity always needs conversion. The existing `codex_cli_identity` option also forces compatibility mode on Codex subscriptions.

Both modes authenticate the caller, enforce account and model permissions, and send the enrolled account's credential upstream. OLP removes gateway credentials and proxy headers. Model aliases, removal of OLP reasoning state, required authentication headers and account isolation still apply. OpenCode Go can use Pi's session affinity for its required session header. Invalid requests and ambiguous conversation identities still fail before dispatch.

Client recognition is a format check. It does not authenticate the software, change account selection or establish entitlement. OLP checks native session headers for Claude Code and OpenCode, originator or session information for Codex, and platform and version headers for Kimi Code CLI. On custom gateways Kimi Code CLI, Pi and Qwen Code can also be recognized by their User-Agent and JavaScript SDK headers. HTTP requests must also have JSON content and a matching Messages, Chat Completions or Responses body. Codex WebSockets are checked at upgrade and again for each generation.

### Client-compatibility shaping

The following profiles describe compatibility mode. Paid API targets and community runners keep their own dispatch behavior.

- **Claude subscription**: Normalizes Claude Code session/device/account/beta/billing/system markers, aliases non-native tool names upstream and restores them in replies, and uses Node TLS fingerprinting + wire header ordering.
- **Codex**: All Codex traffic uses Chrome uTLS egress (HTTP/2 with HTTP/1.1 fallback for HTTP requests, HTTP/1.1 for WebSocket upgrades) with per-account session isolation, proxy/cross-client header scrubbing, account-scoped `X-Codex-Turn-State` handling, per-account dispatch pacing with escalating transient cooldown backoff, and headroom/load-aware account pooling for new conversations. Native Codex CLI requests keep their own identity headers and body unless `codex_cli_identity`, translation, or cross-account session isolation applies; non-Codex and translated requests are automatically shaped with a deterministic per-account Codex CLI identity, UUID session/thread identifiers, cache keys, zstd request compression (falling back and caching refusals), and Responses body normalization.
- **Antigravity**: Wraps requests in the Cloud Code Assist envelope (`project`, `model`, `request`, `cascade`, `trajectory`) with Antigravity headers and rewrites cross-client prompt phrases.
- **OpenCode Go**: Sets OpenCode CLI user-agent, project, session, affinity, and tracing headers and strips Claude billing metadata.
- **Kimi Code**: Sets Kimi CLI device/client headers on Chat Completions; Messages uses coding-plan shaping.
- **OpenDesign Go**: Suppresses the Go default User-Agent, strips Claude billing metadata, and omits previously rejected Anthropic beta headers.
- **GLM, MiniMax, Qwen**: Suppress Go default User-Agent, strip Claude billing metadata, omit previously rejected Anthropic beta headers, and project GLM failure envelopes into standard HTTP errors.

### Mixing subscriptions

A pool may hold accounts of several adapters, and a route may list models from all of them. Each request routes to an account whose adapter serves its path and model (`code_operation_unsupported` otherwise). A conversation tree uses at most one account per subscription family so a vendor's state stays on one account.

| Client | Paths used | Models reachable on a mixed route |
| --- | --- | --- |
| Claude Code | `v1/messages` | Claude, OpenDesign Go, GLM, MiniMax, Kimi, Qwen, OpenCode Go models, streaming paid Messages targets, and with `translation` every other subscription model |
| OpenCode | `v1/chat/completions`, `v1/messages`, `v1/responses` | All coding plans, all OpenCode Go and OpenDesign Go models, streaming paid targets, and with `translation` Codex (`olp-codex`), Claude (`olp-claude`) and Antigravity `gemini-*` (`olp-antigravity`) |
| Codex CLI | `responses`, `responses/compact` | Codex subscriptions (HTTP/WS), all six key-based plans and streaming paid Responses targets (HTTP only). Only Codex serves compact requests. Other subscriptions require HTTP translation |

## Operator workflow

Code accounts, pools, routes, and budgets are project-owned and require `configure` and project change authority. For [safe retries and concurrent edits](access.md#mutation-and-audit-boundaries), use the optional `Idempotency-Key` header on creates, allowance reads, publications and binding retirements, and `If-Match` on updates, drain and publication. All lifecycle actions avoid synthetic inference.

1. **Enroll or import credentials**: Enroll via the provider's plugin grant flow (Codex device sign-in; Claude headless `code#state` callback; Antigravity headless Google PKCE with operator `client_id` and masked `{"callback_url","client_secret"}`; OpenCode Go and coding plans paste a vendor key stored with a SHA-256 principal fingerprint). For one-time migration of existing local credentials (stop using local copies after import; OLP owns refresh afterward), use the import endpoint or console action:

   | Adapter | One-time import endpoint | Exact JSON schema & enrollment guide |
   | --- | --- | --- |
   | Codex | `POST /api/v1/providers/{provider_id}/codex-import` | [Codex plugin README](../../internal/code/auth/codex/plugin/README.md) |
   | Claude | `POST /api/v1/providers/{provider_id}/claude-import` | [Claude plugin README](../../internal/code/auth/claude/plugin/README.md) |
   | Antigravity | `POST /api/v1/providers/{provider_id}/antigravity-import` | [Antigravity plugin README](../../internal/code/auth/antigravity/plugin/README.md) |

2. **Create code accounts**: Specify `project_id`, `provider_id`, `credential_id`, `name`, `enabled`, explicit `models`, optional `max_concurrency` (fleet-wide active generation cap), and adapter-specific fields: **Extra Usage (Kimi)** (`extra_usage_enabled`) for Kimi Code, or **Subscription cycle anchor** (`cycle_anchor`, `YYYY-MM-DD`) for Qwen Token Plan.
3. **Create pools**: Assign accounts (with integer `account_weights`, default 1) and explicit API keys. A `shared` pool has no owner; a `personal` pool names `owner_user_id` and accepts only that owner's keys.
4. **Create and publish routes**: Set `slug`, `pool_id`, `models`, `enabled`, and optional route policies below, then publish to freeze connections. Republish whenever adding a new provider connection to the pool.
5. **Distribute client configuration**: Share an OLP inference key (`OLP_API_KEY`) and the generated client snippet (never contains keys). Inspect eligibility, bindings, attempts, decisions, refusals, and token windows in **Code mode**.

### Management surface

| Operation | Endpoint |
| --- | --- |
| Accounts | `GET` and `POST /api/v1/code/accounts`, `PUT /api/v1/code/accounts/{id}` |
| Pools | `GET` and `POST /api/v1/code/pools`, `PUT /api/v1/code/pools/{id}` |
| Routes | `GET` and `POST /api/v1/code/routes`, `PUT /api/v1/code/routes/{id}` |
| Budgets | `GET` and `POST /api/v1/code/budgets`, `PUT /api/v1/code/budgets/{id}` |
| Drain / resume account | `PUT /api/v1/code/accounts/{id}/drain` |
| Active allowance read | `POST /api/v1/code/accounts/{id}/allowance-reads` |
| Publish & inspect route revisions | `POST /api/v1/code/routes/{id}/publish`, `GET /api/v1/code/routes/{id}/revisions` |
| Preview client support before publication | `POST /api/v1/code/client-compatibility` |
| Generate client configuration | `GET /api/v1/code/routes/{id}/client-config?gateway_url=...&client=...&platform=...&model=...&plan_model=...&small_model=...` |
| Inspect or retire a binding | `GET /api/v1/code/bindings`, `POST /api/v1/code/bindings/{id}/retire` |
| Diagnostics | `GET /api/v1/code/attempts`, `GET /api/v1/code/decisions`, `GET /api/v1/code/refusals`, `GET /api/v1/code/token-windows` |

## Route policies

### Exact model aliases and model recovery pools

Enable `model_rewriting: true` to configure:

- **Exact model aliases** (`aliases: {"team-code": "native-model"}`): Rewrites only the protocol model name for new conversations while preserving replies under the public alias. Existing conversations keep their pinned target.
- **Model recovery pools** (`model_pools: {"team-code": ["native-main", "native-alternate"]}`): Requires `initial_recovery_attempts` of 1 or 2. On recovery, tries another eligible account for the pinned model first, then configured alternates in order.

### Portable conversation recovery

Setting `initial_recovery_attempts` to 1 or 2 (default 0) permits bounded retries on a root conversation when a rejection proves nonexecution before any output bytes are sent (currently Codex HTTP 401 `authentication_error`/`invalid_api_key` after up to 10s grant refresh wait, and HTTP 429 `usage_limit_reached`), provided all prior attempts finished, the tree has a single model pin and no children, is not WebSocket-owned, and carries complete portable input (no `previous_response_id`, turn-state headers, compaction, assistant/tool history, opaque items, stored prompts, or server tools; otherwise returns `code_recovery_unsafe`). Accepted, partial, stream, or transport failures never replay.

### Cross-protocol translation and identity policies

Translation and identity options are disabled by default and frozen per published route revision.

**Translate between client protocols** (`translation: true`) lets a client reach a model whose account speaks another protocol. Within one account, a native endpoint always wins over translation. Across accounts, every account that serves the model natively or through translation is eligible, and the usual pool ordering picks among them. Translation runs over HTTP only. WebSocket Responses and `responses/compact` stay native, and generated Codex CLI configuration sets `supports_websockets = false` for translated models.

| Client path | Translated upstreams, in preference order |
| --- | --- |
| `responses`, `v1/responses` | Same-protocol endpoint on another path, Messages, Chat, Antigravity Gemini |
| `v1/messages` | Responses (including Codex), Chat, Antigravity Gemini |
| `v1/chat/completions` | Messages, Responses (including Codex), Antigravity Gemini |

Requests and replies go through the same codecs as `transformed` gateway routes, so text, images, documents, function tools, tool results and structured output translate as described in [What translation drops or refuses](compatibility.md#what-translation-drops-or-refuses). Code mode adds these rules.

- **Refused** with `422 code_translation_unsupported_semantics`: Anthropic server tools (`web_search_*`, `web_fetch_*`, `code_execution_*`), a `tool_choice` that forces a Responses hosted tool, Chat `n` other than 1, `previous_response_id`, `conversation`, `X-Codex-Turn-State` and request trailers.
- **Dropped** because they carry no model semantics or no other protocol can express them: `service_tier`, `store`, `include`, `client_metadata`, `metadata`, `user`, `safety_identifier`, `prompt_cache_key`, `prompt_cache_retention`, the Messages `?beta=true` query, the client's `Anthropic-Beta` tokens and Anthropic `context_management`. Offered Responses hosted tools (`web_search*`, `file_search`, `local_shell`, `computer_use*` and the like) and `namespace` tool groups are left out, so the model only sees function and freeform tools. `text.verbosity` is kept on Responses upstreams and dropped elsewhere. `parallel_tool_calls` is dropped for Antigravity Gemini, which cannot express it.
- **Codex freeform tools** such as `apply_patch` (`type: "custom"`) become function tools with one string `input` parameter whose description carries the tool's grammar, and `custom_tool_call` history becomes function calls. Replies map calls to those tools back to `custom_tool_call` items, so Codex CLI applies patches as it does natively.
- **Reasoning controls** map to the nearest level the upstream declares that is not above the request, or the lowest declared level when none is below. An Anthropic `thinking.budget_tokens` heading to another protocol first maps to a level (below 4096 `low`, below 16384 `medium`, below 32768 `high`, otherwise `xhigh`) unless the request also sets an explicit effort, which wins.
- **Output limits**: Messages upstreams require `max_tokens`. A missing limit is filled from the target model's `max_output_tokens`, then `context_length`, and otherwise 32000, the limit Claude Code itself sends. Token-rate reservations for a translated request reserve the caller's cap when the upstream keeps it and the filled limit otherwise. A rate-limited connection to a Chat, Responses or Gemini upstream refuses with `503 code_output_limit_unavailable` when the model has no output metadata.
- **Reasoning across turns** follows the [shared translation rules](compatibility.md#reasoning-across-turns). Responses and Messages clients automatically carry sealed state on ordinary replies and tool calls. Chat clients can [opt in](clients.md#stateless-chat-reasoning). Keep the full assistant output, including empty thinking blocks and encrypted items. The same account and model can resume the original reasoning. Moving to another account or model drops it and keeps the visible conversation. Adaptive thinking stays enabled when a turn has no thinking block.

OpenCode reaches an adapter that has no native OpenCode provider through a generated Chat provider named `olp-<adapter>`, such as `olp-codex`, `olp-claude` or `olp-antigravity`. Claude Code and Codex CLI use their normal generated configuration.

- **Enable Codex CLI identity compatibility** (`codex_cli_identity: true`): Opts native Codex HTTP and WebSocket traffic into Codex CLI compatibility shaping (headers and body normalization). Attempt diagnostics record `codex_cli_identity_enabled`.

### Paid API targets and paid fallback

Enable `paid_participation: true` to bind specific native models to active same-project metered provider slots (must support native HTTP Responses, Messages, or Chat Completions without defaults, overrides, caller credentials, or plugin wrappers; no compaction, prewarming, or WebSockets):

- **Direct paid targets** (`paid_targets`): Always route the mapped native model to the paid provider/slot (takes precedence over subscriptions).
- **Subscription-first paid fallback** (`paid_fallback_targets`, requires `initial_recovery_attempts` 1 or 2 and mutually exclusive with `paid_targets`): Routes to subscriptions first and falls back to the paid target only on a portable root when no eligible subscription exists or after a proven nonexecution auth/quota rejection.
- Paid targets enforce known pricing, rate cards, and every monetary budget (tracked with `paid_binding_id`, `paid_provider_id`, `paid_slot_id`, and `paid_monetary_state`). Unsettled paid attempts with missing usage hold durable monetary exposure until resolved. Generated companion models must be all-subscription or all-paid.

For a direct HTTP connection to a paid provider, OLP decodes compressed
`text/event-stream` responses before removing applied credentials from error
events. It forwards the decoded stream without the upstream `Content-Encoding`
or `Content-Length`. An unsupported encoding fails before streaming. A read
or frame decoding error can end the stream after earlier events have arrived.
Check the paid attempt's usage and settlement before retrying an interrupted
request.

A paid target can also set `runner_id` for an explicitly activated metered plugin account in the pool. The provider and slot remain the billing and limits authority. Only the runner sends the inference request. See [billing and activation](code-provider-plugins.md#pair-and-activate).

### Research tools

Enable **Research tools (Z.ai MCP)** in the route editor or bind one enabled global `zai-coding-plan` account in the route's pool via `tools: {"account_id": "...", "services": ["search", "reader", "zread"]}` to expose Streamable HTTP MCP endpoints independently of coding models or inference health:

| Service | Route endpoint | Upstream service (`https://api.z.ai/api/mcp/.../mcp`) | Exposed tools |
| --- | --- | --- | --- |
| Search | `/code/{slug}/mcp/search` | `web_search_prime` | `webSearchPrime` |
| Web reader | `/code/{slug}/mcp/reader` | `web_reader` | `webReader` |
| Repository research | `/code/{slug}/mcp/zread` | `zread` | `search_doc`, `get_repo_structure`, `read_file` |

Authorized keys (`inference` + route + pool) get generated MCP snippets for Codex (`[mcp_servers."olp_<slug>_<service>"]`), OpenCode (`mcp`), and Claude Code (companion `.mcp.json` in `additional_files`), all reading `OLP_API_KEY`. Sessions are shared across replicas (1h idle / 24h max, 32 per key, 10,000 per installation; 2m timeout, 1 MiB input, 8 MiB output, 1 MiB SSE event), authenticate SSE resume IDs, answer upstream MCP pings locally, and never replay dispatched calls or affect inference health.

## Client configuration

`POST /api/v1/code/client-compatibility` takes `project_id`, a subscription or runner `adapter` and a list of `models`. Each entry in the returned `models` list contains the requested `model`, its `native_clients` and all clients supported with translation enabled in `translated_clients`. This read-only check uses the adapter's protocol rules. It does not contact the provider or check live account availability.

`GET /api/v1/code/routes/{id}/client-config` generates platform-specific fragments (`platform=linux|macos|windows`, reading `OLP_API_KEY`, never embedding secrets). Use `GET /code/{slug}/models` or `GET /code/{slug}/v1/models` with an authorized `inference` key to see models, clients, paths and transports available on that code route. The ordinary `GET /v1/models` endpoint lists inference route slugs and requires `models_read`.

Choose the main model from the selected client's list. Claude Code and OpenCode also accept `plan_model` and `small_model`. Each defaults to the main model. The selected models must be reachable in one conversation without mixing direct paid and subscription models. Codex CLI, Kimi Code CLI, Qwen Code and Pi accept only the main model.

### Codex CLI

Use [`olp code-setup`](../operate/automation.md#codex-setup-for-code-mode)
or edit `$CODEX_HOME/config.toml` (`~/.codex/config.toml` by default).
Set the top-level `model_provider = "olp"` and `model` to the generated
values. Replace the `[model_providers.olp]` table and merge any generated
`mcp_servers` tables by name, keeping unrelated settings and servers.
The provider uses Responses at `https://olp.example/code/{slug}` and reads
`OLP_API_KEY` from the environment.

Keep the generated `supports_websockets` value. OLP enables it only when
the selected model advertises WebSocket support on `responses`. Regenerate
after switching models to update the transport and `X-OLP-Code-Model` together.

### Claude Code

Source the generated `olp-claude.sh` or `olp-claude.ps1` in the shell that
starts the client. It sets `ANTHROPIC_AUTH_TOKEN` from `OLP_API_KEY`,
`ANTHROPIC_BASE_URL` to the code route and the main, planning, background
and subagent models. A separate planning model selects `opusplan`.
Generations are bounded to ten minutes. The gateway does not serve
`HEAD /api/hello` or `count_tokens` on the code route.

### OpenCode

Merge the generated provider entries into the project's `opencode.json`
or `opencode.jsonc`. Keep `{env:OLP_API_KEY}` as the key reference. Copy
`enabled_providers`, the model lists, `model`, `small_model` and
`agent.plan.model` even when planning uses the main model. Preserve other
agent settings.

### Kimi Code CLI, Qwen Code and Pi

Export `OLP_API_KEY` before launching any of these clients. Merge the generated settings with existing files.

| Client parameter | Setup | Supported plans in setup |
| --- | --- | --- |
| `kimi-code-cli` | In [`~/.kimi-code/config.toml`](https://www.kimi.com/code/docs/en/kimi-code-cli/configuration/config-files), set the default model and merge the provider and model tables. Adjust the 262144-token context setting if your account has a different limit. | Kimi Code |
| `qwen-code` | Merge the OpenAI-compatible model and authentication selection in [`~/.qwen/settings.json`](https://qwenlm.github.io/qwen-code-docs/en/users/configuration/model-providers/). | Qwen Token Plan and MiniMax |
| `pi` | Merge the `olp` provider into [`~/.pi/agent/models.json`](https://docs.pi.dev/latest/models-configuration) and select the model using `/model`. | OpenCode Go, GLM, MiniMax, Kimi Code and Qwen Token Plan |

These clients use Chat Completions by default, except Pi on MiniMax, which uses Messages. Request recognition is separate from conversation pinning. Without a recognized conversation identifier or explicit affinity, requests use the generic HTTP rules below.

## Conversations, status, draining, and limits

### Generic access and recognized client lineage

Generic clients can call `/code/{slug}/responses` or `/code/{slug}/v1/{responses,messages,chat/completions}` directly with `Authorization: Bearer $OLP_API_KEY` (or `X-API-Key` on Messages). Without affinity, each HTTP call starts an independent conversation; send `X-OLP-Code-Affinity` (<= 256 bytes, required on generic WebSockets) to pin an account across turns.

The following clients carry conversation and child lineage automatically.

| Client | Conversation | Child conversation |
| --- | --- | --- |
| Codex | `thread-id`, `session-id`, `session_id` header or `client_metadata.thread_id` | `x-codex-parent-thread-id` + `x-openai-subagent` (header or `client_metadata`) |
| Claude Code | `x-claude-code-session-id` | `x-claude-code-agent-id` under `x-claude-code-parent-agent-id` or session |
| OpenCode | `x-opencode-session-id` | Under `x-opencode-parent-session-id` |

Every generation rechecks live key, project, route, pool, grant, and limit authority (WebSocket upgrades do not grant lasting authority). `previous_response_id` stays bound to its producing account (`code_response_account_conflict` on mismatch), and unresolved child threads fail with `code_parent_unresolved` (fresh `codex exec review` requires the root WebSocket handshake to reach OLP first).

### Thread status and account draining

Read `GET /code/{slug}/status` or `GET /code/{slug}/v1/status` with the
client's key and conversation header from the table above. Generic clients
use `X-OLP-Code-Affinity`. The gateway reports `available`, `unavailable` or
`unknown` from local evidence without contacting the provider or reserving
capacity. The response includes `checked_at` and `last_observed_at`.
When a retry time is available, the response includes `retry_at`
and `Retry-After`. Unknown or foreign threads return `404 code_thread_not_found`.

For a Claude Code `statusLine` script, set `OLP_CODE_STATUS_URL` to the full
status URL and make `OLP_API_KEY` available to the script.

```sh
#!/bin/sh
session=$(jq -r '.session_id // empty')
[ -n "$session" ] && [ -n "${OLP_API_KEY:-}" ] && [ -n "${OLP_CODE_STATUS_URL:-}" ] || { printf 'OLP unknown'; exit 0; }
curl -fsS --max-time 2 "$OLP_CODE_STATUS_URL" -H "Authorization: Bearer $OLP_API_KEY" -H "X-Claude-Code-Session-Id: $session" \
  | jq -er '"OLP \(.status)" + (if .retry_at then " retry \(.retry_at)" else "" end)' || printf 'OLP unknown'
```

Choose **Drain** to stop new roots, new model pins and recovery on the
account while letting existing pins finish. **Resume routing** reverses the
drain. Both use `PUT /api/v1/code/accounts/{id}/drain` with `If-Match`.
Drain state stays local to the installation. To retire a binding tree, use
`POST /api/v1/code/bindings/{id}/retire` with an `Idempotency-Key`.

### Limits, cooldowns, and accounting

Subscription traffic uses shared request/token rate and concurrency admission (`429 code_account_busy` or WS close `1013` when an account hits `max_concurrency`; abandoned slots expire after 11 minutes) and excludes ordinary USD spend limits. Optional hard token budgets require an adapter-proven conservative bound (`code_token_bound_unavailable` otherwise), settle once from final usage (Chat Completions needs `stream_options.include_usage`), leave missing usage as durable uncertainty, and block further budgeted admission on `bound_violation`.

On upstream rejections, OLP parses bounded error bodies (up to 64 KiB) into typed cooldowns (`quota`, `entitlement`, `rate`, `capacity`, `concurrency`) scoped to `credential` or `model`, honoring valid `Retry-After` (default 1 minute) and supporting up to 2 short in-place retries (`200ms` to `2s`) when an adapter marks a transient rejection retryable:

| Classifier | Triggered statuses & key classifications |
| --- | --- |
| **Codex** | 429 `usage_limit_reached` (credential `quota`, parses `resets_at`/`resets_in_seconds`); `turn_rate_limit_exceeded`, `model_at_capacity` (model `capacity`) |
| **Claude subscription** | 529 model `capacity`; 429 unified headers (`Anthropic-Ratelimit-Unified-*` 5h/7d/overage) and JSON `overloaded_error`, `rate_limit_error`, `billing_error` |
| **Antigravity** | 403 `PERMISSION_DENIED` (`TOS_VIOLATION`/`ACCOUNT_SUSPENDED` deactivates credential); 429 `MODEL_CAPACITY_EXHAUSTED`, `RESOURCE_EXHAUSTED`, `QUOTA_EXHAUSTED`, `RATE_LIMIT_EXCEEDED` |
| **OpenCode Go** | 403/429 quota, rate, overload, and denied codes (records `allowance_charge` observation only) |
| **OpenDesign Go** | 402 `quota_exhausted`/`insufficient_quota`/`insufficient_balance` (credential `quota`); 403 `tier_request_kind_not_entitled`/`tier_model_not_entitled` (model `entitlement`); 400/429 `tier_limit_exceeded` membership concurrency/RPM limits (credential `concurrency`/`rate` with reset); 429 `model_limit_exceeded` (model `quota` with reset), `rate_limit_exceeded` (credential `rate`); 503 `upstream_rate_limited` (model `capacity`) |
| **GLM Coding Plan** | 429 codes `1308`/`1310`/`1316`..`1321` (credential `quota` + RFC3339 message reset), `1302` (`rate`), `1311` (model `entitlement`), `1305` (model `capacity`) |
| **Kimi Code** | 429 quota/credit/Extra Usage (`quota`), concurrency (`concurrency`), rate (`rate`), overload (model `capacity`) |
| **MiniMax M Plan** | 429 `2056`/`2067` (`quota`), `2061` (model `entitlement`), `2062`/`1002`/`1039` (`rate`) |
| **Qwen Token Plan** | 429 `insufficient_quota` (`quota`, extends to next monthly UTC midnight reset when `cycle_anchor` is set), `Throttling.RateQuota` (`rate`) |
| **Edge challenges (all adapters)** | Cloudflare 403 challenge and 400/403 `"user location is not supported"` (10s minimum cooldown + edge pool eviction) |

WebSocket close codes `1011`..`1014` mark an account `unavailable` for 1 minute; other transport failures record `transport_error` without cooling the account.

## Fidelity, privacy, vendor terms, and shared policies

- **Header and body handling**: OLP strips caller auth (`Authorization`, `ChatGPT-Account-ID`, `Cookie`, `X-API-Key`, `X-Goog-API-Key`), all `X-OLP-*` headers, and hop-by-hop headers, injects the serving adapter's upstream auth (`Authorization: Bearer`, plus `ChatGPT-Account-ID` for Codex, `Anthropic-Beta: oauth-2025-04-20` for Claude, or `X-Api-Key` for Kimi Messages), and preserves unshaped payload fields and stream event order. Diagnostics never store prompts, outputs, reasoning, tool payloads, raw headers, or credentials.

> [!WARNING]
> Using a gateway, sharing subscription accounts or changing client identity can violate provider terms and lead to suspension. Neither forwarding mode guarantees acceptance or prevents suspension. You are responsible for deciding whether your usage is allowed. [Kimi](https://www.kimi.com/code/docs/en/kimi-code/community-guidelines.html) prohibits altering client identity, [Z.ai](https://docs.z.ai/devpack/faq) restricts plan usage to supported tools, and [Anthropic](https://code.claude.com/docs/en/legal-and-compliance) and [Google Antigravity](https://antigravity.google/docs/faq/) restrict third-party use of subscription credentials.

- **Shared gateway policies**: Code mode enforces the installation's [end-user identity](access.md#end-user-identity) (HMAC digest filterable on attempts/refusals; changes return `409 code_end_user_changed`), [attribution requirements](access.md#attribution-requirements-and-pinned-labels) (`409 code_attribution_changed`), [workload JWT identity](access.md#workload-jwt-identity) (`code_workload_changed`, 5s WS recheck), and [per-route `max_body_bytes`](../develop/gateway.md#per-route-request-sizes).
