# Architecture

Start with the user action. For a console change, find its page in the
[feature map](../../console/README.md#feature-ownership) and follow the write
through the feature's API module. For an HTTP change, search for the method
and path in the Go registrations. [Management](../../cmd/olp/management.go)
and [gateway](../../internal/gateway/gateway.go) wire those handlers to their
dependencies.

Two examples cover most of the handoffs. Follow [Save & publish](management.md#publishing-a-route)
from a form to a stored revision, then [follow a request](gateway.md#following-a-request)
through that revision. The [published route journey](../../tests/e2e/journey_test.go)
checks that a client can use the route and that the installation records the usage.

Production Go packages below live under [internal](../../internal/).
Public contracts live in `plugin/`, `management/`, `inference/` and `guardrails/`.
Database migrations live in `internal/platform/database/migrations/`.

| Change | Where the rule lives |
| --- | --- |
| Connect or certify a provider | `providers` manages the draft and evidence. `connectors` binds the configuration to an upstream protocol. |
| Publish, preview or select a route | `routes` validates and stores edits. `release` publishes and installs the snapshot. `routing` compiles routes and decides target eligibility, order and enforceable cost bounds for both the gateway and `routes/simulate`. |
| Serve a request | `gateway/surface` handles the client protocol. `gateway/kernel` plans and runs attempts. `domain/protocols` and `domain/operations` own codecs. |
| Manage a user or key | `identity` owns sign-in, keys and consumer authority. `access` authenticates management callers and coordinates writes. |
| Change a project or budget | `projects` stores settings and grants. `identity/authority` selects the [applicable caller limits](accounting.md#limits-and-budgets). `limits` owns counter identities, reservations and balances. |
| Price a request or export usage | `usage/rates` does exact price arithmetic. `gateway` applies live commitments and rate cards when reserving spend. `usage` owns ingestion, billing and reports. `export` owns destinations and delivery. |
| Set retention periods | `usage/retention/periods` reads and validates day counts for telemetry, billing and exports. `usage/retention` runs the purge and rollup worker. |
| Change code mode | `code` owns accounts, sessions and route configuration. `gateway/code` forwards requests. |
| Work with provider state | `resources` owns retained objects and batches, `media` owns media jobs and `retrieval` owns retrieval bindings. |
| Apply a policy or extension | `guardrails` evaluates rules. `plugins` hosts installed modules. |
| Run a task or tool | `agents` owns tasks and delegation. `mcp` owns tool servers and calls, workflow controls and model cost checks. `gateway/workflow` [executes and resumes runs](gateway.md#gateway-tool-execution). |
| Refresh a grant | `grants/personal` owns user grants and `providers/grants` owns provider grants. Both use `grants` for token limits, device polling and refresh locks. |
| Inspect installation activity | `overview`, `observability`, `audit` and `notifications` own summaries, health, audit reads and notifications respectively. |
| Move configuration or start the process | `promotion/importdoc` builds provider and route entries for LiteLLM and Portkey imports. `promotion` applies portable configuration. `cmd/olp` owns startup, workers and shutdown. |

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
| Serving | `internal/gateway` and its subpackages | Keep `internal/access`, `internal/access/authz` and `internal/access/httpkit` out of everything the gateway imports, directly or through another package, and pass what each surface needs through `cmd/olp`. The generated types in `internal/access/contract` are vocabulary and may be imported. Within the gateway, only assembly, surfaces and probes import the kernel. The kernel imports the owners of quota, historical pins, resource references, events, workflow execution, guardrail evaluation and health. It never imports a surface. |
| Management kit | `internal/access` and its subpackages | Inside `internal/`, import only `internal/access`, `internal/domain`, `internal/platform` and `internal/identity/authority`. Only `cmd/olp` wires serving, features and the management kit together. |
| Domain | `internal/domain` and its subpackages | Pure vocabulary and logic. Import only `internal/domain` inside `internal/`, and avoid `net/http`, `database/sql`, pgx and Valkey. Take values in as arguments and do I/O in the caller. |
| Platform | `internal/platform` and its subpackages | Shared infrastructure that features build on. Import only `internal/platform` and `internal/domain` inside `internal/`. |
| Routing | `internal/routing` | Inspect production dependencies with `go list -deps ./internal/routing`. Keep pgx, database loaders, egress, live cloud clients, telemetry, management and release installation out of this graph. |

## Where new code goes

Start from the owner in the table at the top of this guide. Feature behavior lives in the feature package with its SQL, validation and audit provenance, while `internal/access` remains the management kit with no feature logic inside it. The console screen for a feature lives in the matching folder under `console/src/lib/features/`. Split code by behavior.

A package that `internal/gateway` imports, directly or indirectly, holds no management HTTP handlers. Its handlers go in an `admin/` subpackage that imports the parent, and the parent exports only what those handlers call. A package that only the management plane uses keeps its handlers in place in `api.go`. See [credential management](../../internal/guardrails/credential/admin/api.go) for an example.

A console read or picker that two or more features need goes in the [domain layer](../../console/README.md#domain-layer). A new gateway surface is a package under `internal/gateway/surface/`, request orchestration belongs in `internal/gateway/kernel/`, and a gateway handler that can be built from its own collaborators belongs in its own package under `internal/gateway/`. Process wiring belongs in `cmd/olp`, where `Run` coordinates startup and shutdown. `cmd/olp/management.go` registers the management routes by area, and `cmd/olp/workers.go` assembles the recovery workers. A new small package is justified only when it owns behavior of its own or breaks an import cycle with stable vocabulary, as `internal/domain/ids` and `internal/identity/authority` do. A wrapper whose only job is forwarding to another package belongs in that package instead.

## Runtime and immutable sources

Connector profiles, configuration and contract compilers describe how to serve a target. `internal/connectors/transport` handles request authentication, signing, cloud credentials and the live bidirectional stream. Connection options are data in `internal/domain/network`. Applications supply their endpoint policy at validation time.

`internal/guardrails` compiles and applies rules. `internal/guardrails/publication` reads stored definitions. `internal/guardrails/external` supplies the network client, signing, circuit state and external evaluation callbacks. The gateway attaches tracing when binding the engine for a request.

Each snapshot compiles its guardrail definitions and policy entries once. The attachment index orders placements by scope, position and attachment ID. A route or toolset inherits installation, organization and project entries, then adds its own entries. The engine selects the key entries for that project last. All routes in a project share those key entries. The [index](../../internal/guardrails/index.go) sizes each project's key map from that project's attachments and keeps a separate installation-wide ownership check. Evaluation, placement previews and response cache fingerprints use the same ordered policies. Compilation checks the effective entry bound, strict fidelity, route deadlines and pass-through restrictions before installing the derived contracts.

The SQL loader in `internal/usage/measurements` builds private indexes in `internal/usage/signals`. Performance refreshes reuse the rate and discount indexes when their source data is unchanged. A lookup detaches the selected values, including tier and window data. Cost calculation reuses parsed rates.

Published releases freeze configuration, stored credential versions and [external references](security.md#secrets). A `routing.View` keeps published maps private. `LookupRoute` and `LookupProvider` return read-only handles. Use `Clone` on a handle or `FindRoute` and `FindProvider` for editable copies. Selection gives callbacks their own values and detaches plans from cached policies and model facts. Each request reuses a prepared provider for the same route leg, target, model and provider revision. Compiled templates retain private configuration across lookups. Serving never copies complete snapshots per request. Live authority refresh progresses independently with monotonic freshness and generation fences. Historical remote-secret lookup occurs outside short authorized database transactions, followed by revocation revalidation.

Worker health belongs to `internal/platform/worker`. Reporters receive their task and region explicitly and can write through a caller-owned transaction. Application shutdown waits for every registered worker, including workflow recovery, before closing its dependencies.

Routing has no runtime-manager or database dependency. `Snapshot.Compile` validates configuration and publishes a complete set of derived contracts only after every target succeeds, while `Snapshot.ValidateRouteContracts` checks route contracts independently. Runtime owns installation and live credentials, and management boundaries translate routing validation failures to HTTP problems. `Snapshot.Clone` and `connectors.Config.Clone` give new owners independent mutable configuration, while immutable plugin profiles may be shared. Connector configuration constructs serving identities for every operation. The provider health endpoint lives in `internal/observability`, which reads the attempt rows the gateway writes and does not import provider management.

`routing/revision.go` owns pure revision decoding. `routing/release_pin.go` verifies exact historical provider, route, target, slot and credential identity for retained and media work. The runtime credential source owns current and historical resolution, while grant eligibility remains live. `resources.Resolver` returns the historical target as one value. `gateway/pinned` checks whether the caller may still use it, tightens its limits for new work and reuses a compiled template when the installed revision still matches. `internal/providers/invoke` binds that target to current credentials, network secrets and its connection scope. Resource revision and release-snapshot decoders remain separate, as do consumer-specific eligibility and timeout rules. Caller credentials use ephemeral connections.

[Translated turns](../use/compatibility.md#reasoning-across-turns) use `internal/gateway/reasoning` in both ordinary generation and code mode. The gateway supplies the authenticated caller and serving identity. The [protocol codecs](../../internal/domain/protocols/) preserve native part order and format the client-visible fields. The caller carries the sealed state between requests. See [security architecture](security.md#secrets) for the trust boundary.

OIF sources retain immutable JSON spans, presence and numeric provenance without provider or storage dependencies. `internal/domain/protocols/wire` owns neutral envelopes and format names, and codecs own parsing, validation and encoding. Request transformations return a new request or an immediate error and preserve the original source. Decoders reject duplicate keys, invalid UTF-8 and surrogates, and accessors copy or expose explicit immutable views. Protocol owners validate bounded native events and terminal proof, and local projection cannot invent provider completion.

[`oif.Apply` and `ApplySorted`](../../internal/domain/oif/patch.go) validate
overlay paths and provenance against the original document before editing.
They preserve unchanged subtrees byte for byte. Only `ApplySorted` sorts
the root object's keys. Use [protocol capture](../../internal/domain/protocols/capture/)
for unary extraction and streamed field assembly. Policy and delivery live
in [export capture](../../internal/export/capture/).

The console’s [Overview](../use/console.md#overview) combines counts from `GET /api/v1/overview` with separately authorized request history and usage queries. Missing telemetry does not change the count of configured routes.

## Process modes

`all` serves both the management API and the inference endpoints. `control` serves management only. `gateway` serves inference only and needs the database and the authentication key for authority. Database-encrypted provider credentials also require a master key. See [secret configuration](security.md#secrets). A gateway using `OLP_CONNECTOR_CONFIG_FILE` may omit the master key for mounted default-slot credentials, though enabled named pools require it. `worker` requires Valkey, the authentication key and the master key. It exposes only the private observability listener and runs the [background tasks](../operate/operations.md#replicated-worker-health) also available in `all`, including accounting, media reconciliation, exports and notifications. An installation that serves traffic with `gateway` and `control` needs at least one `worker` replica for accounting, budget reconciliation, retention, media job polling and plugin grant refresh to run. [Gateway readiness](../operate/deployment.md#observability-and-capacity) on the private `GET /health/ready` listener requires an installed runtime generation, fresh key authority and a current readiness snapshot.

`delivery.Delivery` (`internal/usage/delivery`) owns one producer identity, bounded intake, durable registration, writer, loss reporting and accounting readiness. The startup deadline covers the synchronous runtime refresh. Startup registers delivery before spending producers run. Background polling has its own lifetime. Shutdown drains requests and probes while runtime authority remains available, then closes and flushes delivery before stopping consumers. Failed producer drains mark the epoch unclean.

## Runtime publication and authority

The release module advances authority and publication in separate singleton rows, `olp.runtime_authority` and `olp.runtime_publication`. Activation validates and records one immutable numbered runtime release with a SHA-256 digest. Gateways install only complete valid releases with decryptable credentials, and a failed installation keeps the previous release. Polling reads only snapshots newer than the installed sequence, so a rejected generation is retried. Authority, grants, measurements, external credentials, release installation and status reporting run on independent schedules. Activation and promotion publish synchronously in the write transaction. Promotion combines the changes from all sections and compiles once if any section changed serving configuration.

Release and authority polls run every five seconds. A background release install has a separate 30-second deadline. Startup and shutdown keep their own deadlines. Only one install runs at a time. Notifications that arrive while it runs queue one more read of the latest generation. Each failed refresh returns an error. The poller suppresses repeated warnings until the error changes or a refresh succeeds.

The installer verifies the snapshot digest and collects plugin versions from the compiled guardrail index. It reads credential material, external reference metadata and grant seeds in a read-only transaction. It commits before loading plugins or contacting external stores, so a cold plugin can use the same connection pool. An initial reference lookup failure leaves the candidate pending. Publication checks quota synchronization and grant membership before swapping the release. Failed and superseded candidates release their new plugin pins immediately. An installed release retains its pins while an active request still holds it.

Each route pins strict or transformed fidelity. Strict targets require admitted operation contracts and refuse redaction, while transformed routes translate and may redact. New revisions switch fidelity, while retained resources keep creation contracts. See [route fidelity](../use/routing.md#route-fidelity).

A key-only mutation calls `AdvanceKeyAuthority` in the same transaction as the key and its aliases. The singleton stores a suffix covering up to 128 consecutive key changes. A replica that has seen every earlier generation can reuse unrelated immutable records and reload the changed keys, including their overlaps. Call `AdvanceAuthority` for any change with wider effects. It clears the suffix. Cold starts, missing history and changes outside the suffix require a complete refresh. Both paths retain the same repeatable-read transaction and freshness checks.

Publication synchronizes supply caps with a single SQL merge and writes each video route and referenced provider once to `runtime_media_entries`. These projections share the release lifetime. Older releases resolve their route and provider directly from the preserved release JSON. Both paths validate the exact historical target and slot before checking live credentials.

Key and credential authority refreshes independently every five seconds. On the primary, the gateway measures age from the start of the last successful read using monotonic time. With a [regional read replica](../operate/deployment.md#regional-read-replicas), the freshness timestamp is the latest local observation of a primary WAL position the replica has replayed. After 60 seconds it rejects new work with [HTTP 503](security.md#gateway-keys) until a fresh read succeeds. Admitted ordinary streams may finish while realtime rechecks, and revoked or lapsed credential versions remain denied even under historical releases with no attempt spent for skipped slots. Plan skip reasons use `credential_revoked`, `credential_lapsed`, `credential_stale_authority` or `credential_external_secret_unavailable`, with network, session and media-specific equivalents. See [gateway keys](security.md#gateway-keys) for credential storage and principal boundaries.
