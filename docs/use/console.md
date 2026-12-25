# Console

The console is the browser interface at an installation's public origin. The signed-in member's role and project access determine which pages and actions are available. Edits to versioned resources use the last observed ETag. Browser preferences such as theme and installation bookmarks stay local. [Getting Started](../getting-started.md) covers first-owner setup and the first provider workflow.

## Layout and navigation

The left sidebar groups pages into five sections (**Gateway**, **Observe**, **Spend**, **Access**, and **Agents & Code mode**) with **Overview** and **Playground** above and **Settings** and the account menu below. **Access** starts collapsed by default. **Agents & Code mode** is progressively disclosed: it appears automatically when agents or Code mode are active on the installation, and can otherwise be revealed from **More modules** in the sidebar (its pages also stay reachable from the command palette). Open the account menu for **Your profile**. The theme toggle at the bottom switches between System, Light, and Dark, and Ctrl+K / Cmd+K opens the command palette to jump to any permitted page or creation flow (`/providers/new`, `/routes/new`, `/keys/new`, `/settings/configuration?format=litellm`, `/investigations/new`). Multi-view pages expose addressable tabs, long forms tuck specialist fields behind Advanced toggles, and destructive actions require confirmation.

| Section | Key pages | Owning guide |
| --- | --- | --- |
| **Gateway** | Providers, Models (`Provider models` `/models`, `Published catalog` `/models/catalog`), Routes (`/routes`), Guardrails (`/guardrails`, `/guardrails/preview`, `/guardrails/try`), Plugins | [Providers](providers.md), [Routing](routing.md), [Guardrails](guardrails.md), [Plugins](plugins.md) |
| **Observe** | Requests (`/requests`), Health, Audit log, Notifications, Exports (**Telemetry exports**, **Prompt capture**, **Signed usage records**), Media jobs (`/media-jobs`), Provider resources (`/provider-resources`, including **Cloud retrieval bindings**) | [Media](media.md), [Retrieval](retrieval.md), [Observability](../operate/observability.md), [Operations](../operate/operations.md) |
| **Spend** | Usage (`/usage`, `/usage/routing`, `/usage/reconciliation`, `/usage/calculator`), Budgets (**Installation limit**, **Budget groups**, **Increase requests**, **Pending agent spend** under `/budgets/*`), Pricing (`/pricing/*`) | [Pricing](../operate/pricing.md), [FinOps](../operate/finops.md) |
| **Access** *(collapsed by default)* | API keys (`/keys`), Projects, Organizations, Members (People, Invitations, Sessions), Identity (Single sign-on, Directory sync, Workload identity, Management tokens) | [Access](access.md) |
| **Agents & Code mode** *(optional)* | Agents and tools (`/agents/toolsets`, `/agents/definitions`, `/agents/prompts`), MCP servers (`/mcp-servers`), Activity (`/activity/*`, including **Runs**, **Tool calls**, **Agent-to-agent tasks**, **Delegations**), Investigations (`/investigations`), My connections (`/agents/grants`), Code mode (`/code-mode/*`) | [Agents](agents.md), [Code mode](code-mode.md) |

## Overview

On a new installation, **Set up your gateway** guides operators through a 4-step checklist: **Connect a provider**, **Create a route**, **Create an API key**, and **Send a test request**. When no provider is configured yet and you have import permission, the **Connect a provider** step also shows an **Import LiteLLM config** shortcut (`/settings/configuration?format=litellm`). **API key** shows **Ready** when at least one key in your scope is unexpired, unpaused and unrevoked. The checklist stays visible until a first request is verified (either in **Playground** or via a recorded request). Once an active route and a usable API key exist, select **Hide checklist** to collapse it into a compact bar under **Gateway** (with a direct link to the next step and **Show checklist** to expand it again). [Make a request](../getting-started.md#make-the-first-request) to confirm that your chosen key has inference access to the route.

Once a route is active (and the setup checklist is complete or collapsed), members with usage access can inspect the last 24 hours of requests when the accounting service is available. Hover, tap or use the arrow keys to inspect an hour. **Usage** opens the same time range, and **Refresh** moves the window forward.

Select a route in **Recent requests** to inspect that request’s timeline. **Gateway** links to providers, models, routes, and keys in your scope. Copy the client endpoint to configure a client, or open **Playground** to try a route.

![Overview with two successful requests and a warning about unpriced traffic](../images/overview.png)

## Check an unexpected result

Open **Requests** (`/requests`) to filter traffic with status presets (**All**, **Errors**, **4xx**, **5xx**, **2xx**), an exact status code, or **Request / Trace ID** lookup (pasting a request UUID jumps straight to its timeline; pasting a trace ID filters matching requests). Toggle **Live refresh** (`Off`, `Live: 10s`, `Live: 30s`) to poll the newest page automatically (polling pauses when viewing older pages). Select a request to compare the final status with each provider attempt; a successful request can have a failed attempt before it. Under **Health** (`/health`), the page header provides live refresh controls to **Pause updates** or **Resume updates**, display the polling interval and last-checked timestamp, and trigger a manual **Refresh**. Compare **Active health check** with **Last connection test**: the active check shows the sampled model, status and observation time when a probe has run, while the connection test shows the result of the operator’s last manual test.

Open **Audit log** (`/audit`) to filter administrative events with searchable pickers for **Action** and (under **More filters**) **Resource type** (both with custom-entry fallback) and **Done by**, alongside **Outcome** and **Resource ID** filters. The **From** and **To** date-time inputs display a `Local time (<TZ>)` hint matching your browser time zone. In the results table, resource IDs render as clickable entity links (when you have permission to view the target) with an inline copy button.

If **Usage** reports unpriced traffic, check the applicable [price revision](../operate/pricing.md) and the request's usage evidence. Inspect **Data pipeline details** for pending acknowledgements or lag before reconciling totals.

If a key with available budget gets `cost_accounting_incomplete`, open
**Health → Request metadata**. Check **Cost admission accounting** alongside
consumer health. An accounting gap can outlast the backlog. The
[runbook](../operate/operations.md#accounting-delivery-and-shutdown) explains
how to read the affected window and its end time.

## Playground

Open **Playground** (`/playground`) to try an active route. Playground provides two URL-backed tabs:

- **Live playground** (`/playground`): A unified two-pane composer and result grid for testing active routes. Basic generation runs under your signed-in session; for a strict route, use the supported public client with an authorized inference key. Supported operations include native unary requests, audio translation, and negotiated tool workflows.
- **Realtime trace** (`/playground?view=realtime`): Dedicated tracing view for realtime sessions.

**Routing explanation** shows the plan for a dry run or the decisions from an executed request. Streaming eligibility follows delegated routes and pre-dispatch fallbacks. An eligible shadow alone cannot serve a request. See [Explain and observe](routing.md#explain-and-observe). Standard runs keep prompts and outputs out of request history. Negotiated tool recovery retains encrypted continuation state for up to 24 hours.

## Settings, profile, and branding

**Settings** (`/settings`) covers **General** (`/settings/general` for branding, `budgets.time_zone`, `limits.valkey_unavailable`, `trace_url_template`, `guardrails.stream_window_bytes`), **Sign-in & security** (`/settings/security` for owner switches `auth.local_login_enabled` and `auth.mfa_required`), **Data retention** (`/settings/retention`), **Default routing** (`/settings/routing`), and **Import & export** (`/settings/configuration`). **Your profile** (`/settings/profile`) manages display name, local password, linked OIDC/SAML identities, active sessions, and local MFA factors with step-up identity confirmation.

In **Settings -> Import & export** (`/settings/configuration`), the **Import** card provides an **Import format** toggle between **Native JSON** and **LiteLLM config.yaml**. Opening `/settings/configuration?format=litellm` switches directly to **LiteLLM config.yaml** mode; permitted operators can reach it from four entry points: the **Import LiteLLM config** command palette action, the **Overview** setup checklist, the **Providers** empty state, and the **Routes** empty state. Uploading a `.yaml` or `.yml` file also automatically switches to **LiteLLM config.yaml** mode and runs server-side translation (while `.json` switches to **Native JSON**); pasted LiteLLM YAML translates when you run a plan. After translation, a **Translation summary** callout lists the number of mapped providers and mapped routes along with any unsupported-key or translation warnings before you enter destination credential bindings and run plan or apply. See [Configuration promotion](../operate/automation.md#configuration-promotion) for API, CLI, and binding details.

In **Settings -> General**, installation-wide settings administrators can set the display name, logo (validated PNG or JPEG, up to 64 KiB and 512x512), and brand color (`#rrggbb` with >= 4.5:1 white text contrast, or blank for monochrome). `GET /api/v1/branding` serves public branding to the sign-in and catalog pages without changing API behavior or portable configuration.

![Installation identity and branding settings](../images/operator-identity.png)

## Independent installations, bulk editing, and saved views

- **Independent installations**: Clicking the installation name at the top of the sidebar opens a browser-local bookmark menu (up to 20 HTTPS origins, distinct hostnames so host-only session cookies stay isolated). Each installation remains completely independent; for shared-primary multi-region deployments, see [regional fleets](../operate/deployment.md#regional-fleets).
- **Bulk member editing**: **Members -> People** applies confirmed role or active-state edits sequentially across selected rows under observed ETags (excluding the acting member; deactivating revokes browser sessions without revoking API keys).
- **API key filters and bulk actions**: **API keys** (`/keys`) provides a filter bar with **Search** (matches key name or lookup ID), **Status** (`Active`, `Paused`, `Expired`, `Revoked`), **Project** (including **Installation-wide**), **Created by**, and **Reset**. Active filters sync to URL query parameters (`q`, `status`, `project_id`, `created_by`), and changing any filter resets cursor pagination and clears row selection. Selecting rows on the current page opens a sticky bulk action bar with **Pause**, **Resume**, **Revoke**, and **Clear** (selection applies to the current page and clears on page or filter changes). **Pause** and **Revoke** prompt for confirmation before submitting observed ETags in one bulk request. Partial failures show a per-key error callout and keep failed rows selected for review or retry, while a bulk pause polls `pause-rollout` until serving replicas confirm enforcement.
- **Saved views, route filtering, and disclosures**: **Usage** and **Requests** store up to 20 filter views in tab session storage scoped to the current verified session. **Usage** provides period-over-period comparisons (1 to 31 closed UTC days), **Routing savings** (selector savings and shadow comparisons), an expandable **Additional metrics and diagnostics** disclosure (cached input and cache write tokens, audio/image tokens, media units, allocated commitment, and input estimate error), and per-row breakdown details toggles for each breakdown row. Under **Pricing -> Sources** (`/pricing/sources`), editing a source schedule shows an **Unsaved changes** bar with **Reset** and **Save schedule**, each source includes an inline snapshot disclosure for inspecting and publishing fetched snapshots, and new sources open in an **Add pricing source** dialog. On **Routes** (`/routes`), server-side filtering searches by slug and filters by status or project (resetting cursor pagination on filter changes), and each active route row pairs **Edit** with an overflow menu containing **Test in Playground** (`/playground?route=<slug>`), **Clone** (`/routes/new?clone=<id>`), **History**, and **Retire**.
- **Structured policy and mapping editors**: OIDC and SAML role-mapping editors, the Workload identity mapping editor, and the Routing policy editor provide structured row builders that stay synced with their underlying JSON editor so operators can edit common rules visually or switch to raw JSON for advanced fields.
- **Pause rollout and draft concurrency**: Pausing a key polls `pause-rollout` and marks **Pause enforced across serving replicas** only once every recently reporting replica installs the pause generation. MCP server and signed export editors preserve unsaved drafts across background refreshes and prompt to reload on ETag conflicts.

## Model catalog

When [adding a route target](routing.md#find-route-targets), use **Find provider models** to search by provider, display name or upstream model. **Next** and **Previous** move through one page at a time. Selected models stay available as the search changes. The editor resolves up to 64 selected model IDs separately through the same scoped inventory endpoint.

![A selected target in the route editor after a model search](../images/route-model-picker.png)

**Models** has a **Published catalog** tab at `/models/catalog`. Its API (`GET /api/v1/catalog`) lists published routes visible to the caller with supported operations, limits, modalities, privacy declarations, current decimal price ranges, and generated Python SDK examples (reading `OLP_API_KEY`). Upstream provider names and endpoints stay private by default. Operators can disclose upstream model names for individual routes under **Catalog disclosure settings**.

In the API, `capabilities.operation_support` reports `guaranteed` when every enabled target supports an operation, `target_dependent` when only some do, and `unknown` when none do. Pass-through operations report `uncertified`. Check `capabilities.unknown` for facts the catalog could not establish.

Each project page (`/projects/{project_id}`) organizes settings into four URL-backed tabs (`?tab=`): **Members** (`?tab=members`, shown to managers), **Models and routes** (`?tab=models`, covering public catalog publication and route groups), **End users** (`?tab=end-users`, covering end-user and attribution policies), and **Spending limits** (`?tab=limits`, covering aggregate budgets, limit templates, and attribution budgets). Installation owners can publish an anonymous project catalog at `/catalog/public/{project_id}` (`GET /api/v1/catalog/public/{project_id}`) from the **Models and routes** tab under **Projects**, with price visibility controlled separately (`prices_visible`). `public_catalog`, `public_catalog_prices`, and `expose_upstream_models` round-trip through [configuration promotion](../operate/automation.md#configuration-promotion).

![Authenticated published model catalog](../images/model-catalog.png)
