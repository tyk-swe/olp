# Console

The console is the browser interface at an installation's public origin. The signed-in member's role and project access determine which pages and actions are available. Edits to versioned resources use the last observed ETag. Browser preferences such as theme and installation bookmarks stay local. [Getting Started](../getting-started.md) covers first-owner setup and the first provider workflow.

## Layout and navigation

The left sidebar groups pages into five sections (**Build**, **Agents**, **Access**, **Spend**, and **Observe**) with **Overview** and **Playground** above and **Settings** and the account menu below. Open the account menu for **Your profile**. The theme toggle at the bottom switches between System, Light, and Dark, and Ctrl+K / Cmd+K opens the command palette to jump to any permitted page or creation flow (`/providers/new`, `/routes/new`, `/keys/new`, `/investigations/new`). Multi-view pages expose addressable tabs, long forms tuck specialist fields behind Advanced toggles, and destructive actions require confirmation.

| Section | Key pages | Owning guide |
| --- | --- | --- |
| **Build** | Providers, Models, Routes (`/routes`), Guardrails (`/guardrails`, `/guardrails/preview`, `/guardrails/try`), Code mode, Plugins | [Providers](providers.md), [Routing](routing.md), [Guardrails](guardrails.md), [Code mode](code-mode.md), [Plugins](plugins.md) |
| **Agents** | Agents and tools (`/agents/toolsets`, `/agents/definitions`, `/agents/prompts`), MCP servers (`/mcp-servers`), Activity (`/activity/*`), Investigations (`/investigations`), My connections (`/agents/grants`) | [Agents](agents.md) |
| **Access** | API keys (`/keys`), Projects, Organizations, Members (People, Invitations, Sessions), Identity (Single sign-on, Directory sync, Workload identity, Management tokens) | [Access](access.md) |
| **Spend** | Usage (`/usage`, `/usage/routing`, `/usage/calculator`, `/usage/reconciliation`), Budgets (**Installation limit**, **Budget groups**, **Increase requests**, **Pending agent spend** under `/budgets/*`), Pricing (`/pricing/*`) | [Pricing](../operate/pricing.md), [FinOps](../operate/finops.md) |
| **Observe** | Requests, Media jobs (`/media-jobs`), Provider resources (`/provider-resources`, including **Cloud retrieval bindings**), Notifications, Exports (**Telemetry**, **Prompt capture**, **Signed usage records**), Health, Audit log | [Media](media.md), [Retrieval](retrieval.md), [Observability](../operate/observability.md), [Operations](../operate/operations.md) |

## Overview

On a new installation, the checklist highlights the next step you can take. **API key** shows **Ready** when at least one key in your scope is unexpired, unpaused and unrevoked. [Make a request](../getting-started.md#make-the-first-request) to confirm that your chosen key has inference access to the route.

Once a route is active, members with usage access can inspect the last 24 hours of requests when the accounting service is available. Hover, tap or use the arrow keys to inspect an hour. **Usage** opens the same time range, and **Refresh** moves the window forward.

Select a route in **Recent requests** to inspect that request’s timeline. **Gateway** links to providers, models, routes, and keys in your scope. Copy the client endpoint to configure a client, or open **Playground** to try a route.

![Overview with two successful requests and a warning about unpriced traffic](../images/overview.png)

## Check an unexpected result

Open **Requests** and select a request to compare the final status with each provider attempt. A successful request can have a failed attempt before it. Under **Health**, compare **Active health check** with **Last connection test**. The active check shows the sampled model, status and observation time when a probe has run. The connection test shows the result of the operator’s last manual test.

If **Usage** reports unpriced traffic, check the applicable [price revision](../operate/pricing.md) and the request's usage evidence. Inspect **Data pipeline details** for pending acknowledgements or lag before reconciling totals.

If a key with available budget gets `cost_accounting_incomplete`, open
**Health → Request metadata**. Check **Cost admission accounting** alongside
consumer health. An accounting gap can outlast the backlog. The
[runbook](../operate/operations.md#accounting-delivery-and-shutdown) explains
how to read the affected window and its end time.

## Playground

Open **Playground** (`/playground`) to try an active route. Basic generation runs under your signed-in session. For a strict route, use the supported public client with an authorized inference key. The available controls depend on the operation and include native unary requests, audio translation, negotiated tool workflows and realtime tracing.

**Routing explanation** shows the plan for a dry run or the decisions from an executed request. Streaming eligibility follows delegated routes and pre-dispatch fallbacks. An eligible shadow alone cannot serve a request. See [Explain and observe](routing.md#explain-and-observe). Standard runs keep prompts and outputs out of request history. Negotiated tool recovery retains encrypted continuation state for up to 24 hours.

## Settings, profile, and branding

**Settings** (`/settings`) covers **General** (`/settings/general` for branding, `budgets.time_zone`, `limits.valkey_unavailable`, `trace_url_template`, `guardrails.stream_window_bytes`), **Sign-in & security** (`/settings/security` for owner switches `auth.local_login_enabled` and `auth.mfa_required`), **Data retention** (`/settings/retention`), **Default routing** (`/settings/routing`), and **Import & export** (`/settings/configuration`). **Your profile** (`/settings/profile`) manages display name, local password, linked OIDC/SAML identities, active sessions, and local MFA factors with step-up identity confirmation.

In **Settings -> General**, installation-wide settings administrators can set the display name, logo (validated PNG or JPEG, up to 64 KiB and 512x512), and brand color (`#rrggbb` with >= 4.5:1 white text contrast, or blank for monochrome). `GET /api/v1/branding` serves public branding to the sign-in and catalog pages without changing API behavior or portable configuration.

![Installation identity and branding settings](../images/operator-identity.png)

## Independent installations, bulk editing, and saved views

- **Independent installations**: Clicking the installation name at the top of the sidebar opens a browser-local bookmark menu (up to 20 HTTPS origins, distinct hostnames so host-only session cookies stay isolated). Each installation remains completely independent; for shared-primary multi-region deployments, see [regional fleets](../operate/deployment.md#regional-fleets).
- **Bulk member editing**: **Members -> People** applies confirmed role or active-state edits sequentially across selected rows under observed ETags (excluding the acting member; deactivating revokes browser sessions without revoking API keys).
- **API key filters and bulk actions**: **API keys** (`/keys`) provides a filter bar with **Search** (matches key name or lookup ID), **Status** (`Active`, `Paused`, `Expired`, `Revoked`), **Project** (including **Installation-wide**), **Created by**, and **Reset**. Active filters sync to URL query parameters (`q`, `status`, `project_id`, `created_by`), and changing any filter resets cursor pagination and clears row selection. Selecting rows on the current page opens a sticky bulk action bar with **Pause**, **Resume**, **Revoke**, and **Clear** (selection applies to the current page and clears on page or filter changes). **Pause** and **Revoke** prompt for confirmation before submitting observed ETags in one bulk request. Partial failures show a per-key error callout and keep failed rows selected for review or retry, while a bulk pause polls `pause-rollout` until serving replicas confirm enforcement.
- **Saved views**: **Usage** and **Requests** store up to 20 filter views in tab session storage scoped to the current verified session. **Usage** also provides period-over-period comparisons (1 to 31 closed UTC days) and **Routing savings** (selector savings and shadow comparisons).
- **Pause rollout and draft concurrency**: Pausing a key polls `pause-rollout` and marks **Pause enforced across serving replicas** only once every recently reporting replica installs the pause generation. MCP server and signed export editors preserve unsaved drafts across background refreshes and prompt to reload on ETag conflicts.

## Model catalog

When [adding a route target](routing.md#find-route-targets), use **Find provider models** to search by provider, display name or upstream model. **Next** and **Previous** move through one page at a time. Selected models stay available as the search changes. The editor resolves up to 64 selected model IDs separately through the same scoped inventory endpoint.

![A selected target in the route editor after a model search](../images/route-model-picker.png)

**Models** has a **Published catalog** tab at `/models/catalog`. Its API (`GET /api/v1/catalog`) lists published routes visible to the caller with supported operations, limits, modalities, privacy declarations, current decimal price ranges, and generated Python SDK examples (reading `OLP_API_KEY`). Upstream provider names and endpoints stay private by default. Operators can disclose upstream model names for individual routes under **Catalog disclosure settings**.

In the API, `capabilities.operation_support` reports `guaranteed` when every enabled target supports an operation, `target_dependent` when only some do, and `unknown` when none do. Pass-through operations report `uncertified`. Check `capabilities.unknown` for facts the catalog could not establish.

Installation owners can publish an anonymous project catalog at `/catalog/public/{project_id}` (`GET /api/v1/catalog/public/{project_id}`) from the project's page under **Projects**, with price visibility controlled separately (`prices_visible`). `public_catalog`, `public_catalog_prices`, and `expose_upstream_models` round-trip through [configuration promotion](../operate/automation.md#configuration-promotion).

![Authenticated published model catalog](../images/model-catalog.png)
