# OpenLLMProxy console

The console is a client-only SvelteKit application. The backend serves its
static `build/` output with `index.html` as the SPA fallback. Start with the
[repository prerequisites and setup](../CONTRIBUTING.md).

## Local development

The [development workflow](../CONTRIBUTING.md#local-development) starts Vite
with `make dev`. It proxies `/api/`, `/v1/`, `/native/`, `/code/`, `/anthropic/`,
`/gemini/`, `/v1beta/`, `/bedrock/`, `/mcp/`, `/a2a/`, and `/scim/` to the Go
backend, preserving the browser origin and cookies. WebSocket proxying is
enabled only for `/code/`. Use the Go listener directly for realtime,
Gemini Live and native duplex connections. The [deployment routing table](../docs/operate/deployment.md#edge-routing)
covers the production prefixes.
Console edits hot reload and backend edits trigger a Go rebuild and restart.
Each checkout keeps its own fixed ports, so the browser origin stays
consistent, and `make dev` fails if one of them is occupied.

For an already running backend, `pnpm --dir console dev` starts Vite alone.
Set `OLP_DEV_API_ORIGIN` to override its default `http://127.0.0.1:8082` target.

## Commands

Run these commands from the repository root after setup.

| Command                    | Purpose                                                                                                                                |
| -------------------------- | -------------------------------------------------------------------------------------------------------------------------------------- |
| `make check-console`       | Generate types and check Prettier formatting, Svelte types (`svelte-check --fail-on-warnings`), and ESLint (`eslint --max-warnings=0`) |
| `make test-unit-console`   | Run Vitest `unit` and `svelte` projects                                                                                                |
| `make test-e2e-browser`    | Run Playwright browser journeys against a built console                                                                                |
| `pnpm --dir console build` | Static assets                                                                                                                          |

Management requests use the generated `openapi-fetch` client and route
authorization metadata. Update the fragments in `management/openapi/` alongside
Go handlers and run `make api`. Never edit `src/lib/management/schema.d.ts`,
`src/lib/management/requirements.ts` or `src/lib/management/enums.ts` by hand.
See [Contributing](../CONTRIBUTING.md) for repository-wide commands.

Do not retype the values of a contract enum. Take the type from the schema, and
when the console needs the values at run time, add an entry to
`scripts/generate-enums.mjs` and import the array from
`#lib/management/enums.js`. Options that carry their own labels or order are
keyed by the schema type, for example `Record<Type, string>`, so the type
checker rejects values the contract does not have.

## API wiring

`apiClient` lives in `#lib/session/client.ts`, which gives the management
transport its session authentication. A slice usually keeps its API-call
functions and the schema-derived types they return in an `api.ts` module, while
pure helpers stay in other modules of the same folder.

Every call is resolved with `unwrap(fetched)`, `unwrapPage(fetched)` or
`ensureOk(fetched)` from `#lib/management/http.js`, and every query key comes
from the slice or the [domain layer](#domain-layer), usually in `api.ts`.
The browser reaches the inference gateway only through `gatewayFetch` in
`#lib/management/gateway.ts`, which omits the session cookie and refuses
redirects. Writes build their `Idempotency-Key` and `If-Match` headers with
`ifMatch`, `mutationHeaders` or `createHeaders` from `#lib/management/http.js`.
Keep direct `fetch` calls and raw concurrency or idempotency headers inside
`#lib/management/`.

A call that needs every item of a collection goes through `collectAll` from
`#lib/management/pagination.js`, for example
`collectAll((query) => apiClient.GET('/api/v1/routes', { params: { query }, signal }))`.
It requests pages at the collection page size and refuses a repeated cursor or
more than 10,000 items. A collection with its own page size or extra query
parameters calls `collectCursorPages` directly.

## Feature ownership

`src/lib/features/` owns product workflows, shared UI lives in
`src/lib/components/`, the application frame lives in `src/lib/shell/` and
pages live in `src/routes/`. Keep route components thin. The application is
client-only, so use the static adapter and avoid server routes, server hooks or
`lib/server/`. See the [architecture map](../docs/develop/architecture.md).

A feature is one management resource family and the pages that read and edit
it, so a feature can own several top-level routes. The folders under
`src/lib/features/` and the routes they render are listed below.

| Feature         | Routes                                                                                                                                                                                 | Owns                                                                                                                                                                                             |
| --------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| `access`        | `/organizations`, `/projects`, `/keys`, `/audit`                                                                                                                                       | Organizations, projects with their members and policies (limit templates, attribution budgets, catalog publication), API keys, attribution, end users, route groups and the audit log.           |
| `agents`        | `/agents` (`/toolsets`, `/definitions`, `/prompts`, `/grants`), `/mcp-servers`, `/activity` (`/runs`, `/tool-calls`, `/tasks`, `/delegations`), `/investigations`, `/budgets/exposure` | Agent publications, grants and delegations, MCP servers, native MCP executable reviews, runs, tasks, tool calls, investigations and pending agent spend.                                         |
| `batches`       | `/batch-jobs`, `/batch-jobs/[jobId]`                                                                                                                                                   | Batch job metadata and inspection.                                                                                                                                                               |
| `budgets`       | `/budgets`, `/budgets/limit`, `/budgets/groups`, `/budgets/increases`                                                                                                                  | The installation budget, budget groups, budget increases, aggregate budgets and the limit fields other features embed.                                                                           |
| `code-mode`     | `/code-mode`, `/code-mode/accounts`, `/code-mode/pools`, `/code-mode/budgets`, `/code-mode/activity`                                                                                   | Code mode accounts, pools, routes, bindings, budgets and diagnostics.                                                                                                                            |
| `exports`       | `/exports`, `/exports/telemetry`, `/exports/capture`, `/exports/signed`                                                                                                                | Capture and telemetry export settings at the root and signed usage exports in `signed/`.                                                                                                         |
| `guardrails`    | `/guardrails`, `/guardrails/checks`, `/guardrails/policies`, `/guardrails/attachments`, `/guardrails/credentials`, `/guardrails/preview`, `/guardrails/try`                            | Guardrail definitions, policies, credentials, attachments, pre-dispatch preview and the Try it evaluator.                                                                                        |
| `health`        | `/health`                                                                                                                                                                              | Readiness, provider health, gateway restarts and runtime generations.                                                                                                                            |
| `identity`      | `/login`, `/setup`, `/invitations/accept`, `/members` (`/people`, `/invitations`, `/sessions`), `/identity` (`/sso`, `/scim`, `/workload`, `/tokens`), `/settings/profile`             | Sign-in, setup, MFA, OIDC, SAML, single sign-on, SCIM, sessions, tokens, workload issuers, users, invitations and the signed-in profile.                                                         |
| `media`         | `/media-jobs`                                                                                                                                                                          | Media job metadata.                                                                                                                                                                              |
| `notifications` | `/notifications`, `/notifications/destinations`, `/notifications/rules`, `/notifications/deliveries`                                                                                   | Notification rules, destinations and deliveries.                                                                                                                                                 |
| `overview`      | `/`                                                                                                                                                                                    | The landing page and its summaries.                                                                                                                                                              |
| `playground`    | `/playground`                                                                                                                                                                          | The playground.                                                                                                                                                                                  |
| `plugins`       | `/plugins`                                                                                                                                                                             | The shared provider browser, plugin installation and WebAssembly management.                                                                                                                     |
| `providers`     | `/providers`, `/models`, `/models/catalog`, `/catalog/public/[projectId]`                                                                                                              | Provider connections, credentials, grants, billing imports, commitments and models, with the model inventory and filters in `provider-models/` and published model catalogs in `model-catalog/`. |
| `resources`     | `/provider-resources`                                                                                                                                                                  | Retained provider resources and retrieval bindings.                                                                                                                                              |
| `routes`        | `/routes`, `/routes/new`, `/routes/[routeId]`                                                                                                                                          | Route creation, publication, draft activation, revision history, routing policy and inspection, with the route cache editor in `cache/`.                                                         |
| `settings`      | `/settings`, `/settings/general`, `/settings/security`, `/settings/retention`, `/settings/routing`, `/settings/configuration`                                                          | Installation settings, default routing and the branding write, with declarative configuration in `configuration/`.                                                                               |
| `usage`         | `/usage`, `/usage/routing`, `/usage/calculator`, `/usage/reconciliation`, `/requests`, `/traces/[traceId]`, `/pricing` (`/sources`, `/discounts`, `/rate-cards`, `/revisions`)         | Usage reports, routing savings, cost calculator, request records in `history/`, trace waterfalls in `traces/`, pricing, rate cards and reconciliation.                                           |

Keep each workflow's components, API calls, validation and tests together.
For example, [Save & publish](src/lib/features/routes/drafts/routeDraftEditor.svelte.ts)
passes the [validated request](src/lib/features/routes/drafts/routeDraftInput.ts)
to the [route API](src/lib/features/routes/api.ts). Creation needs the provider
and upstream model from inventory. An edit keeps the saved model IDs so a
failed inventory query does not erase targets. The [setup journey](tests/e2e/setup.ts)
exercises creation and the
[editor tests](src/lib/features/routes/drafts/routeDraftEditor.svelte.test.ts)
cover loading and activating a saved draft with unavailable inventory.
Follow [route publication](../docs/develop/management.md#publishing-a-route) for
the server side.

The playground and calculator share the routing simulation request in
`domain/routes/simulation.ts`.

The [Overview page](src/lib/features/overview/Overview.svelte) reads gateway
counts from `GET /api/v1/overview`. Recent requests and traffic use separate
queries with their own access checks. Traffic uses the Usage summary and time
series for the same interval. Keep that interval when linking into Usage, and
use the request ID when linking to a timeline. The setup checklist uses the
same gateway counts and the member's permitted actions.

Two pages sit under another feature's route section. `agents` renders
`/budgets/exposure`, because the page lists agent exposure, and `identity`
renders `/settings/profile`, because the page edits the signed-in user. The
root layouts also mount the MFA confirmation host and read the setup status
from `identity`.

New code goes in the feature that owns the resource it reads or writes. A new
resource in an existing family gets its own subfolder in that feature, and a
new feature folder is for a resource family that no feature owns yet. A
component with one consumer lives next to that consumer, even when its name
suggests another feature. A read or a picker that two or more features need goes
into the [domain layer](#domain-layer). Other code that two features need stays
in the feature that owns its resource. A pure helper that belongs to no resource, such as `shortDigest` in
`src/lib/format.ts`, goes into a shared layer. The shell reads branding itself
because a shared layer cannot import a feature, which is why `settings` owns
only the branding write.

## Boundaries

Follow these structural conventions across `console/src`. ESLint covers standard
JavaScript, TypeScript, and Svelte checks (`svelte/prefer-const` and
`svelte/no-navigation-without-resolve` with `ignoreLinks: true`), plus custom
error-level rules in `eslint.config.mjs`:

- Across Svelte files (`src/**/*.svelte`, `tests/**/*.svelte`), `console-ux`
  enforces `console-ux/no-bare-empty-state` (require `emptyText` on `QueryTable`
  and body copy on `EmptyState`), `console-ux/no-raw-loading-text` (use
  `<Skeleton label="..." />` instead of raw `Loading…` text), and
  `console-ux/require-button-busy` (pass `busy` or `aria-busy` on non-cancel
  `Button` elements disabled on a busy flag), and
  `console-ux/require-repeated-button-context` (pass `srContext`, `aria-label`,
  `aria-labelledby`, or an `.sr-only` child on generic action `Button` elements
  inside `{#each}` blocks or `QueryTable` row snippets).
  `console-ux/no-generic-aria-label` requires a semantic role on labelled generic elements.
  `console-ux/no-bare-numeric-status-badge` requires descriptive text or a screen reader label on colored numeric badges.
  `console-ux/no-dangling-aria-controls` requires `aria-controls` to be conditionally guarded when its target renders inside a Svelte `{#if}` block.
  The `console-ux/require-unmount-focus-handoff` rule requires destructive row-removal buttons inside `{#each}` loops to wire `#lib/a11y/focusHandoff` so keyboard focus does not drop to `document.body` when the button unmounts.
  The `console-ux/require-form-field-required` rule requires `<FormField>` to set `required` whenever a nested control sets `required` so the visual required marker renders and forwards `required` via `controlAttributes`.
  The `console-ux/no-backend-jargon` rule checks Svelte template copy against
  `BANNED_JARGON_PATTERNS` in [the UX rules](scripts/eslint-ux-rules.mjs).
  Use [the shared glossary](src/lib/copy/glossary.ts) for section text, field
  labels, secret hints and error class labels.
  The `console-ux/require-filtered-table-status` rule requires `<QueryTable>` paired with a filter form to pass `filtering` or `resultStatus` so filter changes announce live status updates.
  The `console-ux/no-direct-clipboard-write` rule disallows direct `navigator.clipboard.writeText` calls outside `CopyButton.svelte` so clipboard confirmations use a persistent `role="status"` live region.
- Across feature and domain Svelte files (`src/lib/features/**/*.svelte` and
  `src/lib/domain/**/*.svelte`), `primitives` enforces `primitives/no-raw-table`
  (`QueryTable`), `primitives/no-raw-badge` (`StatusBadge`),
  `primitives/no-raw-text-button` (`Button`), `primitives/no-raw-textarea`
  (`TextareaField`), `primitives/no-raw-select` (`SelectField`),
  `primitives/no-raw-switch` (`Switch`), `primitives/no-raw-field-error`
  (`FieldError` or `FormField`), `primitives/no-raw-input` (`InputField`), and
  `primitives/no-raw-inline-problem`
  (`FormErrorSummary`, `QueryError`, or `InlineQueryError`), while `console-ux`
  enforces `console-ux/require-form-dialog` (forms in dialogs must use
  `FormDialog` so busy and dirty state guard dismissal) and
  `console-ux/no-noninteractive-title` (disallows HTML `title` attributes on
  non-interactive HTML elements so details use `InfoPopover` or `TruncatedValue`
  and stay accessible to keyboard, screen reader, and touch users).

- The shared layers (`src/lib/*.ts`, `a11y/`, `management/`, `session/`,
  `editing/`, `listing/`, `components/`, `copy/`, `domain/`, `navigation/` and
  `shell/`) never import from `src/lib/features/`. "Feature ownership" above
  says where code that two features need goes.
- Nothing under `src/lib` imports from `src/routes`.
- Only a test file imports a `*.test.ts` file, a `test/` folder, `#test/*`, or
  `console/tests/`.
- Avoid non-CSS local side-effect imports because `package.json` marks only
  `**/*.css` as having side effects, so the build drops bare JS or TS imports.
- Programmatic navigation in Svelte files must use `$app/paths` `resolve`.
- The `Idempotency-Key` and `If-Match` header names live in
  `src/lib/management/`.
- Keep `.svelte` components free of `try` blocks and `throw` statements. See
  "Writes" below.
- Use `usePrincipalLifetime` from `#lib/editing/mutationIntent.svelte.js`
  instead of subscribing to `authLifecycle.onPrincipalChange` directly.
- Compose `#lib/components/Dialog.svelte` instead of raw `<dialog>` elements.
- Import feature modules directly instead of adding `index.ts` barrels.
- Use `eventually` from `#test/eventually.js` in unit tests instead of
  `vi.waitFor` or `vi.waitUntil` to avoid 50 ms polling overhead.
- Declare bindings that are never reassigned with `const` (in `.svelte` files,
  `$props()` and `$derived()` may stay `let`).

### Shared layers

The shared layers are the folders under `src/lib` outside `features/`.

- `src/lib/*.ts` holds pure helpers such as formatting and static data such as
  the request templates.
- `a11y/` (`focusHandoff.ts`, including the `handoffFocusOnUnmount` Svelte
  action) holds accessibility helpers for restoring focus when controls or list
  items unmount.
- `management/` is the management API transport, its generated schema and its
  query and header helpers.
- `session/` is the signed-in principal, its permissions and the authenticated
  `apiClient`.
- `editing/` is the write and concurrent-edit machinery.
- `listing/` is the list filter and page state.
- `components/` is the generic UI that knows nothing about the application
  frame.
- `copy/` (`src/lib/copy/`) holds the canonical UI glossary (section labels,
  field copy, secret hints) and banned-term doc-sync guardrails.
- `domain/` holds the reads and pickers that features share, one folder per
  entity. See "Domain layer" below.
- `navigation/` (`entityLinks.ts`) maps entity kinds and audit resource types to
  permission-checked console links.
- `shell/` is the application frame, which is the sidebar, navigation and
  section layout.

Features and routes import any of them.

## Domain layer

`src/lib/domain/<entity>/` holds what two or more features need to read one
kind of resource. `domain/projects/` covers projects, project members and the
signed-in user's project memberships, and it is the example to copy.

Keep the read calls, schema-derived types, query keys and `queryOptions`
factories in the entity's [`api.ts`](src/lib/domain/projects/api.ts).
Put pickers and selection helpers beside it. For example, the
[provider API](src/lib/domain/providers/api.ts) uses separate query keys for
a page of enabled models and the models already selected in the route
editor. This keeps selected targets visible across searches and page changes.

Writes stay in the feature that owns the resource, and so does a read that only
that feature runs. A feature imports domain files directly, so a domain folder
has no `index.ts`. Cross-feature imports also name the owning module directly, so
feature folders have no `index.ts` barrel.

A factory decides the key, the call and the cache policy together, so two
screens cannot disagree about how fresh the same data is. Pass it to
`createQuery`, and spread it only to add what belongs to one screen, such as
`enabled` or `select`. A screen never overrides `staleTime`, `gcTime` or
`retry`. The one exception is a `fetchQuery` that decides what a write does and
so has to see what the server holds now, such as the live grant check in the
provider wizard, which passes `staleTime: 0`.

`projectQueries.memberships` is never served from cache, because memberships
decide what the signed-in user is offered. That makes a refresh happen often,
so a page that holds unsaved input under that query treats only
`isLoadingError` as a failed page and keeps the input when a later refresh
fails.

## Writes

A component runs every write through `useAction` or `useMutation` from
`src/lib/editing/action.svelte.ts` and never keeps its own busy flag, error
string or `try` block. Both give the component `busy`, `error` and
`fieldErrors` to render, plus `key` naming the write in flight (`''` when idle)
and `conflict` for a stale `If-Match`. They ignore a second submit while one is
running and drop a response that arrives after the signed-in user changed.

`useAction` runs `run(send, accept?, feedback?)` and returns `true` when the
write succeeded and still belongs to the mounted principal. `send` makes the one
API call, and `accept` does everything that follows a success, such as updating
the query cache, showing a toast and navigating. `feedback` supplies an
optional `key`, a `fallback` message, a `failure(cause, stage)` mapper for
`'send'` or `'accept'` failures, and the `serverFields` described under
[Edit forms](#edit-forms). Only a send-stage ETag mismatch sets
`conflict` and invokes the optional refresh callback. `useMutation` adds an
`Idempotency-Key` through `submit(input, send, accept?, feedback?)`, giving
`send` a request ID that stays the same when the user retries the same input so
a retry cannot create a second resource. When the submitted payload includes
generated values such as timestamps that must also stay fixed across retries of
the same logical form input, `submitBuilt(input, build, send, accept?, feedback?)`
runs `build` once per logical input and reuses both the built payload and the
request ID on retry until the input changes or the write commits.

An action is principal-scoped by default, so a principal change or unmount
retires it. Lifecycle-authorized sign-in and sign-out pass `'authentication'`
to stay alive through their own transition, ending only at unmount.
`dismiss()` clears the reported errors, and `reset()` also clears the conflict.
A mutation's `reset()` drops the saved retry intent as well, so use `dismiss()`
when the user may still retry the same input. Reads that can fail return the
problem as a value through `captureResult` or `readResult` in
`src/lib/editing/result.ts` rather than throwing through the component. Other
logic that can fail, such as parsing what the user typed, belongs in a `.ts`
module that returns the problem as a value, like `src/lib/editing/json.ts`.

### Edit forms

`src/lib/features/exports/signed/SinkEditor.svelte` and its `sinkDraft.ts` are
the example to copy for a form that creates and updates. Wrap all editable
controls in `<fieldset disabled={action.busy}>` so the draft stays in sync with
the submitted values during a save. Keep the error summary and form actions
outside the fieldset. Preserve the draft on failure and reset it only after
the server accepts the write.

A form keeps what the user typed in one draft object. Its validator is a plain
function in a `.ts` module that returns a `Validation` from
`src/lib/editing/validation.ts`, which is either `{ ok: true, value }` with the
request body or `{ ok: false, fieldErrors }` keyed by the form's own field
names. `validated(fieldErrors, value)` builds one and calls `value` only when no
field has an error. `formProblem(message)` builds a refusal that belongs to no
single field.

The component names those fields in `useMutation<SinkField>()`, passes the
result to `action.check`, and writes `value` only when `check` returns `true`.
To report a refused request on the same inputs, pass `serverFields` in
`feedback`, a map from the API's field names to the form's. `action.error` is
the message for the whole form. It holds the `formProblem` message after a
failed check, and it is empty when every field the server named is in the map.
It is read only, so a component reports a refusal of its own through
`action.check(formProblem(message))`.

`FormField.svelte` renders a labelled control with its error and hands the
control the `id`, `required`, and ARIA attributes to spread. It supports
`required` (to render the visual required marker and forward `required` via
`controlAttributes`), `hasControl={false}` (for non-control labels rendered as a
span), `unit` and `unitLabel` (for an accessible unit suffix wired into
`aria-describedby`), and `externalErrorId` (to link an externally rendered error
via `aria-invalid` and `aria-describedby`). `FormRequiredLegend.svelte` renders
the standard required-fields legend explaining the `*` marker. `InputField.svelte`,
`SelectField.svelte`, `TextareaField.svelte`, `CheckField.svelte`,
`Switch.svelte`, `DateTimeField.svelte`, `FieldError.svelte` and
`FormErrorSummary.svelte` wrap the common input, select, textarea, checkbox,
toggle switch, local-time timestamp, standalone field-error and form-error
patterns used by `SinkEditor.svelte` and other editors. `SelectField` takes its
choices as `options`, either a list of `{ value, label }` or a record from value
to label, and `placeholder` adds an empty first choice. `DateTimeField` wraps
`InputField` for `datetime-local` values and appends a `Local time (<TZ>)` hint
derived from the browser time zone. `FieldError` renders a standalone
`role="alert"` validation message when a control sits outside `FormField`.
`EntityPicker` provides a searchable, lazy-loading single- or multi-select
combobox that defers fetching options until activated and supports an optional
custom-entry fallback. `FormActions.svelte` renders the submit and cancel
buttons at the end of a form, with `busyLabel` while the write runs and `sticky`
for a long editor. Required fields and whole-number inputs use `required` and
`wholeNumber` from `src/lib/editing/validation.ts`. Set `novalidate` on
the form so the browser does not report a second set of errors, render form-level
errors with `FormErrorSummary.svelte` (which provides `tabindex="-1"` and
`data-error-summary`), and call `focusFormError(form)` after a failed check or
write. `hasChanges(saved, draft)` tells the unsaved changes
guard whether the draft differs from the saved record. A half typed
`datetime-local` input reads as blank, so a form where blank has a meaning passes
`holdsIncompleteDateTime(form)` from `src/lib/editing/dateInput.ts` to its
validator.

## Page building blocks

Pages are built from the shared components in `src/lib/components/` rather than
hand-rolled markup. A standalone page starts with `PageHeader`, whose `back` link
names the page it returns to. A page with several views is a route folder whose
`+layout.svelte` renders `SectionLayout`, which reads the title and tabs from
`src/lib/shell/navigationTree.ts`, so each tab is its own URL.
A query-backed region goes through `QueryView`, which renders a
`Skeleton` while loading, `QueryError` (a danger `Callout` with the failure
message and a retry button), an optional empty state, or its children. A refetch
keeps the current content on screen and a `ScrollTable` marks itself busy. A
list with one row per item of one query is a `QueryTable`, which takes the
column labels, the empty state, optional cursor `pages` and a `row` snippet that
renders the cells. Every button is a `Button` with a `variant`; `srContext` appends visually hidden
assistive context after the visible label, and `busy` sets `aria-busy` and
`aria-disabled="true"` while intercepting click and Enter or Space keydown
activation without dropping focus. Lists open create and edit forms in a
`FormDialog` (typically with `placement="side"`), which wraps `Dialog` and lets
nested editors register their dirty and busy state through
`registerFormDialogGuard` so unsaved changes and in-flight writes block
dismissal. `FilterStatus` renders a debounced screen-reader `role="status"` live
region announcing filtered result counts, and `StatusAnnouncer` renders a
pre-mounted `sr-only` `role="status"` live region (`aria-atomic="true"`) with
repeat-message support for async action outcomes. `LiveRefreshControl` renders polling
pause/resume toggles, interval and last-checked status, and a manual refresh
button. `InfoPopover` renders a keyboard-, click-, and hover-accessible popover
for contextual details, and `TruncatedValue` wraps truncated or line-clamped
values in an `InfoPopover` showing the full text with an optional `CopyButton`.
`CodeBlock` renders a labelled, keyboard-focusable scrollable code region with an
optional `maxHeight`, and `WaterfallTimeline`
(`components/waterfall/WaterfallTimeline.svelte`) renders collapsible correlated
request and OpenTelemetry span timelines with a duration ruler. `EntityLink` renders
permission-checked links resolved through `navigation/entityLinks.ts` with an
optional inline `CopyButton`, and `EntityName` pairs with
`domain/entityLookup.svelte.ts` to resolve entity IDs to display names with a
monospace ID fallback. Errors use `Callout` and empty regions use `EmptyState`.
Rarely used fields go in `Advanced`, copy buttons are `CopyButton`, and a switch
between a few views of the same data is a `SegmentedRadioGroup`. A state from
the API is shown through `stateTitle` from `format.ts`. A long editor keeps its
actions in `.form-actions.is-sticky`. Destructive or hard-to-undo actions await
`confirmAction` from `confirm.ts` or use `ConfirmAction`, which opens the same
dialog, and successful saves call `notify` from `toasts.svelte.ts` instead of
leaving a notice on the page. Add a new navigation item to
`src/lib/shell/navigationTree.ts` so it appears in the sidebar, breadcrumbs and
command palette.

## Design system

The console is black and white, with a light and a dark theme. Each color is
declared once in `src/styles/tokens.css` with `light-dark()`. The console follows
the operating system until the visitor picks Light or Dark in the theme toggle,
which stores the choice as `olp-theme` in `localStorage`. An inline script in
`src/app.html` applies the stored choice before the first paint. Never set
`color-scheme` on a subtree, and use semantic tokens instead of raw colors.

Color carries meaning only. Green means success, amber means warning and red
means danger. An installation's brand color sets the `--brand-*` properties at
runtime, and only the primary button, focus ring and chart tokens read them.
Links, navigation and selection stay monochrome. Text must meet WCAG AA contrast
on every surface. Go unit tests in `internal/projects/settings/accent_test.go` check the
accepted brand colors and their derived shades against the reference surfaces in
`src/styles/tokens.css`, while no browser suite enforces contrast for other style
changes, so verify contrast whenever you edit palette tokens or component colors.

The files in `src/styles/` hold the global classes for buttons, fields, cards,
badges and tables. Extend them instead of restyling them in a component, whose
own styles should only handle layout. `.stack` spaces its children in a column
and `.self-start` keeps a grid child at its own width, so a component needs no
`<style>` block for those. Buttons and fields use the same corner
radius. Badges and navigation items use the smaller item radius. Tabs mark the
active page with an underline. Reserve shadows for overlays. Use tabular numbers
for metrics and table cells, sentence case for labels and the mono font for code
and identifiers.

Motion is short and only changes `transform` and `opacity`, using `--ease-out`
and the `--duration-*` tokens. Hover colors change instantly, page changes
cross-fade through `src/lib/shell/pageTransition.ts`, and the command palette
does not animate. Everything stays still under `prefers-reduced-motion`.

## Testing

See the [testing guide](../tests/README.md) for the console `unit` and `svelte`
Vitest projects, Playwright browser journeys, and focused runs. Both Vitest
projects use `America/New_York` so local-time inputs exercise a non-UTC zone
with daylight saving transitions. Shared Vitest
helpers in `tests/unit/support/` are imported through the `#test/*` alias.

Component tests answer API calls with `serve(routes({ ... }), ops)` from
`src/lib/session/test/transport.ts`. Each key is `'METHOD /path'` or just
`'/path'`, a `*` matches one path segment, and each value is a JSON body, a
`Response`, or a function of the request and the matched segments. An unmatched
GET answers an empty list and any other unmatched request fails with a 501, so a
test only lists the calls it cares about. `problem(status, title)` builds an
error reply and `managerMembership` grants the project manager role. Entity
literals come from the builders in the `test/fixtures.ts` next to the feature,
domain or session module that owns the entity.
