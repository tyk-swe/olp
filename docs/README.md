# OpenLLMProxy handbook

This handbook explains how to use, operate, and extend OpenLLMProxy. Start with [Getting Started](getting-started.md) to install OLP, connect a provider, publish a route, and make a request. Read [Concepts](concepts.md) next for the route, publication, key, and accounting model that the guides rely on.

The guides describe this checkout. For an existing installation, check `olp version`, review the [changelog](../CHANGELOG.md) and read the [upgrade procedure](operate/deployment.md#upgrade-an-existing-release) before changing binaries or database images.

## Use the gateway

| Task | Guide |
| --- | --- |
| Choose connection profiles, cloud providers, authentication, and private networking | [Providers and profiles](use/providers.md) |
| Enable models, manage credential pools, and configure routes and routing policies | [Provider lifecycle and routing](use/routing.md) |
| Serve vendor media codecs and manage durable media jobs | [Vendor media](use/media.md) |
| Query cloud knowledge bases, RAG corpora, and search indexes | [Cloud retrieval bindings](use/retrieval.md) |
| Check endpoint, protocol, retained-state, and translation support | [Provider compatibility](use/compatibility.md) and [reasoning across turns](use/compatibility.md#reasoning-across-turns) |
| Configure SDKs, frameworks, and coding clients | [Clients](use/clients.md) and [Code mode](use/code-mode.md) |
| Manage users, projects, keys, identity, and budgets | [Access control](use/access.md) |
| Register MCP servers and publish toolsets, prompts, A2A agents, and workflows | [Agents and MCP servers](use/agents.md) |
| Enforce content, tool, model, and external guardrail policies | [Guardrails](use/guardrails.md) |
| Cache responses or coordinate provider prompt caching | [Response caching](use/caching.md) |
| Connect a Magpie, OpenCode or pi provider | [Code Mode provider plugins](use/code-provider-plugins.md) |
| Install, approve, and manage WebAssembly plugins | [Plugins](use/plugins.md) |
| Inspect request traffic and gateway status, try a route, or publish a model catalog | [Console](use/console.md) |

## Operate an installation

| Task | Guide |
| --- | --- |
| Deploy, size, and verify a production installation | [Production deployment](operate/deployment.md) |
| Configure environment variables, file secrets, presets, and egress allowlists | [Configuration reference](operate/configuration.md) |
| Investigate [cost admission failures](operate/operations.md#accounting-delivery-and-shutdown), reconcile queues, back up and recover | [Operations runbook](operate/operations.md) |
| Configure export sinks, payload capture, tracing, metrics, and notifications | [Observability](operate/observability.md) |
| Understand list prices, commitments, discounts, and consumer charges | [Pricing](operate/pricing.md) |
| Export FOCUS and metering data and reconcile provider invoices | [FinOps](operate/finops.md) |
| Bind external secret versions, configure [Azure Key Vault](operate/external-secrets.md#azure-key-vault-urls) or wrap master keys | [External secrets](operate/external-secrets.md) |
| Automate with the CLI, configuration promotion, management MCP or CI, and check Terraform integration guidance | [Management automation](operate/automation.md) |

## Develop and qualify changes

[Contributing](../CONTRIBUTING.md) covers local setup and the change workflow, and [Testing](../tests/README.md) covers test tiers and placement rules.

See the OpenAPI documents for [management](../management/management.json), [OLP inference extensions](../inference/inference.json) and [guardrails](../guardrails/guardrails.json). The [console developer guide](../console/README.md) covers browser code and local proxy behavior.

| Task | Guide |
| --- | --- |
| Find feature owners, package layering rules, process modes, and runtime publication | [Architecture](develop/architecture.md) |
| Reproduce console accessibility issues and verify proposed fixes against WCAG 2.2 | [Console accessibility audit](develop/accessibility.md) |
| Work on gateway packages, request admission, headers, and execution models | [Gateway](develop/gateway.md) |
| Add a management endpoint and update OpenAPI contract fragments | [Management features](develop/management.md) |
| Change limits, budgets, retained accounting, or caller-supplied credentials | [Limits and accounting](develop/accounting.md) |
| Review trust, authorization, secret, and data boundaries | [Security architecture](develop/security.md) |
| Maintain signed model facts, prices, signing keys, and calibration | [Reference catalog](develop/catalog.md) |
| Review qualification tiers, vendor inventories, and code-mode lanes | [Qualification](develop/qualification.md) |
| Author a provider, guardrail, or route-selector WebAssembly plugin | [Writing a plugin](develop/plugin-authoring.md) |

For performance work, use the [focused benchmarks](../tests/README.md#architecture-and-performance-checks).
The [console screenshots](images/) illustrate route selection, release previews
and cost admission diagnostics in the guides.
