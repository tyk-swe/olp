# Architecture

This guide maps OLP's feature ownership, package layering, and runtime publication rules. Production Go code lives under `internal/`, public packages live under capability-named top-level folders (`plugin/`, `management/`, `inference/`, and `guardrails/`), and `cmd/olp` starts the binary. Folders are named for the bounded context that owns the behavior rather than for a layer. The console mirrors the same feature boundaries under `console/src/lib/features/`, and reads shared by several console features live under `console/src/lib/domain/`. PostgreSQL migrations live under `internal/platform/database/migrations/`.

| Area | Backend and console owner |
| --- | --- |
| Connections, certification, catalog and provider grants | `internal/providers/` (with `codeimport/`, `connection/` including the mounted provider loader, `probe/`, `invoke/`, `catalog/` and `grants/`), `internal/connectors/` (with `cloud/`, `config/` and `contracts/`), and console `providers/` |
| Routes, publication, caching and selection | `internal/routes/` (inference routes, with `catalog/` and `simulate/`), `internal/routing/` (compilation and selection), `internal/release/` (runtime publication and installation, with `admin/` for generation history), `internal/cache/` (with `admin/`), and console `routes/` |
| Users, keys, identity and consumer auth | `internal/identity/` (accounts, sign-in and sessions in the root package, with `mfa/`, `oidc/`, `saml/`, `scim/`, `keys/` with `admin/`, `workload/`, `authority/` and `consumer/`), `internal/access/authz/` (callers, roles and operations), and console `identity/` and `access/` |
| Management transport, console shell and CLI | `internal/access/` (authentication, route registration, transactions, replay, audit writing, OpenAPI serving, `httpkit/`, `contract/`, and `console/`), `internal/audit/` (audit log reads), `internal/overview/` (overview counts), `internal/domain/problem/` (the [problem values](management.md#problem-values) that modules return), `internal/cli/`, and console `overview/` |
| Projects, installation settings and policy | `internal/projects/` (with `settings/` and a shared `budgets/` package for aggregate and attribution budgets, limit groups and increase requests), `internal/limits/`, and console `access/`, `settings/` and `budgets/` |
| Notifications | `internal/notifications/` (with `admin/` for management), and console `notifications/` |
| Gateway admission and execution | `internal/gateway/` (assembly, with `kernel/`, `pinned/`, `workflow/`, `respcache/`, `guardeval/`, `surface/` packages, `batch/`, `code/` with `research/`, `duplex/`, `events/`, `fault/`, `guardstream/`, `health/`, `ingress/`, `models/`, `probes/`, `prompts/`, `quota/`, `refs/` and `traces/`), and console `playground/` and `health/` |
| Retained resources and media | `internal/resources/` (typed stores, with `admin/`, `worker/` and `batches/`), `internal/media/` (with `jobs/`, `jobs/admin/` and `transport/`), and console `resources/` and `media/` |
| Retrieval bindings and backend codecs | `internal/retrieval/` (with `admin/`), query handling in `internal/gateway/surface/retrieval/`, and console `resources/` |
| Code mode | `internal/code/` (vocabulary, with `admin/` for code-mode route CRUD and related management endpoints, `adapter/`, `client/`, `cloak/`, `wire/`, plan profiles and plugins in `plans/`, subscription auth plugins in `auth/`, and `sessions/` with `accounts/` and `allowance/`), forwarding in `internal/gateway/code/` with the proxy in `internal/gateway/code/research/`, and console `code-mode/` |
| Source, operation, protocol and lifecycle contracts | `internal/domain/` (`oif/`, `ids/`, `problem/`, `ptr/`, `surface/`, `priority/`, `prompts/`, `vendors/`, `attribution/`, `cache/`, `pricing/`, `guardrail/`, `agent/`, `retained/`, `operations/` with `registry/`, and `protocols/` with `gemini/`, `openai/`, `wire/`, `sse/` and `awsframe/`) and `internal/connectors/contracts/` (`interaction/`, `unary/`, `duplex/` and `media/`) |
| Accounting, pricing, billing and exports | `internal/usage/` (event contract, with `completeness/`, `delivery/`, `ingest/`, `param/`, `pricebook/`, `rates/`, `reports/`, `retention/`, `signals/` and `billing/`, where `completeness/`, `pricebook/` and `reports/` each keep their management endpoints in `admin/`), `internal/export/` (with `capture/` and `destination/`, each with `admin/`, plus `focus/`, `sinks/` and `stream/`), and console `usage/` and `exports/` |
| Plugins and guardrails | `internal/plugins/` (the host runtime, with `admin/` for installation management and `index/`), `plugin/`, `internal/guardrails/` (with `activation/`, `attachment/`, `credential/` with `admin/`, `definition/`, `policy/` and `vendor/`), and console `plugins/` and `guardrails/` |
| Agent execution, tasks and delegation | `internal/agents/` (`a2a/` with `admin/`, `delegation/admin/`, `investigations/`, `publications/`, `runs/` with `admin/`, and `tasks/` with `admin/`), and console `agents/` |
| MCP registration and tool execution | `internal/mcp/` (`accounting/` with `admin/`, `messages/`, `mgmt/`, `registration/`, `sessions/`, `stdio/` and `upstream/`), and console `agents/` |
| Personal grants for MCP and agent calls | `internal/grants/personal/` (with `admin/` for enrollment management), and console `agents/` |
| Promotion and process lifetime | `internal/promotion/` kernel, one subpackage per document section, `internal/promotion/admin/`, `cmd/olp/`, and `internal/platform/database/` |
| Egress, secrets, upstream classification and telemetry | `internal/platform/` (`audit/`, `concurrency/`, `coordination/`, `database/`, `egress/`, `httpwire/`, `metric/`, `panics/`, `secrets/` with `store/`, `signing/`, `staging/`, `telemetry/`, `upstream/` and `worker/`), `internal/observability/`, and console `health/` |

## Area guides

| Guide | Covers |
| --- | --- |
| [Management features](management.md) | [Adding a management endpoint](management.md#adding-a-management-endpoint) and [contracts and feature ownership](management.md#contracts-and-feature-ownership) |
| [Gateway](gateway.md) | [Gateway packages](gateway.md#gateway-packages), [request path and headers](gateway.md#request-path), and [execution models](gateway.md#execution-models) |
| [Limits and accounting](accounting.md) | [Limits and budgets](accounting.md#limits-and-budgets), [retained generation accounting](accounting.md#retained-generation-accounting) and [caller-supplied credentials](accounting.md#caller-supplied-provider-credentials) |
| [Security](security.md) | Trust boundaries, principals, authorization, secrets, plugin confinement and audit |
| [Catalog maintenance](catalog.md) | Signed model facts, prices, signing keys and calibration |
| [Qualification](qualification.md) | Pre-merge tiers, provider and guardrail inventories, and code-mode qualification lanes |
| [Plugin authoring](plugin-authoring.md) | WebAssembly plugin SDK, manifest, grants, guardrails and ABI v2 reference |

## Structure conventions

Keep the Go package layering below intact so serving, management, pure domain logic, and shared infrastructure stay decoupled. Frontend boundaries are documented in [`console/README.md`](../../console/README.md#boundaries).

| Area | Scope | Convention |
| --- | --- | --- |
| Serving | `internal/gateway` and its subpackages | Keep `internal/access`, `internal/access/authz` and `internal/access/httpkit` out of everything the gateway imports, directly or through another package, and pass what each surface needs through `cmd/olp`. The generated types in `internal/access/contract` are vocabulary and may be imported. Within the gateway, only assembly, surfaces, pinned operations and probes may import the kernel. Keep surfaces and pinned operations out of the kernel's imports. |
| Management kit | `internal/access` and its subpackages | Inside `internal/`, import only `internal/access`, `internal/domain`, `internal/platform` and `internal/identity/authority`. Only `cmd/olp` wires serving, features and the management kit together. |
| Domain | `internal/domain` and its subpackages | Pure vocabulary and logic. Import only `internal/domain` inside `internal/`, and avoid `net/http`, `database/sql`, pgx and Valkey. Take values in as arguments and do I/O in the caller. |
| Platform | `internal/platform` and its subpackages | Shared infrastructure that features build on. Import only `internal/platform` and `internal/domain` inside `internal/`. |
| Routing | `internal/routing` | Keep pgx, `internal/platform/database`, `internal/platform/egress`, `internal/access` and `internal/release` out of routing imports. |

## Where new code goes

Start from the owner in the table at the top of this guide. Feature behavior lives in the feature package with its SQL, validation and audit provenance, while `internal/access` remains the management kit with no feature logic inside it. The console screen for a feature lives in the matching folder under `console/src/lib/features/`. Split code by behavior.

A package that `internal/gateway` imports, directly or indirectly, holds no management HTTP handlers. Its handlers go in an `admin/` subpackage that imports the parent, and the parent exports only what those handlers call. A package that only the management plane uses keeps its handlers in place in `api.go`. Existing `admin/` examples include `internal/agents/a2a/admin`, `internal/agents/delegation/admin`, `internal/agents/runs/admin`, `internal/agents/tasks/admin`, `internal/cache/admin`, `internal/code/admin`, `internal/export/capture/admin`, `internal/export/destination/admin`, `internal/grants/personal/admin`, `internal/guardrails/credential/admin`, `internal/identity/keys/admin`, `internal/mcp/accounting/admin`, `internal/media/jobs/admin`, `internal/notifications/admin`, `internal/plugins/admin`, `internal/promotion/admin`, `internal/release/admin`, `internal/resources/admin`, `internal/retrieval/admin`, `internal/usage/completeness/admin`, `internal/usage/pricebook/admin` and `internal/usage/reports/admin`.

A console read or picker that two or more features need goes in the [domain layer](../../console/README.md#domain-layer). A new gateway surface is a package under `internal/gateway/surface/`, work every surface shares belongs in `internal/gateway/kernel/`, and a gateway handler that can be built from its own collaborators belongs in its own package under `internal/gateway/`. Process wiring belongs in `cmd/olp`, where `Run` coordinates startup and shutdown. `cmd/olp/management.go` registers the management routes by area, and `cmd/olp/workers.go` assembles the recovery workers. A new small package is justified only when it owns behavior of its own or breaks an import cycle with stable vocabulary, as `internal/domain/ids` and `internal/identity/authority` do. A wrapper whose only job is forwarding to another package belongs in that package instead.

## Runtime and immutable sources

Published releases freeze configuration and credential bytes. A `routing.View` keeps published maps private and returns detached selected values while reusing compiled contracts. Serving never copies complete snapshots per request. Live authority refresh progresses independently with monotonic freshness and generation fences. Historical remote-secret lookup occurs outside short authorized database transactions, followed by revocation revalidation.

Worker health belongs to `internal/platform/worker`. Reporters receive their task and region explicitly and can write through a caller-owned transaction. Application shutdown waits for every registered worker, including workflow recovery, before closing its dependencies.

Routing has no runtime-manager or database dependency. `Snapshot.Compile` validates configuration and publishes a complete set of derived contracts only after every target succeeds, while `Snapshot.ValidateRouteContracts` checks route contracts independently. Runtime owns installation and live credentials, and management boundaries translate routing validation failures to HTTP problems. `Snapshot.Clone` and `connectors.Config.Clone` give new owners independent mutable configuration, while immutable plugin profiles may be shared. Connector configuration constructs serving identities for every operation. Provider management reads health statistics from observability, which the gateway can report without depending on provider management.

`routing/revision.go` owns pure revision decoding. `routing/release_pin.go` verifies exact historical provider, route, target, slot and credential identity for retained and media work. Ambiguous migration backfills remain null and refuse rather than substituting current configuration. The runtime credential source owns current and historical resolution, while grant eligibility remains live. `resources.Resolver` returns the proved historical target as one value. `internal/providers/invoke` binds that target to current credentials, network secrets and its connection scope. Resource revision and release-snapshot decoders remain separate, as do consumer-specific eligibility and timeout rules. Caller credentials use ephemeral connections.

OIF sources retain immutable JSON spans, presence and numeric provenance without provider or storage dependencies. `internal/domain/protocols/wire` owns neutral envelopes and format names, and codecs own parsing, validation and encoding. Request transformations return a new request or an immediate error and preserve the original source. Decoders reject duplicate keys, invalid UTF-8 and surrogates, and accessors copy or expose explicit immutable views. Protocol owners validate bounded native events and terminal proof, and local projection cannot invent provider completion.

## Process modes

`all` serves both the management API and the inference endpoints. `control` serves management only. `gateway` serves inference only and needs the database and `OLP_AUTH_HMAC_KEY_FILE` for authority. Database-encrypted provider credentials also require `OLP_MASTER_KEY_FILE`. A gateway using `OLP_CONNECTOR_CONFIG_FILE` may omit the master key for mounted default-slot credentials, though enabled named pools require it. `worker` publishes no public listener and runs only the accounting, media reconciliation and [recovery plane](../operate/operations.md#replicated-worker-health), which `all` also runs. An installation that serves traffic with `gateway` and `control` needs at least one `worker` replica for accounting, budget reconciliation, retention, media job polling and plugin grant refresh to run. Gateway readiness on the private `GET /health/ready` listener fails while the key-authority snapshot is missing or stale.

`delivery.Delivery` (`internal/usage/delivery`) owns one producer identity, bounded intake, durable registration, writer, loss reporting and accounting readiness. Startup registers it before spending producers run. Shutdown drains requests and probes while runtime authority remains available, then closes and flushes delivery before stopping consumers. Failed producer drains mark the epoch unclean.

## Runtime publication and authority

Activation validates and records one immutable numbered runtime release with a SHA-256 digest. Gateways install only complete valid releases with decryptable credentials, and a failed installation keeps the previous release.

Each route pins strict or transformed fidelity. Strict targets require admitted operation contracts and refuse redaction, while transformed routes translate and may redact. New revisions switch fidelity, while retained resources keep creation contracts. See [route fidelity](../use/routing.md#route-fidelity).

Key and credential authority refreshes independently every five seconds and is stale after 60 seconds from the start of its last successful read in monotonic time, returning `503 authority_unavailable` for new work until fresh. Admitted ordinary streams may finish while realtime rechecks, and revoked or lapsed credential versions remain denied even under historical releases with no attempt spent for skipped slots. Plan skip reasons use `credential_revoked`, `credential_lapsed`, `credential_stale_authority` or `credential_external_secret_unavailable`, with network, session and media-specific equivalents. See [gateway keys](security.md#gateway-keys) for credential storage and principal boundaries.
