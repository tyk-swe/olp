# Console

The console is the browser interface at an installation's public origin. The signed-in member's role and project access determine which pages and actions are available. Edits to versioned resources use the last observed ETag. Browser preferences such as theme and installation bookmarks stay local. [Getting Started](../getting-started.md) covers first-owner setup and the first provider workflow.

## Layout and navigation

The left sidebar groups pages into five sections (**Gateway**, **Observe**, **Spend**, **Access**, and **Agents & Code mode**) with **Overview** and **Playground** above and **Settings** and the account menu below. **Access** starts collapsed by default. **Agents & Code mode** is progressively disclosed: it appears automatically when agents or Code mode are active on the installation, and can otherwise be revealed from **More modules** in the sidebar (its pages also stay reachable from the command palette). Open the account menu for **Your profile**. The theme toggle at the bottom switches between System, Light, and Dark, and Ctrl+K / Cmd+K opens the command palette to jump to any permitted page or creation flow (`/providers/new`, `/routes/new`, `/keys/new`, `/investigations/new`). Multi-view pages expose addressable tabs, long forms tuck specialist fields behind Advanced toggles, and destructive actions require confirmation.

| Section | Key pages | Owning guide |
| --- | --- | --- |
| **Gateway** | Providers, Models (`Provider models` `/models`, `Published catalog` `/models/catalog`), Routes (`/routes`), Guardrails (`/guardrails`, `/guardrails/preview`, `/guardrails/try`), Plugins | [Providers](providers.md), [Routing](routing.md), [Guardrails](guardrails.md), [Plugins](plugins.md) |
| **Observe** | Requests (`/requests`), Health, Audit log, Notifications, Exports (**Telemetry exports**, **Prompt capture**, **Signed usage records**), Media jobs (`/media-jobs`), Provider resources (`/provider-resources`, including **Cloud retrieval bindings**) | [Media](media.md), [Retrieval](retrieval.md), [Observability](../operate/observability.md), [Operations](../operate/operations.md) |
| **Spend** | Usage (`/usage`, `/usage/routing`, `/usage/reconciliation`, `/usage/calculator`), Budgets (**Installation limit**, **Budget groups**, **Increase requests**, **Pending agent spend** under `/budgets/*`), Pricing (`/pricing/*`) | [Pricing](../operate/pricing.md), [FinOps](../operate/finops.md) |
| **Access** *(collapsed by default)* | API keys (`/keys`), Projects, Organizations, Members (People, Invitations, Sessions), Identity (Single sign-on, Directory sync, Workload identity, Management tokens) | [Access](access.md) |
| **Agents & Code mode** *(optional)* | Agents and tools (`/agents/toolsets`, `/agents/definitions`, `/agents/prompts`), MCP servers (`/mcp-servers`), Activity (`/activity/*`, including **Runs**, **Tool calls**, **Agent-to-agent tasks**, **Delegations**), Investigations (`/investigations`), My connections (`/agents/grants`), Code mode (`/code-mode/*`) | [Agents](agents.md), [Code mode](code-mode.md) |

## Overview

On a new installation, **Set up your gateway** guides operators through a 4-step checklist: **Connect a provider**, **Create a route**, **Create an API key**, and **Send a test request**. **API key** shows **Ready** when at least one key in your scope is unexpired, unpaused and unrevoked. The checklist stays visible until a first request is verified (either in **Playground** or via a recorded request). Once an active route and a usable API key exist, select **Hide checklist** to collapse it into a compact bar under **Gateway** (with a direct link to the next step and **Show checklist** to expand it again). [Make a request](../getting-started.md#make-the-first-request) to confirm that your chosen key has inference access to the route.

Once a route is active (and the setup checklist is complete or collapsed), members with usage access can inspect the last 24 hours of requests when the accounting service is available. Hover, tap or use the arrow keys to inspect an hour. **Usage** opens the same time range, and **Refresh** moves the window forward.

Select a route in **Recent requests** to inspect that request’s timeline. **Gateway** links to providers, models, routes, and keys in your scope. Copy the client endpoint to configure a client, or open **Playground** to try a route.

![Overview with two successful requests and a warning about unpriced traffic](../images/overview.png)

## Check an unexpected result

Open **Requests** (`/requests`) to filter traffic with status presets (**All**, **Errors**, **4xx**, **5xx**, **2xx**), an exact status code, or **Request / Trace ID** lookup (pasting a request UUID jumps straight to its timeline; pasting a trace ID filters matching requests). Toggle **Live refresh** (`Off`, `Live: 10s`, `Live: 30s`) to poll the newest page automatically (polling pauses when viewing older pages). Select a request to compare the final status with each provider attempt; a successful request can have a failed attempt before it. Under **Health**, compare **Active health check** with **Last connection test**. The active check shows the sampled model, status and observation time when a probe has run. The connection test shows the result of the operator’s last manual test.

If **Usage** reports unpriced traffic, check the applicable [price revision](../operate/pricing.md) and the request's usage evidence. Inspect **Data pipeline details** for pending acknowledgements or lag before reconciling totals.

If a key with available budget gets `cost_accounting_incomplete`, open
**Health → Request metadata**. Check **Cost admission accounting** alongside
consumer health. An accounting gap can outlast the backlog. The
[runbook](../operate/operations.md#accounting-delivery-and-shutdown) explains
how to read the affected window and its end time.

## Playground

Open **Playground** (`/playground`) to try an active route. Playground provides two URL-backed tabs:

- **Live playground** (`/playground`): Tests active routes in two **Playground mode** views toggled from the header toolbar (**Single** and **Compare**), alongside **Export code** (and, in **Compare** mode, an inline **Client surface** selector for `OpenAI`, `Anthropic`, or `Gemini` and a **Clear** action). Basic generation runs under your signed-in session; for a strict route, use the supported public client with an authorized inference key. Supported operations include native unary requests, audio translation, and negotiated tool workflows.
  - **Single mode**: Pairs a two-pane composer and result grid. The basic composer includes an expandable **System prompt**, **Temperature** (`0` to `2`), **Top P** (`0` to `1`), and **Max output tokens** (`1` to `1048576`). Multi-turn runs populate an editable **Conversation thread** where you can switch each turn's role (`User` or `Assistant`), edit or remove turns, use **Add turn** or **Clear thread**, and send the next turn via **Follow-up prompt**.
  - **Compare mode**: Runs up to 3 parallel route lanes side by side behind a collapsible **Shared settings** rail (**System prompt**, **Temperature**, **Top P**, **Max output tokens**, **Stream the response**, and **Add route**). Each lane keeps its own multi-turn thread, **Raw frames** toggle, and cancellation control, and submits follow-up turns across all active lanes together. **Compare** highlights the lowest **TTFT**, **Latency**, and **Estimated cost** across lanes.
  - **Telemetry and streaming**: The result pane renders a metrics bar showing **TTFT**, **Latency**, **Tokens**, and **Estimated cost** alongside response details. Streamed responses render clean assistant text by default; enable the **Raw frames** checkbox to inspect the raw streamed frames.
  - **Export code**: Opens a dialog that generates copyable `curl`, `Python`, and `TypeScript` snippets targeting the active route slug (or the selected compare lane) and **Client surface**, including current system instructions, thread turns, sampling settings, and streaming flag. When both the conversation thread and prompt are empty, exported snippets fall back to a default `user` message (`Hello!`).
- **Realtime trace** (`/playground?view=realtime`): Dedicated tracing view for realtime sessions.

The management playground API (`POST /api/v1/playground` and `POST /api/v1/playground/stream`) accepts `PlaygroundRequest` fields including `messages` (an array of `PlaygroundMessage` objects with `role` values `system`, `user`, or `assistant`), `system`, and `top_p` (`0` to `1`). A raw `request` body cannot be combined with `input`, `messages`, `system`, `top_p`, `tools`, `response_format`, `temperature`, or `max_output_tokens`. `PlaygroundResponse` (and the terminal SSE `done` event on `/api/v1/playground/stream`) returns `ttft_ms`, `estimated_cost`, and `currency`; these fields can be `null` when pricing is unconfigured or first-token timing is unobserved.

**Routing explanation** shows the plan for a dry run or the decisions from an executed request. Streaming eligibility follows delegated routes and pre-dispatch fallbacks. An eligible shadow alone cannot serve a request. See [Explain and observe](routing.md#explain-and-observe). Standard runs keep prompts and outputs out of request history. Negotiated tool recovery retains encrypted continuation state for up to 24 hours.

## Settings, profile, and branding

**Settings** (`/settings`) covers **General** (`/settings/general` for branding, `budgets.time_zone`, `limits.valkey_unavailable`, `trace_url_template`, `guardrails.stream_window_bytes`), **Sign-in & security** (`/settings/security` for owner switches `auth.local_login_enabled` and `auth.mfa_required`), **Data retention** (`/settings/retention`), **Default routing** (`/settings/routing`), and **Import & export** (`/settings/configuration`). **Your profile** (`/settings/profile`) manages display name, local password, linked OIDC/SAML identities, active sessions, and local MFA factors with step-up identity confirmation.

In **Settings -> Import & export** (`/settings/configuration`), the **Import** card provides an **Import format** toggle between **Native JSON** and **LiteLLM config.yaml**. Uploading a `.yaml` or `.yml` file automatically switches to **LiteLLM config.yaml** mode and runs server-side translation (while `.json` switches to **Native JSON**); pasted LiteLLM YAML translates when you run a plan. After translation, a **Translation summary** callout lists the number of mapped providers and mapped routes along with any unsupported-key or translation warnings before you enter destination credential bindings and run plan or apply. See [Configuration promotion](../operate/automation.md#configuration-promotion) for API, CLI, and binding details.

In **Settings -> General**, installation-wide settings administrators can set the display name, logo (validated PNG or JPEG, up to 64 KiB and 512x512), and brand color (`#rrggbb` with >= 4.5:1 white text contrast, or blank for monochrome). `GET /api/v1/branding` serves public branding to the sign-in and catalog pages without changing API behavior or portable configuration.

![Installation identity and branding settings](../images/operator-identity.png)

## Independent installations, bulk editing, and saved views

- **Independent installations**: Clicking the installation name at the top of the sidebar opens a browser-local bookmark menu (up to 20 HTTPS origins, distinct hostnames so host-only session cookies stay isolated). Each installation remains completely independent; for shared-primary multi-region deployments, see [regional fleets](../operate/deployment.md#regional-fleets).
- **Bulk member editing**: **Members -> People** applies confirmed role or active-state edits sequentially across selected rows under observed ETags (excluding the acting member; deactivating revokes browser sessions without revoking API keys).
- **API key filters and bulk actions**: **API keys** (`/keys`) provides a filter bar with **Search** (matches key name or lookup ID), **Status** (`Active`, `Paused`, `Expired`, `Revoked`), **Project** (including **Installation-wide**), **Created by**, and **Reset**. Active filters sync to URL query parameters (`q`, `status`, `project_id`, `created_by`), and changing any filter resets cursor pagination and clears row selection. Selecting rows on the current page opens a sticky bulk action bar with **Pause**, **Resume**, **Revoke**, and **Clear** (selection applies to the current page and clears on page or filter changes). **Pause** and **Revoke** prompt for confirmation before submitting observed ETags in one bulk request. Partial failures show a per-key error callout and keep failed rows selected for review or retry, while a bulk pause polls `pause-rollout` until serving replicas confirm enforcement.
- **Saved views and route actions**: **Usage** and **Requests** store up to 20 filter views in tab session storage scoped to the current verified session. **Usage** also provides period-over-period comparisons (1 to 31 closed UTC days) and **Routing savings** (selector savings and shadow comparisons). On **Routes** (`/routes`), operators can search by slug, filter by status or project, jump directly into **Test in Playground** (`/playground?route=<slug>`) for an active route, or **Clone** (`/routes/new?clone=<id>`) an existing route into a new draft.
- **Pause rollout and draft concurrency**: Pausing a key polls `pause-rollout` and marks **Pause enforced across serving replicas** only once every recently reporting replica installs the pause generation. MCP server and signed export editors preserve unsaved drafts across background refreshes and prompt to reload on ETag conflicts.

## Model catalog

When [adding a route target](routing.md#find-route-targets), use **Find provider models** to search by provider, display name or upstream model. **Next** and **Previous** move through one page at a time. Selected models stay available as the search changes. The editor resolves up to 64 selected model IDs separately through the same scoped inventory endpoint.

![A selected target in the route editor after a model search](../images/route-model-picker.png)

**Models** has a **Published catalog** tab at `/models/catalog`. Its API (`GET /api/v1/catalog`) lists published routes visible to the caller with supported operations, limits, modalities, privacy declarations, current decimal price ranges, and generated Python SDK examples (reading `OLP_API_KEY`). Upstream provider names and endpoints stay private by default. Operators can disclose upstream model names for individual routes under **Catalog disclosure settings**.

In the API, `capabilities.operation_support` reports `guaranteed` when every enabled target supports an operation, `target_dependent` when only some do, and `unknown` when none do. Pass-through operations report `uncertified`. Check `capabilities.unknown` for facts the catalog could not establish.

Each project page (`/projects/{project_id}`) organizes settings into four URL-backed tabs (`?tab=`): **Members** (`?tab=members`, shown to managers), **Models and routes** (`?tab=models`, covering public catalog publication and route groups), **End users** (`?tab=end-users`, covering end-user and attribution policies), and **Spending limits** (`?tab=limits`, covering aggregate budgets, limit templates, and attribution budgets). Installation owners can publish an anonymous project catalog at `/catalog/public/{project_id}` (`GET /api/v1/catalog/public/{project_id}`) from the **Models and routes** tab under **Projects**, with price visibility controlled separately (`prices_visible`). `public_catalog`, `public_catalog_prices`, and `expose_upstream_models` round-trip through [configuration promotion](../operate/automation.md#configuration-promotion).

![Authenticated published model catalog](../images/model-catalog.png)
