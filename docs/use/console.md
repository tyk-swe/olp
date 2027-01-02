# Console

The console is the browser interface at an installation's public origin. The signed-in member's role and project access determine which pages and actions are available. Edits to versioned resources use the last observed ETag. Browser preferences such as theme and installation bookmarks stay local. [Getting Started](../getting-started.md) covers first-owner setup and the first provider workflow.

## Layout and navigation

The left sidebar groups pages into five sections (**Gateway**, **Observe**, **Spend**, **Access**, and **Agents & Code mode**) with **Overview** and **Playground** above and **Settings** and the account menu below. **Access** starts collapsed by default. **Agents & Code mode** is progressively disclosed: it appears automatically when agents or Code mode are active on the installation, and can otherwise be revealed from **More modules** in the sidebar (its pages also stay reachable from the command palette). Open the account menu for **Your profile**. The theme toggle at the bottom switches between System, Light, and Dark, and Ctrl+K / Cmd+K opens the command palette to jump to any permitted page or creation flow (`/providers/new`, `/routes/new`, `/keys/new`, `/settings/configuration?format=litellm`, `/settings/configuration?format=portkey`, `/members/invitations`, `/investigations/new`). Multi-view pages expose addressable tabs, long forms tuck specialist fields behind Advanced toggles, and destructive actions require confirmation.

| Section | Key pages | Owning guide |
| --- | --- | --- |
| **Gateway** | Providers, Models (`Provider models` `/models`, `Published catalog` `/models/catalog`), Routes (`/routes`), Guardrails (**Checks** `/guardrails/checks`, **Policies** `/guardrails/policies`, **Where they apply** `/guardrails/attachments`, **Analytics** `/guardrails/analytics`, with **Test guardrails**), Plugins | [Providers](providers.md), [Routing](routing.md), [Guardrails](guardrails.md), [Plugins](plugins.md) |
| **Observe** | Requests (`/requests`), Trace waterfall (`/traces/[traceId]`), Health, Audit log, Notifications, Exports (`/exports`: **Telemetry exports** with vendor presets and test delivery, **Prompt capture**, **Signed usage records** with test delivery), Media jobs (`/media-jobs`), Batch jobs (`/batch-jobs`), Provider resources (`/provider-resources`, including **Cloud retrieval bindings**) | [Media](media.md), [Batch jobs](#batch-jobs), [Retrieval](retrieval.md), [Observability](../operate/observability.md), [Operations](../operate/operations.md) |
| **Spend** | Usage (`/usage`, `/usage/routing`, `/usage/reconciliation`, `/usage/calculator`), Budgets (**Installation limit**, **Budget groups**, **Increase requests**, **Pending agent spend** under `/budgets/*`, with **Enforcement mode** and inline **Threshold alerts**), Pricing (`/pricing/*`) | [Access](access.md), [Pricing](../operate/pricing.md), [FinOps](../operate/finops.md) |
| **Access** *(collapsed by default)* | API keys (`/keys`), Projects, Organizations, Members (People, Invitations, Sessions), Identity (Single sign-on, Directory sync, Workload identity, Management tokens) | [Access](access.md) |
| **Agents & Code mode** *(optional)* | Agents and tools (`/agents/toolsets`, `/agents/definitions`, `/agents/prompts`), MCP servers (`/mcp-servers`), Activity (`/activity/*`, including **Runs**, **Tool calls**, **Agent-to-agent tasks**, **Delegations**), Investigations (`/investigations`), My connections (`/agents/grants`), Code mode (`/code-mode/*`) | [Agents](agents.md), [Code mode](code-mode.md) |

## Agent workflows

- In **MCP servers**, open a server to switch between **Configuration**, **Certified tools** and **Live catalog**. [Validate tool arguments](agents.md#test-a-certified-tool) before confirming a live test.
- In **Agents and tools → Prompts**, open a prompt to inspect revisions, split traffic by label, review live metrics and [compare evaluation runs](agents.md#compare-prompt-revisions).

## Overview

On a new installation, **Set up your gateway** guides operators through a 4-step checklist: **Connect a provider**, **Create a route**, **Create an API key**, and **Send a test request**. Until you have an active provider and an enabled model, **Connect a provider** also shows **Import LiteLLM config** and **Import Portkey config** if you have the corresponding [import permissions](#settings-profile-and-branding). **API key** shows **Ready** when at least one key in your scope is unexpired, unpaused and unrevoked. The checklist stays visible until a first request is verified (through **Run connection test** in the new key dialog, **Playground** or a recorded request). Once an active route and a usable API key exist, select **Hide checklist** to collapse it into a compact bar under **Gateway** (with a direct link to the next step and **Show checklist** to expand it again). [Make a request](../getting-started.md#make-the-first-request) to confirm that your chosen key has inference access to the route.

Once a route is active (and the setup checklist is complete or collapsed), members with usage access can inspect the last 24 hours of requests when the accounting service is available. Hover, tap or use the arrow keys to inspect an hour. **Usage** opens the same time range, and **Refresh** moves the window forward.

Select a route in **Recent requests** to inspect that request’s timeline. **Gateway** links to providers, models, routes, and keys in your scope. Choose **Quickstart** to copy a client example using your gateway URL and `$OLP_API_KEY`. Select a route if several examples are available. If the example shows `your-route-slug`, replace it with an active route slug.

![Overview with two successful requests and a warning about unpriced traffic](../images/overview.png)

## Check an unexpected result

Open **Requests** (`/requests`) to filter traffic with status presets (**All**, **Errors**, **4xx**, **5xx**, **2xx**), an exact status code, **Request / Trace ID** lookup (pasting a request UUID jumps straight to its timeline; pasting a trace ID filters matching requests and exposes **Open trace**), **Session ID**, or the **Cache status** filter (`Any hit`, `Exact hit`, `Semantic hit`, `Miss`, `Bypass`). Choose **10s** or **30s** to refresh the newest page automatically. Polling pauses on older pages. Choose **Off** to stop polling or **Refresh** to check manually. Filter by **Session ID** or select a session link to see the **Session** summary. It shows matching request and error counts, total and average latency, input and output tokens, and estimated cost across all pages. When more results are available, it also shows how many requests are on the current page. Use **Clear session** to remove the filter. Each request shows a latency bar and, when a trace ID is available, a **Trace** link to `/traces/[traceId]`.

Under **More filters → Captured payload**, filter by the availability of a locally retained redacted copy. With **Read captured request payloads** permission, use **Payload search** to search unexpired copies. In Request Detail, choose **Load captured payload** to inspect a copy in **Structured** or **Raw JSON** view. A successful read records an audit entry. See [Payload capture](../operate/observability.md#payload-capture) for retention and export permissions.

Select a request to open Request Detail and compare the final status with each provider attempt; a successful request can have a failed attempt before it. From the Request Detail header, members with `POST /api/v1/playground` permission can choose **Open in Playground** to launch `/playground` pre-populated with the request's `route`, `surface`, and `operation` query parameters (and replay a locally retained payload when available and permitted). **Export code** opens a dialog generating metadata-only `curl`, `Python`, and `TypeScript` templates using placeholder message content and `$OLP_API_KEY` for supported OpenAI, Anthropic, and Gemini generation requests—production prompts, responses, and real API keys are never included.

Open the trace waterfall explorer at `/traces/[traceId]` from any request's **Trace** link, the **Open trace** filter action, or an agent run's **Linked spans** view. The waterfall displays server-computed summary totals (**Total duration**, request and span counts, **Tokens**, **Estimated cost**, and **Errors**), an interactive timeline with a request/span inspector linking to **Open request detail** or **Open agent run**, truncation notices whenever requests or spans exceed response limits (while header totals continue to reflect the full trace), **Copy trace ID**, and **Open in external viewer** when **Trace URL template** is configured. On an agent run detail page (`/activity/runs/{run_id}`), the **Linked spans** section provides a **Waterfall** and **Table** view toggle so operators can inspect the span hierarchy inline or switch to **Table** view to paginate older spans and follow trace links to `/traces/[traceId]`.

Under **Health** (`/health`), the page header provides live refresh controls to **Pause updates** or **Resume updates**, display the polling interval and last-checked timestamp, and trigger a manual **Refresh**. Compare **Active health check** with **Last connection test**: the active check shows the sampled model, status and observation time when a probe has run, while the connection test shows the result of the operator’s last manual test.

When a provider card shows **Circuit breaker** with **Open until** and a date,
authorized managers can choose **Reset circuit** after fixing the cause.
See [reset a provider circuit](routing.md#reset-a-provider-circuit) for the
permissions and the cooldowns this clears.

Open **Audit log** (`/audit`) to filter administrative events with searchable pickers for **Action** and (under **More filters**) **Resource type** (both with custom-entry fallback) and **Done by**, alongside **Outcome** and **Resource ID** filters. The **From** and **To** date-time inputs display a `Local time (<TZ>)` hint matching your browser time zone. In the results table, resource IDs render as clickable entity links (when you have permission to view the target) with an inline copy button.

Choose **View diff** in the **Changes** column to inspect redacted before and after values when available. **Export CSV** and **Export JSONL** download all matching audit events within the [audit export limits](../operate/observability.md#audit-exports).

In **Usage**, compare feedback trends and the score distribution with cost and latency. Multiple ratings on one request contribute separately to the weighted score and count once toward rated requests. If all weights are zero, the score is the arithmetic mean. Unrated groups have no score. The reports at `GET /api/v1/usage/feedback` and `GET /api/v1/usage/feedback/breakdown` use the request time and the retained request history. Check coverage before comparing periods.

If **Usage** reports unpriced traffic, check the applicable [price revision](../operate/pricing.md) and the request's usage evidence. Inspect **Data pipeline details** for pending acknowledgements or lag before reconciling totals.

If a key with available budget gets `cost_accounting_incomplete`, open
**Health → Request metadata**. Check **Cost admission accounting** alongside
consumer health. An accounting gap can outlast the backlog. The
[runbook](../operate/operations.md#accounting-delivery-and-shutdown) explains
how to read the affected window and its end time.

### Batch jobs

Open **Observe → Batch jobs** (`/batch-jobs`) to compare route, provider,
job state, item counts and guardrail outcomes. Select a job to open
`/batch-jobs/{job_id}`. **Output & error preview** shows bounded excerpts.
**Guardrails** shows counts and sample triggers. **Billing settlement**
tracks accounting separately from provider completion.

With change authority and `configure`, use **Refresh status**, **Cancel batch**
or the JSONL download buttons when available. **Retry failed lines** asks
for confirmation and opens the linked child job. Check the parent and child
links before repeating a submission. See [batch jobs management](../operate/automation.md#batch-jobs-management)
for retry eligibility, permissions and error handling.

## Exports

Open **Exports** (`/exports`) to manage **Telemetry exports**, **Prompt capture**, and **Signed usage records**. For API contracts, rate limits, synthetic payloads, and delivery semantics, see [Observability sinks](../operate/observability.md#observability-sinks) and [Managed export sinks](../operate/observability.md#managed-export-sinks).

### Vendor presets

When creating a sink under **Telemetry exports**, choose a **Vendor preset** to fill in **Type**, **Format**, default streams and the first region’s endpoint. Check **Region** and **Destination** before saving. The OTLP presets use **OTLP traces** (`otlp_traces`) and endpoints ending in `/v1/traces`. For **OTLP logs** (`otlp_logs`), choose **Custom** and enter the logs endpoint.

An existing sink keeps its type, format, project and streams even if you switch presets. For an existing logs sink, the console uses `/v1/logs` for preset region URLs. Leave credential fields blank to retain the stored credential or select **Clear stored credential** to remove it on save. With the HTTPS Webhook preset, filling one of the signing secret or Authorization header rotates only that part. If you change the destination, enter every part the new destination needs, because stored parts are not carried over.

| Vendor preset | Transport & format | Region selector options | Default streams | Credential inputs & compiled headers |
| --- | --- | --- | --- | --- |
| **Custom** | Manual selection | None | Manual selection | Structured **Credential fields** (with optional **Credential JSON** editing) |
| **Langfuse** | OTLP traces (`otlp`) | `EU Cloud`, `US Cloud`, `Self-hosted` | `requests`, `attempts`, `trace_spans` | **Public key** and **Secret key** (compiled to HTTP Basic `Authorization`) |
| **Datadog** | OTLP traces (`otlp`) | `US1 (datadoghq.com)`, `US3 (us3.datadoghq.com)`, `US5 (us5.datadoghq.com)`, `EU (datadoghq.eu)`, `AP1 (ap1.datadoghq.com)` | `requests`, `attempts`, `guardrail_decisions` | **API key** (compiled to `DD-API-KEY`) |
| **Arize Phoenix** | OTLP traces (`otlp`) | `Phoenix Cloud`, `Self-hosted` | `requests`, `attempts`, `trace_spans` | **API key** (optional for self-hosted; compiled to `Authorization: Bearer`) |
| **Grafana Cloud** | OTLP traces (`otlp`) | `US East (prod-us-east-0)`, `US Central (prod-us-central-0)`, `EU West (prod-eu-west-0)`, `AP South (prod-ap-south-0)` | `requests`, `attempts`, `trace_spans` | **Instance ID** and **API token** (compiled to HTTP Basic `Authorization`) |
| **SigNoz** | OTLP traces (`otlp`) | `US Cloud`, `EU Cloud`, `IN Cloud`, `Self-hosted` | `requests`, `attempts`, `trace_spans` | **Ingestion key** (compiled to `signoz-ingestion-key`) |
| **HTTPS Webhook** | HTTPS (`json`) | None | `requests`, `attempts` | **Signing secret** (at least 16 characters, signs `X-OLP-Signature`) and optional **Authorization header** |

### Testing sink delivery

Permitted operators can validate saved sinks synchronously from the console without waiting for live traffic:

- **Per-row Send test**: Each row under **Telemetry exports** and each active (non-retired) row under **Signed usage records** includes a **Send test** button. Selecting it opens the **Test sink delivery** dialog, sends a synthetic test event immediately, and displays the outcome badge (**Delivered**, **Failed**, or **Canceled**) with the round-trip duration in milliseconds. Use **Cancel test** while a request is in flight or **Send another test** to re-run after completion.
- **Edit dialog Test saved sink**: Editing an existing sink under **Telemetry exports** exposes a **Test saved sink** button that runs an inline test panel inside the dialog. When the form has unsaved edits, the panel displays the note `Tests the last saved sink configuration, not unsaved edits.` so you know to save first if you want to verify pending changes.
- **Failure remediation hints**: When a test delivery fails, the console displays a failure title and remediation guidance tailored to the returned error category—such as verifying the destination URL against the installation egress policy, checking credentials or signing secrets, investigating a 15-second timeout or DNS/TLS reachability issue, checking non-2xx HTTP responses, checking the collector schema rules, checking cloud storage authentication or workload identity, or reviewing sink settings and project mappings. For an unreadable OTLP response, check the URL against the saved sink type (`/v1/traces` for traces, `/v1/logs` for logs). See [Test observability sink delivery](../operate/observability.md#test-observability-sink-delivery) and [Test managed sink delivery](../operate/observability.md#test-managed-sink-delivery) for the full list of API error codes.

## Playground

Open **Playground** (`/playground`) to try an active route. Playground provides two URL-backed tabs:

- **Live playground** (`/playground`): Tests active routes in two **Playground mode** views toggled from the header toolbar (**Single** and **Compare**), alongside **Export code** (and, in **Compare** mode, an inline **Client surface** selector for `OpenAI`, `Anthropic`, or `Gemini` and a **Clear** action). Basic generation runs under your signed-in session; for a strict route, use the supported public client with an authorized inference key. Supported operations include native unary requests, audio translation, and negotiated tool workflows.
  - **Single mode**: Pairs a two-pane composer and result grid. The basic composer includes an expandable **System prompt**. Expand **Model parameters** for **Temperature** (`0` to `2`), **Top P** (`0` to `1`), and **Max output tokens** (`1` to `1048576`). Multi-turn runs populate an editable **Conversation thread** where you can switch each turn's role (`User` or `Assistant`), edit or remove turns, use **Add turn** or **Clear thread**, and send the next turn via **Follow-up prompt**.
  - **Compare mode**: Runs up to 3 parallel route lanes side by side behind a collapsible **Shared settings** rail (**System prompt**, **Temperature**, **Top P**, **Max output tokens**, **Stream the response**, and **Add route**). Each lane keeps its own multi-turn thread, **Raw frames** toggle, and cancellation control, and submits follow-up turns across all active lanes together. **Compare** highlights the lowest **TTFT**, **Latency**, and **Estimated cost** across lanes.
  - **Telemetry and streaming**: The result pane renders a metrics bar showing **TTFT**, **Latency**, **Tokens**, and **Estimated cost** alongside response details. Streamed responses render clean assistant text by default; enable the **Raw frames** checkbox to inspect the raw streamed frames.
  - **Export code**: Opens a dialog that generates copyable `curl`, `Python`, and `TypeScript` snippets targeting the active route slug (or the selected compare lane) and **Client surface**, including current system instructions, thread turns, sampling settings, and streaming flag. When both the conversation thread and prompt are empty, exported snippets fall back to a default `user` message (`Hello!`).
- **Realtime trace** (`/playground?view=realtime`): Dedicated tracing view for realtime sessions.

The management playground API (`POST /api/v1/playground` and `POST /api/v1/playground/stream`) accepts `PlaygroundRequest` fields including `messages` (an array of `PlaygroundMessage` objects with `role` values `system`, `user`, or `assistant`), `system`, and `top_p` (`0` to `1`). A raw `request` body cannot be combined with `input`, `messages`, `system`, `top_p`, `tools`, `response_format`, `temperature`, or `max_output_tokens`. `PlaygroundResponse` (and the terminal SSE `done` event on `/api/v1/playground/stream`) returns `ttft_ms`, `estimated_cost`, and `currency`; these fields can be `null` when pricing is unconfigured or first-token timing is unobserved. Both also report the model's calls to inline `tools` in `tool_calls`, which the console uses to ask for mock results and continue the conversation.

**Routing explanation** shows the plan for a dry run or the decisions from an executed request. Streaming eligibility follows delegated routes and pre-dispatch fallbacks. An eligible shadow alone cannot serve a request. See [Explain and observe](routing.md#explain-and-observe). Standard runs keep prompts and outputs out of request history. Negotiated tool recovery retains encrypted continuation state for up to 24 hours.

## Settings, profile, and branding

**Settings** (`/settings`) covers **General** (`/settings/general` for branding, `budgets.time_zone`, `limits.valkey_unavailable`, `trace_url_template`, `guardrails.stream_window_bytes`, and the six `health.*` failover defaults: `health.failure_threshold`, `health.failure_window_seconds`, `health.circuit_open_seconds`, `health.rate_limit_cooldown_seconds`, `health.max_cooldown_seconds`, and `health.credential_cooldown_seconds`), **Sign-in & security** (`/settings/security` for owner switches `auth.local_login_enabled` and `auth.mfa_required`), **Data retention** (`/settings/retention`), **Default routing** (`/settings/routing`), and **Import & export** (`/settings/configuration`). **Your profile** (`/settings/profile`) manages display name, local password, linked OIDC/SAML identities, active sessions, and local MFA factors with step-up identity confirmation.

In **Settings -> General**, each `health.*` field uses numeric range validation and publishes a new runtime generation when saved. To override thresholds for an individual provider connection without changing installation defaults, open the **Health and failover** disclosure in the provider editor: each field displays its inherited installation default hint when left blank, accepts an integer override within the allowed range, and exposes **Reset to installation defaults** when any override is set. See [health policy and failover thresholds](routing.md#health-policy-and-failover-thresholds) for defaults, ranges, and inheritance rules.

In **Settings → Import & export** (`/settings/configuration`), choose an **Import format** before uploading a file or pasting its contents.

| Format | File selection |
| --- | --- |
| **Native JSON** | Uploading `.json` selects this format unless **Portkey config.json** is already selected. |
| **LiteLLM config.yaml** | Open `/settings/configuration?format=litellm` or upload a `.yaml` or `.yml` file. |
| **Portkey config.json** | Open `/settings/configuration?format=portkey` or select this format before uploading `.json`. |

The command palette, **Overview** setup checklist and empty **Providers** and **Routes** pages offer shortcuts for permitted imports. The server translates LiteLLM and Portkey files on upload, or when you choose **Plan** for pasted content. Review mapped providers, routes and warnings in **Translation summary**. Supply the destination credentials and review the plan before applying. After import, choose **Review route drafts** to publish the translated routes. See [Configuration promotion](../operate/automation.md#configuration-promotion) for API, CLI and binding details.

In **Settings -> General**, installation-wide settings administrators can set the display name, logo (validated PNG or JPEG, up to 64 KiB and 512x512), and brand color (`#rrggbb` with >= 4.5:1 white text contrast, or blank for monochrome). `GET /api/v1/branding` serves public branding to the sign-in and catalog pages without changing API behavior or portable configuration.

![Installation identity and branding settings](../images/operator-identity.png)

## Independent installations, bulk editing, and saved views

- **Independent installations**: Clicking the installation name at the top of the sidebar opens a browser-local bookmark menu (up to 20 HTTPS origins, distinct hostnames so host-only session cookies stay isolated). Each installation remains completely independent; for shared-primary multi-region deployments, see [regional fleets](../operate/deployment.md#regional-fleets).
- **Bulk member editing**: **Members -> People** applies confirmed role or active-state edits sequentially across selected rows under observed ETags (excluding the acting member; deactivating revokes browser sessions without revoking API keys).
- **API key filters and bulk actions**: **API keys** (`/keys`) provides a filter bar with **Search** (matches key name or lookup ID), **Status** (`Active`, `Paused`, `Expired`, `Revoked`), **Project** (including **Installation-wide**), **Created by**, and **Reset**. Active filters sync to URL query parameters (`q`, `status`, `project_id`, `created_by`), and changing any filter resets cursor pagination and clears row selection. Selecting rows on the current page opens a sticky bulk action bar with **Pause**, **Resume**, **Revoke**, and **Clear** (selection applies to the current page and clears on page or filter changes). **Pause** and **Revoke** prompt for confirmation before submitting observed ETags in one bulk request. Partial failures show a per-key error callout and keep failed rows selected for review or retry, while a bulk pause polls `pause-rollout` until serving replicas confirm enforcement.
- **API key budgets, per-model limits, and spend reset**: In the API key editor under **Budgets & Limits**, set optional **Total / lifetime cost budget** and **Budget duration** (enabled once a total budget is entered; accepts units `m`, `h`, `d`, `w` for a custom rolling window or stays blank for a non-resetting lifetime cap), alongside **Limits by route** (supporting trailing `/*` wildcard slugs) and **Limits by model**. On existing keys with active limit enforcement, the **Current spend budget** cards show accrued spend and limits for **Daily**, **Weekly** (when configured), **Monthly**, and **Total (`<duration>`)** or **Lifetime** windows, plus **Unpriced attempts this budget month**. Permitted operators can use **Reset spend**—with an optional **Reset scope** selector when per-model limits are configured (defaulting to **All budget windows** or targeting a specific model)—and confirm in the **Reset API key spend?** dialog to zero accrued spend from now forward while preserving historical usage records for billing and auditing.
- **Provider wizard, model inventory, and bulk actions**: In step 1 of `/providers/new`, non-grant providers offer **Test connection** to verify credentials and upstream reachability before saving a draft. Selecting two or more models in step 2 opens bulk route publishing with **Slug format** (`Model ID` or `Provider prefix`), editable per-model slugs, **If slug exists** (`Skip existing slugs` or `Fail entire batch`), and **Activate & publish N routes**. On **Models** (`/models`), the **Price (in / out / 1M)** column displays embedded-catalog token rates (with an optional `Cached` subline when cached input pricing is listed, or `Unlisted` when no catalog token rates exist). Managers with provider configuration access can select any model row to open the bulk action bar with **Clear selection**, **Enable selected**, **Disable selected** (chunked up to 64 models per provider), and **Publish routes**; non-managers with publish access can select only publish-eligible rows (enabled, available models with at least one capability) to use **Clear selection** and **Publish routes** and launch the bulk publish drawer to publish routes atomically in one runtime generation.
- **Saved views, route filtering, and disclosures**: **Usage** and **Requests** save filter views to your account. With permission, you can share a view with a project or the installation. Choose whether requests must match all or any of the selected attribution labels. **Usage** provides period-over-period comparisons (1 to 31 closed UTC days), a **Response cache ROI** section (**Hit rate**, **Avoided provider cost**, clickable **Cache outcomes** for `Exact hits`, `Semantic hits`, `Misses`, and `Bypasses`, and **View all cache hits** linking to `/requests` pre-filtered to the active window), **Routing savings** (selector savings and shadow comparisons), an expandable **Additional metrics and diagnostics** disclosure (cached input and cache write tokens, audio/image tokens, media units, allocated commitment, and input estimate error), and per-row breakdown details toggles for each breakdown row. Under **Pricing -> Sources** (`/pricing/sources`), editing a source schedule shows an **Unsaved changes** bar with **Reset** and **Save schedule**, each source includes an inline snapshot disclosure for inspecting and publishing fetched snapshots, and new sources open in an **Add pricing source** dialog.
- On **Routes** (`/routes`), filter routes by slug (`Search routes`), status (`Active`, `Retired`), and project (including **Installation-wide**). Changing a filter resets cursor pagination. The console keeps these filters in memory for the current session and leaves them out of the URL. Active routes expose **Edit** beside an overflow actions menu containing **Test in Playground** (`/playground?route=<slug>`), **Clone** (`/routes/new?clone=<id>`), **History**, and **Retire**.
- **Structured policy and mapping editors**: OIDC and SAML role-mapping editors, the Workload identity mapping editor, and the Routing policy editor provide structured row builders that stay synced with their underlying JSON editor so operators can edit common rules visually or switch to raw JSON for advanced fields.
- **Pause rollout and draft concurrency**: Pausing a key polls `pause-rollout` and marks **Pause enforced across serving replicas** only once every recently reporting replica installs the pause generation. MCP server and signed export editors preserve unsaved drafts across background refreshes and prompt to reload on ETag conflicts.

## Model catalog

When [adding a route target](routing.md#find-route-targets), use **Find provider models** to search by provider, display name or upstream model. **Next** and **Previous** move through one page at a time. Selected models stay available as the search changes. The editor resolves up to 64 selected model IDs separately through the same scoped inventory endpoint.

![A selected target in the route editor after a model search](../images/route-model-picker.png)

**Models** has a **Published catalog** tab at `/models/catalog`. Its API (`GET /api/v1/catalog`) lists published routes visible to the caller with supported operations, limits, modalities, privacy declarations, current decimal price ranges, and generated Python SDK examples (reading `OLP_API_KEY`). Upstream provider names and endpoints stay private by default. Operators can disclose upstream model names for individual routes under **Catalog disclosure settings**.

In the API, `capabilities.operation_support` reports `guaranteed` when every enabled target supports an operation, `target_dependent` when only some do, and `unknown` when none do. Pass-through operations report `uncertified`. Check `capabilities.unknown` for facts the catalog could not establish.

Each project page (`/projects/{project_id}`) organizes settings into up to five URL-backed tabs (`?tab=`): **Members** (`?tab=members`, shown to managers), **Models and routes** (`?tab=models`, covering public catalog publication and route groups), **End users** (`?tab=end-users`, covering end-user and attribution policies), **Spending limits** (`?tab=limits`, covering aggregate budgets, limit templates, and attribution budgets) and **Personal keys** (`?tab=self-service-keys`). Use **Personal keys** to configure [self-service API keys](access.md#personal-api-keys). Members can create one from **API keys → New personal key**. Aggregate budget editors (installation, organization, and project) and **Budget groups** include an **Enforcement mode** selector (**Hard cap (HTTP 429)** or **Soft cap (alert only)**) and an inline **Threshold alerts** editor with **+ Add alert** to configure `budget.threshold` rules alongside budget limits. Installation owners can publish an anonymous project catalog at `/catalog/public/{project_id}` (`GET /api/v1/catalog/public/{project_id}`) from the **Models and routes** tab under **Projects**, with price visibility controlled separately (`prices_visible`). `public_catalog`, `public_catalog_prices`, and `expose_upstream_models` round-trip through [configuration promotion](../operate/automation.md#configuration-promotion).

![Authenticated published model catalog](../images/model-catalog.png)
