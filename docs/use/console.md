# Console

The console is the browser interface at an installation's public origin. Every action runs through the management API with the signed-in member's role, project visibility, ETag concurrency checks, and audit trail. [Getting Started](../getting-started.md) covers first-owner setup and the first provider workflow.

## Layout and navigation

The left sidebar groups pages into five sections (**Build**, **Agents**, **Access**, **Spend**, and **Observe**) with **Overview** and **Playground** above and **Settings** and **Your profile** below. The theme toggle at the bottom switches between System, Light, and Dark, and Ctrl+K / Cmd+K opens the command palette to jump to any permitted page or creation flow (`/providers/new`, `/routes/new`, `/keys/new`, `/investigations/new`). Multi-view pages expose addressable tabs, long forms tuck specialist fields behind Advanced toggles, and destructive actions require confirmation.

| Section | Key pages | Owning guide |
| --- | --- | --- |
| **Build** | Providers, Models, Routes (`/routes`, `/routes/templates`), Guardrails (`/guardrails`, `/guardrails/preview`, `/guardrails/try`), Code mode, Plugins | [Providers](providers.md), [Routing](routing.md), [Guardrails](guardrails.md), [Code mode](code-mode.md), [Plugins](plugins.md) |
| **Agents** | Agents and tools (`/agents/toolsets`, `/agents/definitions`, `/agents/prompts`), MCP servers (`/mcp-servers`), Activity (`/activity/*`), Investigations (`/investigations`), My connections (`/agents/grants`) | [Agents](agents.md) |
| **Access** | API keys (`/keys`), Projects, Organizations, Members (`/members`), Identity (OIDC, SAML, SCIM, workload issuers) | [Access](access.md) |
| **Spend** | Usage (`/usage`, `/usage/routing`, `/usage/calculator`, `/usage/reconciliation`), Budgets (`/budgets/*` including Pending agent spend), Pricing (`/pricing/*`) | [Pricing](../operate/pricing.md), [FinOps](../operate/finops.md) |
| **Observe** | Requests, Media jobs (`/media-jobs`), Provider resources (`/provider-resources`, including **Cloud retrieval bindings**), Notifications, Exports (**Telemetry**, **Signed usage records**, **Prompt capture**), Health, Audit log | [Media](media.md), [Retrieval](retrieval.md), [Observability](../operate/observability.md), [Operations](../operate/operations.md) |

## Overview

The setup checklist highlights the next step you can take. Once a route is active, the dashboard shows the last 24 hours of requests. Hover over the chart or use the arrow keys to inspect an hour. **Usage** opens the same time range, and **Refresh** moves the window forward.

Select a route in **Recent requests** to inspect that request’s timeline. **Gateway** links to providers, models, routes, and keys in your scope. Copy the client endpoint to configure a client, or open **Playground** to try a route.

## Playground

**Playground** (`/playground`) tests active routes using the signed-in member's session and project visibility, supporting text generation, native unary operations, audio translation, strict and negotiated tool workflows, and realtime tracing. A **Routing explanation** panel shows candidate decisions for both dry runs and executed calls. Standard runs keep prompts and outputs out of request history, while negotiated tool recovery retains encrypted continuation state for up to 24 hours.

## Settings, profile, and branding

**Settings** (`/settings`) covers **General** (`/settings/general` for branding, `budgets.time_zone`, `limits.valkey_unavailable`, `trace_url_template`, `guardrails.stream_window_bytes`), **Sign-in & security** (`/settings/security` for owner switches `auth.local_login_enabled` and `auth.mfa_required`), **Data retention** (`/settings/retention`), **Default routing** (`/settings/routing`), and **Import & export** (`/settings/configuration`). **Your profile** (`/settings/profile`) manages display name, local password, linked OIDC/SAML identities, active sessions, and local MFA factors with step-up identity confirmation.

In **Settings -> General**, installation-wide settings administrators can set the display name, logo (validated PNG or JPEG, up to 64 KiB and 512x512), and brand color (`#rrggbb` with >= 4.5:1 white text contrast, or blank for monochrome). `GET /api/v1/branding` serves public branding to the sign-in and catalog pages without changing API behavior or portable configuration.

![Installation identity and branding settings](../images/operator-identity.png)

## Independent installations, bulk editing, and saved views

- **Independent installations**: Clicking the installation name at the top of the sidebar opens a browser-local bookmark menu (up to 20 HTTPS origins, distinct hostnames so host-only session cookies stay isolated). Each installation remains completely independent; for shared-primary multi-region deployments, see [regional fleets](../operate/deployment.md#regional-fleets).
- **Bulk member editing**: **Members -> People** applies confirmed role or active-state edits sequentially across selected rows under observed ETags (excluding the acting member; deactivating revokes browser sessions without revoking API keys).
- **Saved views**: **Usage** and **Requests** store up to 20 filter views in tab session storage scoped to the current verified session. **Usage** also provides period-over-period comparisons (1 to 31 closed UTC days) and **Routing savings** (selector savings and shadow comparisons).
- **Pause rollout and draft concurrency**: Pausing a key polls `pause-rollout` and marks **Pause enforced across serving replicas** only once every recently reporting replica installs the pause generation. Route template, MCP server, and signed export editors preserve unsaved drafts across background refreshes and prompt to reload on ETag conflicts.

## Model catalog

**Models -> Published catalog** (`GET /api/v1/catalog`) lists published routes visible to the caller with supported operations, limits, modalities, privacy declarations, current decimal price ranges, and generated Python SDK examples (reading `OLP_API_KEY`). Upstream provider names and endpoints stay private by default; operators can opt individual routes into exposing upstream model names under **Catalog disclosure settings**.

Installation owners can publish an anonymous project catalog at `/catalog/public/{project_id}` (`GET /api/v1/catalog/public/{project_id}`) from the project's page under **Projects**, with price visibility controlled separately (`prices_visible`). `public_catalog`, `public_catalog_prices`, and `expose_upstream_models` round-trip through [configuration promotion](../operate/automation.md#configuration-promotion).

![Authenticated published model catalog](../images/model-catalog.png)
