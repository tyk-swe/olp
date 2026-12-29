# Management features

## Contracts and feature ownership

Feature packages own SQL, validation and audit provenance. The access package owns management transactions. Prefer
concrete types and explicit dependencies, and introduce interfaces only at
actual substitution boundaries. Package context supplies names instead of
redundant provider- or protocol-specific aliases. `make api` combines the
[contract fragments](#contract-fragments) into `management/management.json`,
which `management/document.go` embeds. The same command generates Go and
TypeScript types and console authorization requirements. The management
[operation registry](../../management/operations.go) derives client metadata
from the embedded document. The [authorization matrix](../../internal/access/authorization_matrix_test.go)
checks route admission against the contract and policy.

Callers own logical mutation identity. Console drafts retain submitted payload,
ETag and Idempotency-Key through ambiguous retries, retire secrets on
abandonment or resource and principal changes, and fence stale callbacks. A
confirmed write is not repeated because refresh failed. Provider detail state
owns draft reconciliation and semantic commands, while the wizard retains its
onboarding phases. Personal grant state owns enrollment lifetime and
stale-response rejection. API key and publication form modules compile typed
commands. Playground rendering, inspection and submission consume the same
resolved execution plan.

Configuration promotion owns portable intent and destination bindings rather
than feature validation. Direct and promoted provider edits share
credential-boundary, certification-invalidation and staged-inventory operations.
Unchanged slots retain enrollment lifetime, and parent and collection ETags
advance coherently. Each command declares its write plan. The access package coordinates it with other processes, refreshes authorization, then commits the change, replay and audit in one transaction.
Project-policy batches and billing-import writes share their feature-owned
persistence commands with promotion.

Each promotion section parses its part of the generated contract document once
at the request boundary, reads and renders destination state, and contributes a
planner and ordered appliers. Plan, apply and export run the same section code,
and the document digest is computed over the rendered canonical document.
The destination digest also includes the versions of open route drafts that
apply can replace. Before planning, [credential validation](../../internal/promotion/credential.go)
checks each binding against every section that uses it. Unclaimed external
references are rejected. Unused plaintext bindings are skipped during validation
but still contribute to the apply request's replay fingerprint. The
[route comparison](../../internal/promotion/route/state.go) folds provider
names, sorts targets and tags, and compares distinct operations with
`generation` as the implicit default. Keep the upstream model identifier
case-sensitive. The comparison should leave an equivalent draft untouched.

For MCP writes, use the retention checks in
[`mcp/registration`](../../internal/mcp/registration/) in both the
[planner](../../internal/promotion/mcp/plan.go) and the
[applier](../../internal/promotion/mcp/apply.go). Recheck against the destination
definition at apply time. See [configuration promotion](../operate/automation.md#configuration-promotion)
for the bearer and delegation bindings a destination may reuse.

Each applier reports the changes it made to live authority or serving
configuration. Staging a draft or reusing a revision leaves the release
unchanged. After all sections succeed, the release module advances authority
at most once and compiles at most one snapshot, including guardrail
attachments and MCP revisions. Publication, configuration, audit and replay
commit together. A failed install leaves the last successful generation in
service and the gateway retries the desired generation.

`providers.Server` owns provider draft, slot, credential, certification,
activation and provider grant enrollment changes. Management and promotion
use the same `providers.Drafts` service to prepare and write drafts.
The stored configuration document, kind registry and mounted provider loader
live in `internal/providers/connection`. Upstream probes live in
`internal/providers/probe`. Subscription credential import endpoints live in
`internal/providers/codeimport`, and code account authorization lives in
`internal/code/sessions/accounts`. Network steps run outside mutation locks,
with authority and slot identity checked again before commit.

To change which slot gets probed, start with
[selectProbeSlot](../../internal/providers/slot_shared.go).
[Activation](../../internal/providers/activation.go) and
[model discovery](../../internal/providers/model_discovery.go) consider enabled
slots only. When the connection requires a credential, they prefer a slot with
a usable one. Ties favor the default slot, then lower priority numbers and
earlier positions.

`internal/routes` owns inference route drafts and publication.
`internal/routes/catalog` serves catalog views, and `internal/routes/simulate`
owns simulation and fixture checks. `internal/code/admin` owns code-mode route
writes, publication, list and revision endpoints, and client configuration.
`internal/release/admin` serves runtime generation history, and
`internal/release` publishes and installs the serving release.

For code mode, [the setup wizard](../../console/src/lib/features/code-mode/setup/setupWizard.ts)
validates the settings before writing and fills in the account and pool IDs
as they become available. If publication times out, it retries with the
saved route and original request ID. Check both that retry and an edit after
a confirmed rejection when changing [publication recovery](../../console/src/lib/features/code-mode/api.ts).

Published previews, draft previews and fixture comparisons all call `explain`
in `internal/routes/simulate`. It walks the routes with `routing.RouteWalk`
and calls `routing.Select` for each leg. The request keeps its original slug
and resolved attribution. [Each leg](../../internal/routes/simulate/explain_leg.go)
supplies the named route's limits, credential eligibility and a preparation
function. `routing` returns the ordered attempts, costs and reasons for
exclusion. For example, a shared token quota on the selected model can yield
`unbounded_work_budget` before an attempt is assigned. The inspector renders
that refusal alongside the request details. See [ordinary execution](gateway.md#ordinary-execution)
for the corresponding live checks.

The published [simulation request](../../management/openapi/routes.json)
nests the operation name, optional route and request body under `operation`.
A draft already identifies the route, so its `operation` is a string and
`request` is a sibling. Both accept input and output estimates. A fixed
input count replaces only the input estimate. Preserve the native output
bound and candidate count when computing the cost range. See the
[CLI example](../operate/automation.md#published-route-lifecycle).

`internal/retrieval` owns retrieval binding storage, validation and backend
codecs. `internal/retrieval/admin` serves binding and revision endpoints.
`internal/resources/admin` serves retained resource views.
`internal/notifications/admin` owns notification management endpoints.

`internal/agents/publications` keeps two publication commands. `Publish` validates
current references even when the draft digest already exists. Promotion uses
`EnsureRetainedRevision` to reuse retained definitions without revalidating
changed dependencies. Revision retention, labels, final selection, authority and
runtime publication remain in one transaction.

Provider configuration identity and connector projection live in
`connectors/config`. Provider mutations accept a prepared configuration
whose constructor owns normalization, plugin resolution and validation. Stored
management and serving representations retain their original serialization.

MCP follows the same feature ownership. `mcp/registration` owns registration
validation, revisions, executable permissions and publication. Direct writes and
configuration promotion share preparation and persistence operations that return
new values. `mcp/upstream` owns connections and catalog certification, using the
same tool-schema compiler as routing snapshots.

The `mcp` executor owns authorization, guardrails, reservation, dispatch and
settlement through constructor-injected dependencies. JSON, Streamable HTTP
and workflow adapters translate explicit execution outcomes into
their response contracts. `mcp/accounting` owns durable accounting and recovery,
while `mcp/sessions` owns session identity, capacity, expiry and Valkey
persistence. `mcp/messages` supplies bounded JSON-RPC handling with raw request
IDs to consumer, upstream and management adapters. `internal/mcp/mgmt` owns
authorization and administrative dispatch for `POST /api/v1/mcp`.
`internal/mcp/accounting/admin` serves tool-call records and resolution actions.

`internal/grants/personal` owns personal OAuth, Entra exchange, renewal and
delegated signing for MCP and agent calls. Registration validates configuration
using shared types in `internal/domain/agent`. `internal/grants/personal/admin`
owns enrollment and revocation endpoints and receives the registration server
lookup through its constructor in `cmd/olp`.

## Publishing a route

Start at [the editor's save action](../../console/src/lib/features/routes/drafts/routeDraftEditor.svelte.ts).
Creating a route calls `POST /api/v1/routes`. Editing a published route uses
`PUT /api/v1/routes/{route_id}`. Saving an independent draft calls
`POST /api/v1/route-drafts/{draft_id}/activate`. An unchanged draft needs
no replacement body.

[The published write](../../internal/routes/published_write.go) gives the
submitted input to `access.Mutate` for replay. For updates the locked row
supplies the project, existing target identities and routing policy.
[PrepareDraft](../../internal/routes/draft_validation.go) applies defaults,
resolves models and returns the complete content for `StageDraft`. Put a new
draft rule here so the draft API, direct publication and configuration
promotion all use it. If you change a default such as target weight,
check [newTarget](../../console/src/lib/features/routes/drafts/routeTargetModel.ts)
too. The editor sends its initial value explicitly.

[Publication](../../internal/routes/publish.go) rechecks the locked draft
against live capabilities before recording a revision. The caller decides
when to publish the release. Staging a change through configuration promotion
alone must leave the active route untouched.

Run the [draft tests](../../internal/routes/draft_validation_test.go) for
defaults and scope. [TestRouteDirectPublication](../../tests/integration/routes_test.go)
covers the stored revision, replay, stale edits and independent drafts.

## Contract fragments

The management contract is edited in `management/openapi/`, where every file is
a partial OpenAPI document.

| File | Content |
| --- | --- |
| `<tag>.json` | The paths and webhooks of one tag, and the components that only this tag uses, in a file named for the tag in lower case |
| `shared.json` | Components that more than one fragment uses, and the security schemes |
| `document.json` | The `openapi` version, `info` and the operation that serves the contract |

An operation with a tag belongs in the file of its first tag, and a new tag only
needs a new file. A fragment refers to its own component as
`#/components/schemas/Name` and to a shared one as
`./shared.json#/components/schemas/Name`. It cannot refer to another tag's
fragment, so move a component into `shared.json` when a second fragment needs
it. Fragments are canonical two-space JSON.

`make api` refuses a path, webhook, component or `operationId` that is defined
twice. It then runs the [Redocly CLI](https://redocly.com/docs/cli/commands/bundle)
bundler to write `management/management.json`, which lists paths, webhooks and
components in name order. Never edit that file by hand. `make check-contracts`
fails when it differs from what the fragments produce. After a merge conflict in
it, resolve the fragments and run `make api` again.

The [Go schema filter](../../scripts/filter-contract-openapi.mjs) generates
models for the [explicit schema roots](../../internal/access/contract/roots.json)
and their transitive references. Add a root when a Go caller needs a new model,
keep the list sorted, and run `make api`. Test edits alone leave the generated
contract unchanged.

## Write coordination

Pass an `access.WritePlan` after the request in each mutation helper. Use
`access.ProjectRow("providers", id)` for a provider and its slots, models and
credentials. It looks up the project on the pool, takes the planned advisory
locks, locks the provider row and verifies the same owner in the transaction.
Use `access.Row` for other UUID roots, `access.Change` for a logical resource,
`access.Create` for an exact uniqueness key and `access.Named` for a
case-insensitive name. Match the unique index's namespace, including the
owning project where applicable. Combine multiple roots with `And`. Include
collection caps, the last usable owner and permission changes in the plan
when the command checks or updates them.

PostgreSQL holds the advisory locks through commit or rollback. Normal work
shares the installation scope. Setup, key maintenance and configuration
promotion take it exclusively. The command shares the caller's permission
scope, including the creator of a management token. Permission changes take
the affected scope exclusively. Directory reconciliations also coordinate
with callers whose roles they can change. `Authority()` and `Publish()`
reserve the corresponding runtime generations. They are independent.

On writes that support [replay](../../internal/access/replay.go), supply
an `Idempotency-Key` of at most 200 bytes so the actor can retry the same method, path, `If-Match`
value and input for 24 hours. Without a key the server skips replay storage.
[Bulk API key updates](../../internal/identity/keys/admin/bulk.go) require a key.
[Failed batch line retries](../../internal/resources/batches/admin/actions.go)
require a key of 1 to 256 bytes after trimming whitespace and look up the
linked job by parent and key.
For edits checked with [httpkit.Match](../../internal/access/httpkit/httpkit.go),
send the last observed ETag. An empty `If-Match` or `*` skips that check.
[Code plugin permission changes](../../internal/code/runner/admin/builds.go)
reject a missing `If-Match` with HTTP 428 before calling `Match`.

`database.Acquire` sorts scopes and combines duplicates at the stronger mode
before acquiring any of them. Existing rows follow in table and ID order.
Declare all locks up front. Use the same scopes for serving and worker code
that must coordinate with a management change. A lock timeout returns
`503 management_write_busy` with `Retry-After`. Keep the same idempotency key
and payload on retry. The server never reruns an upstream action automatically.

Guardrail activation, attachment edits and stream-window changes use
`publication.FieldError` to map a `publication.Incompatibility` to a field-specific
`422`. Registry validation and snapshot compilation produce this error. Return
database, cancellation and infrastructure errors unchanged so the transaction
rolls back and the management error handler can report the cause.

## Adding a management endpoint

Copy `internal/guardrails/credential/admin/api.go`. It is the reference for every
management endpoint and shows the complete shape in one file. It sits in an
`admin/` subpackage because serving code imports `internal/guardrails/credential`,
and [where new code goes](architecture.md#where-new-code-goes) says when a
feature needs one.

1. Describe the operation in its [contract fragment](#contract-fragments) and
   run `make api`.
   `Route` refuses to start when a registered pattern is missing from the
   contract, and it reads the permission the route needs from there.
2. Register the handler in the feature's `Register(mux)` with
   `server.Route(mux, "METHOD /api/v1/...", handler)`.
3. A read handler queries the pool, checks the caller's scope with
   `p.Project(&projectID, authz.View)` and returns `httpkit.OK`,
   `httpkit.Detail` or a list reply. Use `httpkit.TimeUUIDPage` for lists
   paginated by timestamp and UUID, as `internal/resources/admin/list.go` does.
   Build the next cursor with `httpkit.FormatTimeUUIDCursor`. A list that spans
   projects filters its rows in the query with `p.AllProjects` and
   `p.ProjectIDs()`, as the reference endpoint does, and a list that takes an
   optional `project_id` query parameter resolves it with `p.ProjectFilter`.
4. A write handler decodes and validates the body, builds a [write plan](#write-coordination), then uses the applicable
   helper in `internal/access/mutation.go` below. [`httpkit.DecodeUnique`](../../internal/access/httpkit/httpkit.go)
   reads up to the route's body limit and calls [`json.Unmarshal`](../../internal/platform/httpwire/unique.go).
   It does not check for duplicate JSON keys or reject unknown fields on its own.
5. For `Mutate`, `Remove`, `Transact`, `Prepare` and `Preflight`, provide a `lock` step
   that loads the locked row and authorizes the caller against it,
   or calls `RequireProject` for a create (use `access.Unlocked` when there is
   nothing to load). The `apply` step checks `httpkit.Match`, writes the change,
   and returns the `httpkit.Reply` together with the `access.Event` to audit.
   `lock` only reads and authorizes, so a step that writes, such as consuming a
   recent authentication, belongs in `apply`. `Mutate` and `Preflight` check
   for a stored replay right after `lock`, which is why authorization against
   the current row sits in `lock`.

| Helper | Steps | Behavior |
| --- | --- | --- |
| `access.Mutate` | `lock` and `apply` | Locks and authorizes current state first, replays the stored reply for a matching retry, and otherwise runs `apply`, records the audit row, stores a replay for keyed requests and commits. |
| `access.Remove` | `lock` and `apply` | Runs an idempotent delete, checking the stored replay before `lock` because a completed deletion leaves no row to lock. |
| `access.Transact` | `lock` and `apply` | Runs a change without `Idempotency-Key`, such as an edit guarded only by `If-Match`. |
| `access.Prepare` | `lock` only | Loads the inputs for an upstream call without an idempotency key and releases the locks. Use the same plan and check the version again in `access.Transact` before storing the result. |
| `access.Preflight` | `lock` only | Precedes `access.Mutate` when the change must call an upstream first. Authorizes the caller and serves any stored replay, then releases its locks before the network call. The final mutation reacquires its plan and revalidates the caller and current state, as `internal/providers/credentials.go` does for credential rotation. |
| `access.Run` | single `step` returning `(T, Event, error)` | Commits a step whose result is a value rather than an HTTP reply, such as claiming a grant enrollment or media-job deletion before an upstream call. |
| `access.Serialize` | single `step` taking `pgx.Tx` and returning `(T, bool, error)` | Locks the declared scope for a public flow without automatic audit, committing only when the step returns `true`. Used for unauthenticated or setup-stage serialized flows in `internal/identity/` such as initial setup, sign-in, MFA, OIDC and SAML transitions. |

The mutation helpers own the transaction, the replay record, the audit row and
the commit, so a handler never calls `tx.Commit`. The functions that open the
management transaction and read the replay record are unexported, so only
`internal/access` can call them. `Mutate`, `Remove`, `Transact` and `Run` record
their returned `access.Event` through `access.AuditForProject`. Call
`access.Audit` or `access.AuditForProject` directly only to record an extra
audit row in the same change or inside `access.Serialize`. `Serialize` is the
one helper that hands a step the transaction without checking the caller, so
keep it to the flows the table names.

## Problem values

A refusal the caller can act on is a `*problem.Problem` from
`internal/domain/problem`. It carries a status, a stable code, a detail
sentence and, for a validation failure, the field at fault. Handlers, stores,
workers and validators return it as an ordinary error.

Build one with `problem.Fail`, `problem.Invalid` or `problem.Forbidden`, or
return `problem.NotFound`. Some helpers cover the common cases.
`database.NotFoundOr` turns `pgx.ErrNoRows` into `problem.NotFound`,
the parsers in `internal/domain/ids` reject a malformed identifier, and
`problem.FromContract` reports an obligation that a strict route target cannot
meet.

`internal/access/httpkit` owns the HTTP side. `httpkit.ProblemFor` maps an error
to a problem, including database and routing errors that are not problem values
themselves, and turns an error it does not recognize into a 503.
`httpkit.WriteProblem` writes the result as `application/problem+json`.
