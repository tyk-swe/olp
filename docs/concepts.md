# Concepts

OLP separates the model name a caller sends from the provider deployment that serves it so operators can configure, replace, or rebalance providers without changing clients. [Getting Started](getting-started.md) walks through the setup flow, and [Compatibility](use/compatibility.md) defines supported operations and protocol translations.

## Routes and slugs

Clients normally send the published route slug in `model` or the native request URL. Uploads and other operations without a model can use `X-OLP-Route`. Follow-up calls on retained resources resolve the route from the gateway-owned ID. In [code mode](use/code-mode.md#client-configuration), the slug goes in the URL and the request names a model or alias on that route.

A [route](use/routing.md#routes) defines allowed operations, provider targets, an overall deadline, an attempt budget and a fidelity policy. Strict routes preserve native contracts. Transformed routes permit protocol translation and redaction. Changing fidelity publishes a new revision. Existing retained resources keep their creation contract.

## Provider drafts, revisions, and capabilities

A provider connection starts as a draft. Discovery lists candidate models. Enabling a model with no capabilities declares the connector defaults unless you provide an explicit list. Activation publishes connection settings, enabled models, capabilities and credential versions together. See [Provider lifecycle](use/routing.md#provider-lifecycle).

## Runtime generations and pinning

Activation writes a numbered runtime generation with a SHA-256 digest in the same transaction as the change. A [configuration promotion](operate/automation.md#configuration-promotion) can combine several serving changes in one generation. Draft-only edits leave the active generation alone.

Gateways install each generation atomically and keep serving the previous generation if installation fails. Each request keeps the generation and policy revisions in effect at admission. Gateways refresh revocations independently. Once key authority reaches its 60-second freshness limit, they refuse new work presenting an API key, workload JWT, delegated token or task capability token. See [runtime publication and authority](develop/architecture.md#runtime-publication-and-authority).

Use **Health** to compare desired and installed generations. A ready gateway can still report degraded diagnostics. Check [accounting completeness](operate/operations.md#accounting-delivery-and-shutdown) separately before relying on spend reports.

A [routing preview](use/routing.md#explain-and-observe) evaluates the published
release. The process serving the preview may still be installing it. A
preview can explain static exclusions, while the serving gateway checks
current credentials, quotas and key authority at dispatch.

## Organizations, projects, and identity

Organizations group projects at one level. Organization managers and viewers inherit access to those projects. Projects can own providers, routes and API keys. Some resources, including retrieval bindings and code-mode pools, require a project.

Members have an installation role (`owner`, `operator`, `developer` or `viewer`) and global or assigned-project access. Members sign in with a local password, OIDC or SAML. SCIM provisions users and groups. Automation uses management tokens, and machine workloads can authenticate through registered JWT issuers. See [Access control](use/access.md).

## Keys, permissions, rotation, and limits

API keys (`olp_`) are machine principals whose secrets are stored only as purpose-separated digests. Each key grants independent scopes (`inference`, `models_read`, `guardrails`, `tools`, `agents`, `traces_write`, `delegate`) narrowed by project, routes or route groups, toolsets, agents, and CIDR allowlists.

Overlap rotation issues a new secret version while keeping up to eight previous versions valid for up to 86,400 seconds. They share counters and history. A [pause](use/access.md#pausing-an-api-key) blocks new work for every version as each replica installs the pause generation. Revocation and expiry apply to all versions.

Admission checks all applicable limits. Monetary budgets stack across the installation, organization, project, budget group, attribution label pair, end user, named route and API key. They measure provider `cost` or consumer `charge` according to `cost_basis`. Calendar windows use the budget time zone. Rate and token windows use UTC minutes.

An exhausted hard consumer budget returns `429`. A [soft cost cap](use/access.md#installation-and-project-budgets) records exhaustion and allows the request if all other limits pass. Unknown balances fail closed with `503` until [reconciliation](operate/operations.md#spend-budget-reconciliation). Route, connection and slot [supply caps](use/routing.md#credential-pools-and-limits) can exclude targets or trigger a budget fallback. An exhausted route with no usable fallback can return `503 supply_budget_exhausted`. Admission limits cannot guarantee an exact invoice cap.

## End users and attribution

Projects and keys enforce bounded machine labels via `required_attribution_keys`, `attribution_defaults`, and `allowed_attribution_keys` (including attribution spend budgets and the reserved `delegation_pair` key). Keys can identify end users via `X-OLP-End-User` (`header` mode) or provider fields (`native` mode), storing only an installation- and project-separated HMAC digest in ledgers and policies. See [End-user identity](use/access.md#end-user-identity).

## Attempts, usage, and pricing

One request can produce multiple provider attempts through retry or fallback, each keeping its own pinned revisions, observed usage, and outcome. Committed streams never restart on another provider, ambiguous creates are never blindly repeated, and cancellation cannot erase provider-accepted usage. Provider `cost` estimates upstream charges while consumer `charge` applies rate cards. Missing usage stays incomplete and missing prices stay unpriced. Neither counts as zero. See [Pricing](operate/pricing.md) and [FinOps](operate/finops.md).

## Guardrails

Guardrails evaluate prompts, responses, and tool content under project-owned immutable definitions and ordered policies spanning built-in detectors, external HTTP adapters, model/semantic evaluators, and confined WebAssembly plugins. Policies attach additively across installation, organization, project, route/toolset, and API-key scopes, record content-free evidence, and can be invoked standalone at `/v1/guardrails/apply`. See [Guardrails](use/guardrails.md).

## Agents, MCP servers, toolsets, prompts, and workflows

Operators register remote (`streamable_http`) or approved experimental `stdio` MCP servers, certify immutable tool catalogs, and compose published toolsets, versioned prompts (`staging`/`production` labels for transformed-route expansion), and published A2A `1.0.0` agents.

Transformed routes with `tool_execution: "gateway"` run bounded model-and-tool loops inside the gateway, pausing with sealed `olpa_` tokens for human approval on non-`read_only` tools. Published A2A agents proxy `/a2a/{agent}` with pinned card digests, background task monitoring, and short-lived `olpt_` callback capability tokens. OAuth-backed MCP servers and agents enforce personal user grants or Entra on-behalf-of exchanges, and approved workload agents can mint short-lived delegated tokens (`olpd_`). Every workflow and A2A send records content-free runs, steps, approvals, spans, and durable provisional exposure in `execution_debits`. See [Agents and MCP servers](use/agents.md).

## Reasoning across turns

On a translated route, the client can carry a sealed copy of the upstream assistant turn in conversation history. Send the complete turn back in order, including empty signed blocks. A different upstream identity or edited history can invalidate the state. This is separate from provider-retained resources and from negotiated tool continuations. See [reasoning across turns](use/compatibility.md#reasoning-across-turns) for the fields each client must return.

## Retained resources, retrieval, media jobs, and batches

Provider-retained resources (files, batches, vector stores, stored Responses, fine-tuning jobs, containers, skills, context caches, managed agents) stay pinned to their creating key, project, provider revision, slot, credential version, and route fidelity with no failover. Asynchronous video jobs track durable lifecycle and worker reconciliation separately in `media_jobs`. Cloud retrieval bindings expose query-only access to Bedrock Knowledge Bases, Vertex RAG corpora, and Azure AI Search at `/v1/retrieval/{binding_id}/query`. See [Retrieval](use/retrieval.md), [Durable media jobs](use/media.md#durable-media-jobs), and [Retained state and batches](use/compatibility.md#provider-retained-state-and-batches).

## Response and prompt caching

Routes can opt into encrypted exact or semantic response caching in a dedicated evicting Valkey instance, scoped by `key`, `project`, or `route` and keyed by effective route, provider, and guardrail revisions. Transformed routes can also insert omitted provider prompt-caching controls (OpenAI/Azure `prompt_cache_key` and Anthropic ephemeral breakpoints). See [Response caching](use/caching.md).

## Plugins

WebAssembly plugins are owner-installed, owner-approved extensions running confined on `wazero` with SHA-256 digest identity and explicit network origin allowlists. They supply provider authentication/hosting around built-in dialects, custom guardrail evaluators, or route selector predicates. See [Plugins](use/plugins.md).

Code mode also supports owner-approved containerized provider plugins (Magpie, OpenCode and pi) running through `olp-runner` on managed Docker or Kubernetes runtimes or paired local computers, with isolated network egress and pool consent. See [Code Mode provider plugins](use/code-provider-plugins.md).

## What is stored and what never is

Request history, audit logs, and trace spans retain bounded identifiers, timing, status, usage, pricing provenance, and permitted attribution labels. They exclude prompts, outputs, reasoning, tool payloads, uploaded bytes, raw headers, and credentials. Features that touch content use separate explicit contracts: temporary upload spools, gateway ownership mappings for provider-retained resources, sealed continuation/approval state, encrypted response caching, and owner-enabled [payload capture](operate/observability.md#payload-capture). Capture sends selected fields to an external sink and can separately retain a redacted copy in PostgreSQL for up to 30 days. Redaction failures drop the record. See [Security](develop/security.md).

## Code accounts and conversation trees

[Code mode](use/code-mode.md) serves coding clients at `/code/{slug}` with native model names, enrolled subscription accounts, optional direct or fallback paid API targets, and optional Z.ai research MCP tools. Each conversation tree pins at most one account per subscription family across resumes, reconnects, and child threads, refusing unavailable or revoked pins rather than silently moving account-owned state. See [Code-mode qualification](develop/qualification.md#code-mode-qualification).

## Request lifecycle

An ordinary request authenticates the caller, checks scope/project/route authority, pins runtime policy, runs admission and input guardrails, selects targets and credential slots, executes within the shared deadline and attempt budget, observes usage, settles attempts, releases leases, and persists content-free request facts. Code mode runs on its own native forwarding and conversation-admission path so subscription account ownership stays isolated from ordinary route fallback rules.
