# Architecture and gateway execution

This guide maps OLP's feature ownership and explains how a request moves through
the gateway. Production Go code lives under `internal/`, public packages live
under capability-named top-level folders such as `plugin/`, `management/`,
`inference/`, and `guardrails/`, and `cmd/olp` starts the binary. Folders are
named for the bounded context that owns the behavior rather than for a layer.
The console mirrors the same feature boundaries under
`console/src/lib/features/`, and the reads that several console features share
live under `console/src/lib/domain/`. PostgreSQL migrations live under
`internal/platform/database/migrations/`.

| Area | Backend and console owner |
| --- | --- |
| Connections, certification, catalog and grants | `internal/providers/` (with `connection/`, `probe/`, `invoke/`, `catalog/`, and `grants/`), `internal/connectors/` (with `cloud/`, `config/`, and `contracts/`), and console `providers/` |
| Routes, publication, caching and selection | `internal/routes/` (with `preview/` and `catalog/`), `internal/routing/`, `internal/release/`, `internal/cache/` (with `admin/`), and console `routes/` |
| Users, keys, identity and consumer auth | `internal/identity/` (sign-in, sessions, MFA, OIDC, `saml/`, `scim/`, `keys/`, `workload/`, `authority/`, and `consumer/`), `internal/access/authz/` (callers, roles and operations), and console `identity/` and `access/` |
| Management transport, console shell and CLI | `internal/access/` (authentication, route registration, transactions, replay, audit, OpenAPI serving, overview, `httpkit/`, `contract/`, `audit/`, and `console/`), `internal/domain/problem/` (the [problem values](management.md#problem-values) that modules return), `internal/cli/`, and console `overview/` |
| Projects, installation settings and policy | `internal/projects/` (with `settings/` and `budgets/`), `internal/limits/`, and console `access/`, `settings/` and `budgets/` |
| Notifications | `internal/notifications/` and console `notifications/` |
| Admission, execution, media and retained resources | `internal/gateway/` (assembly, execution kernel in `kernel/`, surfaces in `surface/`, plus `batch/`, `code/`, `duplex/`, `events/`, `fault/`, `guardstream/`, `health/`, `ingress/`, `models/`, `probes/`, `prompts/`, `quota/`, `refs/` and `traces/`), `internal/resources/` (with `admin/`, `worker/`, `batches/` and `retrieval/`), `internal/media/` (with `jobs/` and `transport/`), and console `inference/`, `media/`, `resources/` and `health/` |
| Code mode | `internal/code/` (vocabulary, with `adapter/`, `admin/`, `client/`, `cloak/`, `wire/`, the plan profiles and plugins in `plans/`, subscription auth plugins in `auth/`, and `sessions/` with `accounts/`, `allowance/`, `sql/` and `admin/`), plus forwarding and research proxy handling under `internal/gateway/code/` (`research/`), and console `code-mode/` |
| Source, operation, protocol and lifecycle contracts | `internal/domain/` (`oif/`, `ids/`, `problem/`, `ptr/`, `surface/`, `priority/`, `prompts/`, `vendors/`, `attribution/`, `cache/`, `pricing/`, `guardrail/`, `agent/`, `retained/`, `operations/` with `registry/`, and `protocols/` with `gemini/`, `openai/`, `wire/`, `sse/`, `awsframe/` and `jsonshape/`) and `internal/connectors/contracts/` (`interaction/`, `unary/`, `duplex/` and `media/`) |
| Accounting, pricing, billing and exports | `internal/usage/` (event contract, with `completeness/`, `delivery/`, `ingest/`, `param/`, `pricebook/`, `rates/`, `reports/`, `retention/`, `signals/` and `billing/`), `internal/export/` (with `capture/`, `destination/`, `focus/`, `sinks/` and `stream/`), and console `usage/` and `exports/` |
| Plugins and guardrails | `internal/plugins/` (with `index/`), `plugin/`, `internal/guardrails/`, and console `plugins/` and `guardrails/` |
| Agents, MCP registration, tool execution and personal grants | `internal/agents/` (`a2a/`, `investigations/`, `publications/`, `runs/`, `tasks/`), `internal/mcp/` (`accounting/`, `messages/`, `registration/`, `sessions/`, `stdio/`, `tools/`, `upstream/`), `internal/providers/grants/personal/`, and console `agents/` |
| Promotion and process lifetime | `internal/promotion/` kernel, one `internal/promotion/<section>/` package per document section, `internal/promotion/admin/`, `cmd/olp/`, and `internal/platform/database/` |
| Egress, secrets, upstream classification and telemetry | `internal/platform/` (`audit/`, `concurrency/`, `coordination/`, `database/`, `egress/`, `httpwire/`, `metric/`, `panics/`, `secrets/` with `store/`, `signing/`, `staging/`, `telemetry/`, `upstream/` and `worker/`), `internal/observability/`, and console `health/` |

`make check-docs` fails when a directory directly under `internal/` or
`console/src/lib/features/` is missing from this table.

## Area guides

| Guide | Covers |
| --- | --- |
| [Code structure](code-structure.md) | [Structure rules](code-structure.md#structure-rules) |
| [Management features](management.md) | [Adding a management endpoint](management.md#adding-a-management-endpoint) and [contracts and feature ownership](management.md#contracts-and-feature-ownership) |
| [Gateway packages](gateway-packages.md) | The execution kernel, the surfaces and what each gateway package owns |
| [Requests and responses](request-path.md) | [Request path](request-path.md#request-path), [response headers](request-path.md#response-headers) and [diagnostics](request-path.md#diagnostics) |
| [Execution](execution.md) | [Ordinary](execution.md#ordinary-execution), [code-mode](execution.md#code-mode-forwarding-boundary), [media](execution.md#media-and-durable-video-jobs) and [agent](execution.md#agent-execution) execution |
| [Runtime](runtime.md) | [Immutable sources](runtime.md#runtime-and-immutable-sources), [process modes](runtime.md#process-modes) and [publication and authority](runtime.md#runtime-publication-and-authority) |
| [Limits and accounting](accounting.md) | [Limits and budgets](accounting.md#limits-and-budgets), [retained generation accounting](accounting.md#retained-generation-accounting) and [caller-supplied credentials](accounting.md#caller-supplied-provider-credentials) |

## Where new code goes

Start from the owner in the table at the top of this guide. Feature behavior
lives in the feature package with its SQL, validation and audit provenance, and
the console screen for it lives in the matching feature under
`console/src/lib/features/`. When a module separates its management HTTP
handlers from serving code, put those handlers in an `admin/` subpackage (for
example `cache/admin`, `code/admin`, `resources/admin`, `promotion/admin`). A
console read or picker that two or more features need goes in the
[domain layer](../../console/README.md#domain-layer). A new gateway surface is a
package under `internal/gateway/surface/`, work every surface shares belongs in
the kernel, and a gateway handler that can be built from its own collaborators
belongs in its own package under `internal/gateway/`. Process wiring belongs in
`cmd/olp`, where each plane is assembled by one constructor and `Run` owns mode
selection, listeners and shutdown ordering. Each `cmd/olp/management_<area>.go`
registers the management routes of one area, and each
`cmd/olp/workers_<area>.go` returns the background workers of one area, which
`startRecoveryPlane` supervises. A new small package is justified only when it
owns behavior of its own or breaks an import cycle with stable vocabulary, as
`internal/domain/ids` and `internal/identity/authority` do. A wrapper whose only
job is forwarding to another package belongs in that package instead.
