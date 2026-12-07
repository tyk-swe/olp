# Concepts

OLP separates the model name a caller sends from the provider deployment that serves it so operators can certify, replace, or rebalance providers without changing clients. [Getting Started](getting-started.md) walks through the setup flow, and [Compatibility](use/compatibility.md) defines supported operations and protocol translations.

## Routes and slugs

An ordinary request names a published route slug in `model` or the native request URL (uploads and model-less operations use `X-OLP-Route`, and retained-resource follow-ups resolve the route from the gateway-owned resource ID). A route defines allowed operations, provider targets, overall deadline, attempt budget, and fidelity policy (`strict` preserves native contracts; `transformed` permits protocol translation and redaction). Changing fidelity publishes a new route revision while earlier retained resources keep their creation contract. See [Routing](use/routing.md#routes).

## Provider drafts, revisions, and certification

A provider connection starts as a draft. Discovery lists candidate models, while server-side certification runs bounded probes for each exact `(provider, model, operation, surface, mode)` tuple a route will serve. Activation publishes connection settings, enabled certified models, and exact credential versions together. Semantic or transport changes invalidate certification, and rotated credentials need validation before reactivation. See [Provider lifecycle](use/routing.md#provider-lifecycle).

## Runtime generations and pinning

Publication compiles related route and provider revisions into one numbered runtime generation with a SHA-256 digest. Gateways install complete valid generations atomically and keep serving the previous generation if installation fails. Every request pins the generation and policy revisions it admitted under. Live revocation stays independent of pinning, so new work presenting an API key, workload JWT, delegated token, or task capability token refuses once key authority is stale past 60 seconds. See [Architecture](develop/architecture.md#runtime-publication-and-authority).

## Organizations, projects, and identity

Organizations group projects at one level so organization managers and viewers inherit access. Projects own providers, routes, API keys, guardrails, MCP servers, toolsets, agents, prompts, retrieval bindings, and code-mode pools; unassigned resources stay installation-wide. Interactive members hold an installation role (`owner`, `operator`, `developer`, or `viewer`) paired with global or assigned-project scope via local password/MFA, OIDC, SAML, or SCIM. Automation uses management tokens, and machine workloads authenticate via registered workload JWT issuers. See [Access control](use/access.md).

## Keys, permissions, rotation, and limits

API keys (`olp_`) are machine principals whose secrets are stored only as purpose-separated digests. Each key grants independent scopes (`inference`, `models_read`, `guardrails`, `tools`, `agents`, `traces_write`, `delegate`) narrowed by project, routes or route groups, toolsets, agents, and CIDR allowlists.

Overlap rotation issues a new secret version (keeping up to 8 previous secrets valid for up to 86,400 seconds) without splitting counters or history. Pausing a key halts all versions once replicas install the pause generation; revoking or expiring denies every version permanently.

Every applicable limit boundary must pass before admission: monetary budgets stack across installation, organization, project, budget group, attribution label pair, end-user, named-route, and API-key tiers (measured on provider `cost` or consumer `charge` per `cost_basis`) alongside provider connection and slot supply caps. Calendar windows follow the configured budget time zone, rate/token windows use UTC minutes, known exhaustion returns `429`, and unknown balances fail closed with `503` until [reconciliation](operate/operations.md#spend-budget-reconciliation). Admission limits protect the gateway rather than acting as exact invoice caps.

## End users and attribution

Projects and keys enforce bounded machine labels via `required_attribution_keys`, `attribution_defaults`, and `allowed_attribution_keys` (including attribution spend budgets and the reserved `delegation_pair` key). Keys can identify end users via `X-OLP-End-User` (`header` mode) or provider fields (`native` mode), storing only an installation- and project-separated HMAC digest in ledgers and policies. See [End-user identity](use/access.md#end-user-identity).

## Attempts, usage, and pricing

One request can produce multiple provider attempts through retry or fallback, each keeping its own pinned revisions, observed usage, and outcome. Committed streams never restart on another provider, ambiguous creates are never blindly repeated, and cancellation cannot erase provider-accepted usage. Provider `cost` estimates upstream charges while consumer `charge` applies rate cards; missing usage stays incomplete and missing prices stay unpriced rather than turning into zero. See [Pricing](operate/pricing.md) and [FinOps](operate/finops.md).

## Guardrails

Guardrails evaluate prompts, responses, and tool content under project-owned immutable definitions and ordered policies spanning built-in detectors, external HTTP adapters, model/semantic evaluators, and confined WebAssembly plugins. Policies attach additively across installation, organization, project, route/toolset, and API-key scopes, record content-free evidence, and can be invoked standalone at `/v1/guardrails/apply`. See [Guardrails](use/guardrails.md).

## Agents, MCP servers, toolsets, prompts, and workflows

Operators register remote (`streamable_http`) or approved experimental `stdio` MCP servers, certify immutable tool catalogs, and compose published toolsets, versioned prompts (`staging`/`production` labels for transformed-route expansion), and published A2A `1.0.0` agents.

Transformed routes with `tool_execution: "gateway"` run bounded model-and-tool loops inside the gateway, pausing with sealed `olpa_` tokens for human approval on non-`read_only` tools. Published A2A agents proxy `/a2a/{agent}` with pinned card digests, background task monitoring, and short-lived `olpt_` callback capability tokens. OAuth-backed MCP servers and agents enforce personal user grants or Entra on-behalf-of exchanges, and approved workload agents can mint short-lived delegated tokens (`olpd_`). Every workflow and A2A send records content-free runs, steps, approvals, spans, and durable provisional exposure in `execution_debits`. See [Agents and MCP servers](use/agents.md).

## Retained resources, retrieval, media jobs, and batches

Provider-retained resources (files, batches, vector stores, stored Responses, fine-tuning jobs, containers, skills, context caches, managed agents) stay pinned to their creating key, project, provider revision, slot, credential version, and route fidelity with no failover. Asynchronous video jobs track durable lifecycle and worker reconciliation separately in `media_jobs`. Cloud retrieval bindings expose query-only access to Bedrock Knowledge Bases, Vertex RAG corpora, and Azure AI Search at `/v1/retrieval/{binding_id}/query`. See [Retrieval](use/retrieval.md), [Durable media jobs](use/media.md#durable-media-jobs), and [Retained state and batches](use/compatibility.md#provider-retained-state-and-batches).

## Response and prompt caching

Routes can opt into encrypted exact or semantic response caching in a dedicated evicting Valkey instance, scoped by `key`, `project`, or `route` and keyed by effective route, provider, and guardrail revisions. Transformed routes can also insert omitted provider prompt-caching controls (OpenAI/Azure `prompt_cache_key` and Anthropic ephemeral breakpoints). See [Response caching](use/caching.md).

## Plugins

Plugins are owner-installed, owner-approved WebAssembly extensions running confined on `wazero` with SHA-256 digest identity and explicit network origin allowlists. Plugins supply provider authentication/hosting around built-in dialects, custom guardrail evaluators, or route selector predicates. See [Plugins](use/plugins.md).

## What is stored and what never is

Request history, audit logs, and trace spans retain bounded identifiers, timing, status, usage, pricing provenance, and permitted attribution labels. They exclude prompts, outputs, reasoning, tool payloads, uploaded bytes, raw headers, and credentials. Features that touch content use separate explicit contracts: temporary upload spools, gateway ownership mappings for provider-retained resources, sealed continuation/approval state, encrypted response caching, and owner-enabled best-effort external [payload capture](operate/observability.md#payload-capture) (where redaction failures drop the record rather than sending unredacted data). See [Security](develop/security.md).

## Code accounts and conversation trees

[Code mode](use/code-mode.md) serves coding clients at `/code/{slug}` with native model names, enrolled subscription accounts, optional direct or fallback paid API targets, and optional Z.ai research MCP tools. Each conversation tree pins at most one account per subscription family across resumes, reconnects, and child threads, refusing unavailable or revoked pins rather than silently moving account-owned state. See [Code-mode qualification](develop/qualification.md#code-mode-qualification).

## Request lifecycle

An ordinary request authenticates the caller, checks scope/project/route authority, pins runtime policy, runs admission and input guardrails, selects targets and credential slots, executes within the shared deadline and attempt budget, observes usage, settles attempts, releases leases, and persists content-free request facts. Code mode runs on its own native forwarding and conversation-admission path so subscription account ownership stays isolated from ordinary route fallback rules.
