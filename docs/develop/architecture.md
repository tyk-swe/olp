# Architecture

This guide maps OLP's feature ownership, package layering, and runtime publication rules. Production Go code lives under `internal/`, public packages live under capability-named top-level folders (`plugin/`, `management/`, `inference/`, and `guardrails/`), and `cmd/olp` starts the binary. Folders are named for the bounded context that owns the behavior rather than for a layer. The console mirrors the same feature boundaries under `console/src/lib/features/`, and reads shared by several console features live under `console/src/lib/domain/`. PostgreSQL migrations live under `internal/platform/database/migrations/`.

| Area | Backend and console owner |
| --- | --- |
| Connections, certification, catalog and grants | `internal/providers/` (with `connection/`, `probe/`, `invoke/`, `catalog/`, and `grants/`), `internal/connectors/` (with `cloud/`, `config/`, and `contracts/`), and console `providers/` |
| Routes, publication, caching and selection | `internal/routes/` (with `catalog/`), `internal/routing/`, `internal/release/`, `internal/cache/` (with `admin/`), and console `routes/` |
| Users, keys, identity and consumer auth | `internal/identity/` (sign-in, sessions, MFA, OIDC, `saml/`, `scim/`, `keys/`, `workload/`, `authority/`, and `consumer/`), `internal/access/authz/` (callers, roles and operations), and console `identity/` and `access/` |
| Management transport, console shell and CLI | `internal/access/` (authentication, route registration, transactions, replay, audit, OpenAPI serving, overview, `httpkit/`, `contract/`, and `console/`), `internal/domain/problem/` (the [problem values](management.md#problem-values) that modules return), `internal/cli/`, and console `overview/` |
| Projects, installation settings and policy | `internal/projects/` (with `settings/` and `budgets/`), `internal/limits/`, and console `access/`, `settings/` and `budgets/` |
| Notifications | `internal/notifications/` and console `notifications/` |
| Admission, execution, media and retained resources | `internal/gateway/` (assembly, execution kernel in `kernel/`, surfaces in `surface/`, plus `batch/`, `code/`, `duplex/`, `events/`, `fault/`, `guardstream/`, `health/`, `ingress/`, `models/`, `probes/`, `prompts/`, `quota/`, `refs/` and `traces/`), `internal/resources/` (with `admin/`, `worker/`, `batches/` and `retrieval/`), `internal/media/` (with `jobs/`, `jobs/admin/` and `transport/`), and console `playground/`, `media/`, `resources/` and `health/` |
| Code mode | `internal/code/` (vocabulary, with `adapter/`, `admin/`, `client/`, `cloak/`, `wire/`, plan profiles and plugins in `plans/`, subscription auth plugins in `auth/`, and `sessions/` with `accounts/` and `allowance/`), plus forwarding and research proxy handling under `internal/gateway/code/` (`research/`), and console `code-mode/` |
| Source, operation, protocol and lifecycle contracts | `internal/domain/` (`oif/`, `ids/`, `problem/`, `ptr/`, `surface/`, `priority/`, `prompts/`, `vendors/`, `attribution/`, `cache/`, `pricing/`, `guardrail/`, `agent/`, `retained/`, `operations/` with `registry/`, and `protocols/` with `gemini/`, `openai/`, `wire/`, `sse/` and `awsframe/`) and `internal/connectors/contracts/` (`interaction/`, `unary/`, `duplex/` and `media/`) |
| Accounting, pricing, billing and exports | `internal/usage/` (event contract, with `completeness/`, `delivery/`, `ingest/`, `param/`, `pricebook/`, `rates/`, `reports/`, `retention/`, `signals/` and `billing/`), `internal/export/` (with `capture/`, `destination/`, `focus/`, `sinks/` and `stream/`), and console `usage/` and `exports/` |
| Plugins and guardrails | `internal/plugins/` (with `index/`), `plugin/`, `internal/guardrails/`, and console `plugins/` and `guardrails/` |
| Agents, MCP registration, tool execution and personal grants | `internal/agents/` (`a2a/`, `investigations/`, `publications/`, `runs/`, `tasks/`), `internal/mcp/` (`accounting/`, `messages/`, `registration/`, `sessions/`, `stdio/`, `tools/`, `upstream/`), `internal/providers/grants/personal/`, and console `agents/` |
| Promotion and process lifetime | `internal/promotion/` kernel, one `internal/promotion/<section>/` package per document section, `internal/promotion/admin/`, `cmd/olp/`, and `internal/platform/database/` |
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
| `serving` | `internal/gateway/**` | Do not import `internal/access` or its subpackages so the gateway never depends on the management kit, principals, or management HTTP helpers. Pass what a surface needs in through `cmd/olp`. |
| `management` | `internal/access/**` | Import only `internal/access`, `internal/domain`, `internal/platform`, `internal/identity/authority`, and `management`. Do not import `internal/gateway` or feature modules. Only `cmd/olp` wires serving, features, and the management kit together. |
| `domain` | `internal/domain/**` | Pure vocabulary and logic. Import only `internal/domain` inside `internal/`, and avoid `net/http`, `database/sql`, `github.com/jackc/pgx`, and `github.com/valkey-io`. Take values in as arguments and do I/O in the caller. |
| `platform` | `internal/platform/**` | Shared infrastructure that features build on. Import only `internal/platform` and `internal/domain` inside `internal/`. |

## Where new code goes

Start from the owner in the table at the top of this guide. Feature behavior lives in the feature package with its SQL, validation and audit provenance, while `internal/access` remains the management kit with no feature logic inside it. The console screen for a feature lives in the matching folder under `console/src/lib/features/`. When a module separates its management HTTP handlers from serving code, put those handlers in an `admin/` subpackage (for example `cache/admin`, `code/admin`, `media/jobs/admin`, `resources/admin`, `promotion/admin`). Split code by behavior rather than by arbitrary line count.

A console read or picker that two or more features need goes in the [domain layer](../../console/README.md#domain-layer). A new gateway surface is a package under `internal/gateway/surface/`, work every surface shares belongs in `internal/gateway/kernel/`, and a gateway handler that can be built from its own collaborators belongs in its own package under `internal/gateway/`. Process wiring belongs in `cmd/olp`, where each plane is assembled by one constructor and `Run` owns mode selection, listeners and shutdown ordering. `cmd/olp/management.go` registers the management routes by area, and `cmd/olp/workers.go` returns the background workers that `startRecoveryPlane` supervises. A new small package is justified only when it owns behavior of its own or breaks an import cycle with stable vocabulary, as `internal/domain/ids` and `internal/identity/authority` do. A wrapper whose only job is forwarding to another package belongs in that package instead.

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
