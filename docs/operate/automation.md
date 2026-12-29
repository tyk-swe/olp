# Management automation

The `olp` binary contains both the server and its management clients. Client
commands administer an installation through the public management API with a
scoped management token. They do not load the server's database URLs, bootstrap
token or encryption keys.

`make api` bundles the management contract into `management/management.json`.
The binary embeds that document and derives CLI commands and management MCP
tool schemas from it. Read the running server's contract at
`GET /api/v1/openapi.json`.

## Connect the CLI

As an owner, open **Identity**, select **Management tokens** and choose
**New token**. Grant only the [scopes and projects](../use/access.md#management-tokens-and-provisioning)
the automation needs. The commands below use `read`. Mount the one-time
secret in a private file and point the CLI at the management origin.

```sh
export OLP_MANAGEMENT_URL=https://olp.example.com
export OLP_MANAGEMENT_TOKEN_FILE=/run/secrets/olp-management-token
olp keys list
olp providers list
olp routes list
```

Use an HTTP or HTTPS origin without `/api/v1`. Use HTTPS for production.
The client refuses redirects. The `--url` flag overrides `OLP_MANAGEMENT_URL`.
Token sources in descending priority are `--token`, `OLP_MANAGEMENT_TOKEN_FILE`
and `OLP_MANAGEMENT_TOKEN`. Prefer a mounted file to keep tokens out of shell
history and process arguments. The CLI reads it when creating the client
and reuses the token across pages.

### Generated commands

Use `olp api help` to see which operations the installed binary exposes.
The [management contract](../../management/management.json) defines
each command's group, operation ID, path, parameters and required scopes.
For example, `olp providers help` lists provider commands. `keys` is short for
`api-keys`. The `olp config` commands run the saved-plan promotion workflow.
Use `olp configuration` or `olp api` to call its underlying HTTP operations.

`olp GROUP help` lists commands, operation IDs, methods and paths in that
group. `olp api help` lists all machine-admitted operations with JSON or empty
success responses. Uploads, downloads, live SSE and XML use their native
console or HTTP transports. Use an operation ID to avoid ambiguity in nested
resource names:

```sh
olp keys get KEY_ID
olp keys update KEY_ID --body-file key.json --if-match OBSERVED_ETAG
olp providers activate PROVIDER_ID --if-match OBSERVED_ETAG \
  --idempotency-key DEPLOYMENT_KEY
olp api put_credential_slot PROVIDER_ID SLOT_ID \
  --body-file slot.json --if-match OBSERVED_ETAG \
  --idempotency-key SLOT_EDIT_KEY
olp api simulate_routing --body-file request.json
```

Path values are positional in contract order, or passed with `--path NAME=VALUE`.
Use `--query NAME=VALUE` once per scalar string, integer, number or boolean.
Repeat the flag for each entry in an array. For example, `olp api list_requests
--query attribution=team=search --query attribution=env=prod --query feedback_min=0.5`
filters requests by two labels and a minimum feedback score. The Go client accepts
`[]string` for repeated filters and omits optional nulls while preserving zero and false. Supply a JSON
body of up to 4 MiB with `--body-file FILE`, `--body-file -` for standard
input, or `--body JSON`. The server's default request body limit is 1 MiB.
Individual operations can set a different limit. Output goes to stdout or `--output FILE`.
Output files are replaced atomically with owner-only permissions. The server
validates schemas and project access just as it does for the console.

Reads print an `ETag:` line to stderr when the API supplies one. Atomic child
mutations also print `OLP-Previous-Parent-ETag:` and `OLP-Parent-ETag:` lines
to stderr, while MCP returns `previous_parent_etag` and `parent_etag` from the
declared response contract. For conditional writes, pass the observed ETag
with `--if-match` to detect stale edits. The CLI never fetches a new ETag to
force a stale write through.

For writes that use the standard replay mechanism, supply `--idempotency-key` (up to 200 bytes)
on the first write. Without it the server stores no replay. The
`bulk_api_keys` command requires this key and rejects omission before dispatch.
After an uncertain response, retry as the same actor with the same key, path,
payload and `--if-match` value within 24 hours. Use a new key for a new write.
The CLI has no mutation retry loop.

Failed batch lines use a separate retry mechanism. The
`retry_batch_job_failed_lines` command requires `--idempotency-key` (1 to 256
bytes after trimming whitespace). Reusing a key for the same parent batch
returns the linked retry job. Evaluation writes ignore idempotency keys, so
check whether a dataset, item or run was created before repeating a request.

Key creation and rotation return their one-time secret, matching the API.
Keep that output out of CI logs, or use `--output` and store the file securely.
Error messages exclude server-controlled request details.

### Follow list pages

```sh
olp providers list --query search=staging --query limit=25 --all-pages=true
olp keys list --all-pages=true --output keys.json
```

GET operations with a `cursor` query parameter accept `--all-pages` or
`--all-pages=true`. The CLI keeps the filters and page size on every request.
Use `--query cursor=CURSOR` to start from a specific page. The result combines
all `items` in API order, omits `next_cursor`, and keeps every other top-level
field from the first page requested, even if later pages report different
values. Data can change during the walk. Without the option, the command
returns one page. The `list_eval_dataset_items` operation accepts `cursor` and
`limit` but ignores both. It returns at most the first 500 items in creation
order, even with `--all-pages`.

The walk is limited to 100 pages and 16 MiB of JSON response bodies in total.
If a page fails, a cursor repeats, or fetching the full result would exceed
either limit, the command exits nonzero without writing to stdout or replacing
an existing output file.

### Structured errors

Set `OLP_CLI_ERROR_FORMAT=json` for generated management commands to write one
JSON object followed by a newline to stderr on failure. The exit status is
still 1. For example, a stale ETag produces:

```json
{"kind":"api","status":412,"code":"etag_mismatch"}
```

| Kind | Meaning |
| --- | --- |
| `invalid_input` | The command, arguments or request body failed local validation. |
| `local` | The CLI could not use its configuration, token, input file or output destination. |
| `transport` | The CLI did not receive an HTTP response. |
| `api` | The API returned a non-success HTTP status. |
| `invalid_response` | A successful HTTP response could not be read or decoded, or the pagination walk hit a repeated cursor or a limit. |

Only `api` errors include `status`. They include `code` only when the problem
type is a recognized `https://openllmproxy.dev/problems/` URI. The supported
codes are `already_exists`, `authentication_required`, `etag_mismatch`,
`idempotency_conflict`, `idempotency_key_required`, `invalid_identifier`,
`invalid_json`, `not_found`, `permission_denied`, `precondition_required`,
`service_unavailable`, `unsupported_media_type` and `validation_failed`.
The JSON never includes server descriptions, credentials, or request values.

A `transport` error does not say whether a write committed. The CLI does not
resend a write after losing its response. A contended management write can
return HTTP 503 with `Retry-After`. The structured error format reports
the status and may omit the specific server code. If your script retries a
write, reuse the original idempotency key, payload and preconditions.

This setting does not change help, successful stdout or success ETags. It does
not apply to server commands, `olp config` promotion workflows, `olp client-env`,
`olp code-setup`, or `olp guardrails run-fixtures`.

### Published route lifecycle

`routes create` and `routes update` publish a validated route revision
atomically. Use `routes create-draft` and `routes update-draft` for editable
console drafts. Published updates retain the current routing policy and
preserve independent drafts. Pass the published ETag with `--if-match` to
detect concurrent edits and use `--idempotency-key` to enable replay.

To publish 1 to 100 routes in one transaction and a single runtime generation,
use `olp routes create-routes-batch` (or `olp api create_routes_batch`) with
`--idempotency-key` and a JSON body defining `routes` and optional
`conflict_policy` (`fail` or `skip_existing`):

```sh
olp routes create-routes-batch --body-file routes-batch.json \
  --idempotency-key BATCH_ROUTES_KEY
olp api create_routes_batch --body-file routes-batch.json \
  --idempotency-key BATCH_ROUTES_KEY
```

`olp routes list` supports server-side SQL filtering by slug substring (`q`),
lifecycle status (`status`), and project scope (`project_id`, either a project
UUID or `installation`), and can walk every page with `--all-pages=true`:

```sh
olp routes list --query q=assistant --query status=active \
  --query project_id=installation --all-pages=true
```

To inspect the published route from [Getting Started](../getting-started.md)
without sending a provider request, save this example as `preview.json`.
The published endpoint nests the route or native request under `operation`.

```json
{
  "operation": {
    "operation": "generation",
    "request": {
      "model": "assistant",
      "input": "Hello",
      "store": false,
      "max_output_tokens": 64
    }
  },
  "surface": "openai",
  "mode": "unary",
  "dialect": "openai-responses",
  "seed": "example"
}
```

```sh
olp api simulate_routing --body-file preview.json |
  jq '.[] | {attempt, eligible, reason, requested_output_tokens, preview}'
```

For the quickstart route, expect an eligible attempt with
`requested_output_tokens` set to 64. A numbered attempt identifies a
planned dispatch. A shadow target can be eligible without a number. See [routing previews](../use/routing.md#explain-and-observe)
for the effect of selectors, fallbacks and token estimates.

Compare `preview.published_sequence` with `preview.local_installed_sequence`.
The second value can be null and describes only the responding process.
Even when both match, `live_eligibility_checked` is false. Check the serving
gateway's [installed generation and authority age](operations.md#metric-aggregation-and-incidents)
before diagnosing a difference between a preview and a live request.

### Provider and credential-slot lifecycle

`olp api delete_provider PROVIDER_ID --if-match ETAG --idempotency-key PROVIDER_DELETE_KEY`
removes an unused draft or disabled provider. Use `disable_provider` for an
active provider and remove it from active routes and unpublished route drafts.
Retained dependencies can still cause `409 provider_in_use`. Successful
deletion removes the provider's owned sealed
credentials, advances authority and records one audit event, and an explicit
idempotency key replays its completed result.

`get_credential_slot` returns one draft slot and its individual ETag. Use that
observed value with `put_credential_slot` or `delete_credential_slot` to edit a
slot independently. Pool edits can continue using the collection ETag from
`credential_slots`. A stale individual or collection ETag refuses mutation.
The default slot is required. Removing another draft slot preserves immutable
credential versions and the slots pinned in published revisions, and activating
the changed provider draft publishes its new pool.

Slot PUT and DELETE responses include `OLP-Previous-Parent-ETag` and
`OLP-Parent-ETag`, reporting the exact provider transition committed by that
request. Idempotent replay preserves those original values. Clients coordinating
parent and child resources can follow a contiguous chain of their own writes,
while a missing transition remains a conflict and never authorizes adopting an
unrelated edit.

### Usage export

Grant the management token `usage` and set the UTC interval you want to inspect.

```sh
olp usage summary --query start=2026-10-01T00:00:00Z \
  --query end=2026-10-09T00:00:00Z
olp usage breakdown --query start=2026-10-01T00:00:00Z \
  --query end=2026-10-09T00:00:00Z --format csv --output usage.csv
```

CSV columns are sorted, and nested objects remain JSON in cells. Cells that
spreadsheets could interpret as formulas get an apostrophe prefix. JSON output
preserves the API's coverage and completeness metadata.

### Batch jobs management

Use a [management token](../use/access.md#management-tokens-and-provisioning)
or a Console session. The table lists the required scope. The caller also
needs view authority on the job's project for `read` operations and change
authority for `configure` operations. Browser sessions must send
`X-CSRF-Token` on POST requests. Use the management job's UUID from `items[].id`
for `{job_id}`. The provider's `upstream_id` is a separate identifier.

| Method and path | Scope | Result |
| --- | --- | --- |
| `GET /api/v1/batch-jobs` | `read` | List jobs. Filter with `api_key_id`, `provider_id`, `route` or `state`. Pass `limit` and follow `next_cursor` with `cursor`. |
| `GET /api/v1/batch-jobs/{job_id}` | `read` | Read provider and settlement states, counts, file IDs, `guardrail_summary`, `parent_job_id` and `retry_job_ids`. |
| `POST /api/v1/batch-jobs/{job_id}/refresh` | `configure` | Poll the provider and return the updated job. An unsupported adapter returns 409 `batch_adapter_unsupported`. |
| `POST /api/v1/batch-jobs/{job_id}/cancel` | `configure` | Request cancellation when `cancellable` is true. A terminal or cancelling job returns 409 `batch_not_cancellable`. |
| `GET /api/v1/batch-jobs/{job_id}/preview` | `read` | Preview the required `stream=output` or `stream=error`. The optional `limit` accepts 1–100 lines and defaults to 20. |
| `GET /api/v1/batch-jobs/{job_id}/content` | `configure` | Download the requested `stream=output` or `stream=error` as JSONL. The gateway audits the download. |
| `POST /api/v1/batch-jobs/{job_id}/retry` | `configure` | Submit failed lines with a required `Idempotency-Key`. Returns 201 for a new child or 200 on replay. |

Check `truncated` before drawing conclusions from a preview. The preview
stops at the line limit or 1 MiB of nonblank records and shortens excerpts
to 280 bytes plus an ellipsis. A missing file returns 409
`batch_stream_unavailable`. Active [output guardrails](../use/guardrails.md#batch-files)
apply to output previews and downloads. The error stream can contain
unfiltered provider diagnostics. Treat it as sensitive.

#### Retry failed lines

1. Check `retryable`. Only terminal or settled, non-strict jobs using the OpenAI, Together or Mistral adapter with both input and error files qualify.
2. Send `POST /api/v1/batch-jobs/{job_id}/retry` with an `Idempotency-Key` of 1–256 bytes after trimming whitespace. The gateway matches failed `custom_id` values against the original input, applies current input guardrails, uploads the filtered JSONL and creates a linked job. Successful input lines stay out of the retry.
3. Follow the child job's state and [billing settlement](operations.md#batch-settlement-recovery). Reuse the same key for the same parent if the response is lost. A new key can submit and bill a separate job.

HTTP 409 `batch_not_retryable`, `no_failed_lines` and `no_matching_input_lines`
indicate that no retry can be built. For 409 `retry_in_progress` or 502
`submission_unknown`, check `retry_job_ids` before submitting anything else.
A guardrail block before management response commitment returns HTTP 422
`guardrail_blocked` for a preview, download or retry.

### Guardrail fixture runs

`olp guardrails run-fixtures` evaluates a synthetic fixture suite against two
guardrail policy revisions through `run_guardrail_fixtures`:

```sh
olp guardrails run-fixtures --file fixtures.json \
  --baseline-revision BASELINE_REVISION_ID \
  --candidate-revision CANDIDATE_REVISION_ID \
  --output report.json
```

`--file` must be a single JSON document of at most 256 KiB containing
`synthetic` and `fixtures`, decoded strictly with unknown fields rejected. Both
`--baseline-revision` and `--candidate-revision` must be valid policy revision
UUIDs. The command prints one summary line per fixture showing its baseline
outcome, candidate outcome, expected outcome and pass or fail status, followed
by a pass count summary. When `--output` is supplied, the raw JSON report is
written atomically to that file. The command exits nonzero when any fixture
fails and lists the failed fixture IDs in the error. See
[Named guardrails](../use/guardrails.md) for policy revision and fixture rules.

## Configuration promotion

Before exporting prompts, check the [revision labels](../use/agents.md#toolsets-agents-and-prompts). A label split across multiple revisions stops export with `422 non_portable_reference`. Plan the rollout before assigning a single revision for export. Changing a live label also changes which revision serves traffic.

Export, plan, and apply operate on nonsecret desired state (`openllmproxy.dev/config/v2`) rather than database backups. Resources match by natural names (case-insensitive for projects and providers, exact-case for routes, models, and credential references). The canonical SHA-256 digest excludes `exported_at`. The destination digest also includes the versions of open route drafts that apply can replace. Export writes active providers (or drafts when inactive), latest published route revisions including retired ones, and effective prices.

| Section | Contents promoted |
| --- | --- |
| `budget_time_zone`, `installation_budget`, `require_local_mfa` | Installation budget calendar time zone, spend cap, and local MFA requirement. Omission or `null` preserves the destination setting. |
| `organizations` | Portable organization names and budgets. User memberships stay local. |
| `projects` | Project definitions, budgets, budget groups, catalog policies, and key limit templates. |
| `saml`, `scim_group_mappings`, `workload_issuers` | SAML IdP/SP settings, SCIM group mappings, and workload identity issuers (requires installation `access` authority). |
| `providers` | Connections, profile pins, options, commitments, `batch_storage`, network/TLS intent, credential slot references, and `billing_import` entries (omitting `billing_import` on a listed provider removes the destination import and deletes its sealed credential). |
| `routes` | Latest published route revisions (including retired routes, route groups, `cache`, and `prompt_cache` policies). |
| `pricing`, `discounts`, `rate_cards` | Effective pricing entries, in-force discount multipliers, and in-force consumer rate card revisions. |
| `sinks` | Managed HTTPS export sinks (`/api/v1/sinks`) carrying scope, name, destination, streams, enabled flag, and opaque `credential_ref`. |
| `guardrails`, `guardrail_policies`, `guardrail_attachments` | Typed guardrail definitions and credential references, ordered policies, and additive attachments. |
| `mcp_servers` | Upstream MCP server definitions, endpoints, and bound credentials. |
| `retrieval_bindings` | Project-owned cloud retrieval bindings for Bedrock, Vertex RAG, and Azure AI Search. |
| `agent_publications` | Published agent definitions and bindings. |
| `code` | Coding subscription accounts, pools, route drafts and latest publications, and local token budget policies. |

Promotion artifacts never export API keys, users, tokens, usage, audit rows, media records, certification state, runtime IDs, cached responses, or secret values. Plugin digests and options promote while plugin binaries, grant tokens, observed principals, and runtime facts remain local. Credential authority uses `provider-name/slot-name-or-default` (or `null` for credentialless modes), and slot key restrictions export empty so operators re-establish local key bindings on the destination.

`GET /api/v1/configuration/export`, `POST /api/v1/configuration/plan` and
`POST /api/v1/configuration/apply` require `configure` and all-project authority.
Exporting SAML settings, SCIM group mappings or workload issuers also requires
`access`. Plan and apply check the scopes needed for the requested sections
and changes, including `access`, `settings`, `keys` and `manage_organization`.
The saved-plan CLI supplies `expected_digest` to detect destination changes.
Send `Idempotency-Key` on apply to enable replay after an uncertain response.

Plan and apply reject unreferenced external bindings and names present in both
secret and external bindings. Unreferenced plaintext bindings are skipped
during validation. Credential limits depend on the binding. Provider slot
secrets can be up to 64 KiB and sink signing credentials up to 4096 bytes.

Promotion uses creation defaults for omitted fidelity. Generation routes default to `transformed`, other routes to `strict`. Send `{"mode":"strict"}` to keep native execution on generation routes. Explicit `null` selects strict. Imported providers stage as dirty drafts with declared capabilities, imported routes stage unactivated without changing the active runtime generation, and missing projects assign the applying actor as manager. Unchanged prices are no-ops while changed prices publish a new revision with past effective times rebased to apply time. In `discounts`, listing multiplier `"1"` ends that scope's discount, and in `rate_cards`, publishing `markup` `"1"` with no `prices` entries neutralizes a listed card, while omitted entries stay untouched.

Two read-only import operations translate gateway configurations into native
documents. Both require `configure` and all-project authority.

| Source | Operation | JSON request body |
| --- | --- | --- |
| LiteLLM YAML | `POST /api/v1/configuration/import/litellm` (`import_litellm_configuration`) | `{"yaml":"..."}` |
| Portkey JSON | `POST /api/v1/configuration/import/portkey` (`import_portkey_configuration`) | `{"json":"..."}` |

Send the source file as a string. The server validates the translated providers
against destination egress rules and checks the routes. The response includes
a secret-free `document`, named credential slots in `required_credentials` and
`warnings` for unsupported directives or adjustments. Neither operation saves
the configuration or its secrets.

For `mcp_servers`, bind the destination bearer through `--bindings-file` if
the server needs one and the endpoint is new or changed. OLP can reuse a
saved bearer only for the same endpoint. For delegated identity, first
[install the signing key locally](../use/agents.md#delegated-tool-identity)
on the destination with the intended endpoint, issuer and audience. A mismatch
creates a plan conflict. Run the plan again after correcting the registration.

For `code` sections, enroll or configure destination providers first and bind exported references to destination UUIDs through `code_bindings` (`credentials`, `users`, `api_keys`). Subscription principals come from enrolled destination credentials, paid credentials and limits must match the destination's live slot configuration, and pools and budgets match by same-project artifact reference, deterministic UUIDv5 identity, or unique natural match.

Apply commits all sections, audit and replay together. It advances authority
at most once and publishes at most one generation for serving changes. Staging
provider or route drafts alone leaves live traffic unchanged. When comparing
routes, OLP treats an omitted operation list as `generation`, ignores repeated
operations and compares provider names case-insensitively. An equivalent
draft needs no new write.

Export from the source, then plan and apply against the destination with the CLI.
Only include binding files the artifact needs.

```sh
olp config export --output configuration.json
# Switch OLP_MANAGEMENT_URL and OLP_MANAGEMENT_TOKEN_FILE to the destination.
olp config plan --file configuration.json \
  --bindings-file /run/secrets/promotion-bindings.json \
  --external-bindings-file production-references.json \
  --code-bindings-file code-bindings.json \
  --output plan.json
olp config apply --plan-file plan.json \
  --bindings-file /run/secrets/promotion-bindings.json \
  --external-bindings-file production-references.json \
  --code-bindings-file code-bindings.json \
  --idempotency-key DEPLOYMENT_KEY
```

`--file` accepts the export envelope or its `document` object. Secret bindings (`--bindings-file`) map artifact credential references to secret strings (static provider secrets, MCP bearers, `billing_import` credentials and managed sink signing keys). External bindings (`--external-bindings-file`) map credential references to destination-specific external secret references (see [external secrets](external-secrets.md#configuration-promotion)). Code bindings (`--code-bindings-file`) map exported code-mode references to destination UUIDs. All binding files are sent only to the destination and are **never saved in the plan**, so supply the same binding files at both stages. The console [**Import & export** tab under Settings](../use/console.md#settings-profile-and-branding) clears entered secrets whenever the artifact changes.

To migrate from LiteLLM or Portkey, save the translated native document or
translate the source file as part of planning.

```sh
olp config import-litellm --file config.yaml --output configuration.json
olp config plan --file config.yaml --format litellm --output plan.json

olp config import-portkey --file portkey.json --output configuration.json
olp config plan --file portkey.json --format portkey --output plan.json
```

`olp config plan` defaults to `--format native`. The alias `json` also selects
native configuration. Use `--format portkey` for Portkey JSON. Both import
commands and both translation formats print warnings to stderr and accept
source files up to 4 MiB. The encoded JSON request, including string escaping,
must also fit within 4 MiB. Supply destination `--bindings-file` or
`--external-bindings-file` when planning and applying a translated configuration
that needs credentials.

Saved plans use CLI format version 1 and are capped at 32 MiB. They record the
destination origin and `destination_digest`, `external_bindings_digest`,
`code_bindings_digest`, the secret-free desired `document`, the server `plan`
(actions, conflicts, blockers and plan digest), and `intent_digest` as a local
intent consistency checksum. Indentation changes preserve that checksum, while
changing native object member order or numeric representations does not. The
checksum is a local consistency check, and the server decides authorization
and whether to mutate.

Planning saves the artifact even when blockers or conflicts cause a nonzero
exit. Apply refuses plans with conflicts or blockers, a different destination,
changed external bindings, changed code bindings, or an inconsistent saved
intent digest. It sends the original document and destination digest directly
to the apply API. The server checks current authority and exact completed
replay before evaluating a new write against the destination digest. An
intervening destination change refuses a new write, requiring you to resolve it
and compute a new plan.

After an uncertain apply response, retry the same saved plan with its original
`--idempotency-key` and unchanged binding files. A completed replay returns the
original result even if the destination changed afterward. The CLI does not
re-plan that retry or replace its original precondition, and revoked authority
still prevents replay.

## Configure qualified clients

Run `olp client-env help` to list client names, formats and surfaces. The
command validates the mounted key file and writes its absolute path into
the generated setup. Keep that path accessible where the client runs.
The generated setup reads the key at use time.

```sh
olp client-env claude-code --url https://olp.example.com \
  --key-file /run/secrets/inference-key --model assistant --output client.sh
. ./client.sh
```

Shell output supports `openai`, `anthropic`, `gemini`, `claude-code`,
`gemini-cli` and `codex`. The shell reads the key file when sourced. Claude
Code's background models use the requested route. Codex setup defines
`olp_codex`, a wrapper that selects the custom Responses provider and disables
hosted tools unsupported on strict routes, invoked as `olp_codex exec "Hello"`.
It does not change sandbox or permission settings. See
[client compatibility](../use/clients.md) for release records and compatibility
boundaries.

Framework setup supports `openai-agents`, `vercel`, `langchain` and
`llamaindex`. These names generate JavaScript modules. Select a constructor
with `--surface openai`, `--surface anthropic` or `--surface gemini`.
`openai-agents` accepts only `--surface openai`. Agents uses the
OpenAI Responses surface with tracing disabled and `store: false`, so choose a
route that supports those settings. Vercel and LangChain use Responses for OpenAI.
The official Anthropic and Gemini SDKs select their API versions. Frameworks
that recognize model names require a compatible route name, as described in
the [client compatibility guide](../use/clients.md).

```sh
olp client-env langchain --surface anthropic --url https://olp.example.com \
  --key-file /run/secrets/inference-key --model claude-sonnet-5-5 \
  --output olp-client.mjs
```

Import the exported `client` and `modelName` into your application. Vercel
exports `model`, while Agents exports `runner` and `agent`. The generated
module only configures clients and reads the mounted key when loaded, making no
inference request.

The native `openai`, `anthropic` and `gemini` names accept `--format javascript`,
`python` or `go` in addition to their default shell environment. Python exports
`client` and `model_name`, and Go produces a formatted `olpclient` package with
`New` and `Model`. Code formats set explicit keys and base URLs instead of
depending on SDK-specific environment behavior. Use an HTTPS origin for
production clients. Official SDKs keep their default retry policies.
Generated files never contain the key value.

### Codex setup for Code Mode

`olp code-setup` manages the local Codex CLI TOML configuration at
`$CODEX_HOME/config.toml` (or `~/.codex/config.toml`) against a published Code
Mode route via `get_code_client_configuration`. Existing files must resolve
to a regular file of at most 4 MiB. For a symlink, the CLI updates its target
and preserves the link. Set `ROUTE_ID` to the published route UUID.
Preview the change before writing to the local configuration.

```sh
olp code-setup preview --route "${ROUTE_ID:?}" --gateway-url https://olp.example.com
```

Set `REVISION_ID` to the published revision UUID shown in the preview.

```sh
olp code-setup apply --route "${ROUTE_ID:?}" --gateway-url https://olp.example.com \
  --revision "${REVISION_ID:?}"
olp code-setup status
```

You can also specify a route slug and `--project ID`, or choose a model with
`--model MODEL`. Use the same selection for preview and apply.

`preview` fetches the published Codex TOML fragment, validates the merged
configuration in memory without touching disk, and prints whether the file
would be updated or is already configured along with the endpoint, model, and
published route revision number and ID. `apply` writes the merged file
atomically and stores a `# olp-code-setup ` state record containing the
previous values so they can be restored later. Passing `--revision REVISION_ID`
to `apply` fails if the published route revision changed since `preview`.
`status` inspects the managed file and reports drift if any managed Codex
setting was edited externally. `olp code-setup detach` verifies there is no unmanaged drift
and restores the prior settings, removing the file only when `code-setup`
created it and no other settings remain. See [Code mode](../use/code-mode.md)
for Code Mode route publication and adapter rules.

## Management MCP

Point a Streamable HTTP client at `https://olp.example.com/api/v1/mcp`, with
`Authorization: Bearer MANAGEMENT_TOKEN`. This stateless endpoint accepts
JSON-RPC over POST and does not create sessions or maintain an SSE stream.
It supports initialization, ping, `tools/list`, `tools/call`, and initialized
and cancellation notifications. Supported protocol versions are `2025-03-26`,
`2025-06-18` and `2025-11-25`.

Tool names are contract operation IDs. Generated JSON input schemas use `path`,
`query`, `body`, `if_match` and `idempotency_key` as applicable:

```json
{
  "jsonrpc": "2.0",
  "id": 1,
  "method": "tools/call",
  "params": {
    "name": "update_api_key",
    "arguments": {
      "path": { "api_key_id": "KEY_ID" },
      "body": { "name": "renamed" },
      "if_match": "OBSERVED_ETAG"
    }
  }
}
```

Only currently authorized tools appear in `tools/list`. Read-only tokens cannot
mutate, and guessing a hidden tool's name does not bypass authorization.
Session-only operations, raw uploads and downloads, live SSE, XML and MCP
itself are not JSON tools. Each call uses the API's authentication, scoped
project access, validation, ETag check, idempotency and audit handler. MCP
requires an explicit idempotency key wherever the API does and never invents
one.

Results include API status, non-secret body and ETag in `structuredContent` and
text content. One-time keys, tokens, passwords and secret bindings are removed
recursively. Failed responses omit details that could echo secret input. A key
created through MCP therefore has **no retrievable secret**, so use the CLI or
console when you need to capture a new key. Token revocation and changes to the
creator's authority apply to both transports.

## GitHub Actions

The reusable
[`configuration-promotion.yml`](../../.github/workflows/configuration-promotion.yml)
plans a configuration artifact on a pull request, comments its actions,
conflicts and blockers, and applies the merged artifact on a push to the
configuration repository's default branch. It uses the generated management CLI
and the same saved-plan destination digest checks as an interactive apply.

Call it from a configuration repository:

```yaml
name: OLP configuration
on:
  pull_request:
  push:
    branches: [main]
permissions:
  contents: read
  pull-requests: write
jobs:
  promote:
    uses: tyk-swe/olp/.github/workflows/configuration-promotion.yml@REVIEWED_OLP_COMMIT
    with:
      installation_url: https://olp.example.com
      artifact_path: installation.json
      olp_ref: REVIEWED_OLP_COMMIT
      external_bindings_path: production-references.json
      reviewed_plan_path: olp-plan-review.json
      apply: ${{ github.event_name == 'push' }}
    secrets:
      management_token: ${{ secrets.OLP_MANAGEMENT_TOKEN }}
```

Replace both commit placeholders with the same reviewed, full 40-character OLP
commit containing this workflow and CLI. The workflow builds only that source,
and configuration checkout contents are read as data. Artifact and reference
paths must resolve inside that checkout. Its token is written to a private
temporary file for each operation and removed afterward. Fork pull requests
require the caller's explicit secret-access policy, and the workflow cannot
manufacture missing credentials or permissions.

The token needs installation-wide configuration and read authority plus any
additional scopes required by the artifact. Pricing and external credential
bindings require `settings`, and identity or public-catalog changes require
`access`. Give a deployment token only the required scopes. Destination secret
references belong in the optional external-bindings JSON, which can be omitted
when there are no references. The workflow accepts no plaintext secret bindings
in committed configuration and does not currently expose a `code_bindings_path`
input (use the CLI `--code-bindings-file` workflow above for Code Mode
promotion). See
[external bindings](external-secrets.md#configuration-promotion) and
[saved-plan semantics](#configuration-promotion).

Planning failures fail the job after a review comment is prepared. The comment
contains only actions, conflicts and blockers. Each promotion target uploads a
distinct `olp-plan-review-<slug>-<hash>` artifact (derived from
`installation_url` and `artifact_path`) containing `olp-plan-review.json`, so
parallel or matrix jobs do not collide. The complete review artifact includes
the destination origin, destination digest, external-reference digest, plan
digest and actions, and is retained for seven days. Download
`olp-plan-review.json` from that artifact, commit it to the configuration pull
request, and review that file together with the desired configuration. Set
`reviewed_plan_path` to its path, because apply refuses a missing review.
Neither the desired document nor credential bindings enter comments or review
artifacts.

Applies run only when `apply` is true and the event is a push to the caller's
default branch. The push plan must exactly match the committed review,
including the original destination digest and planned actions. Any intervening
management edit, changed desired state or changed binding requires a new
review. Per-installation workflow concurrency serializes jobs in that
repository, and the server rechecks the destination digest transactionally. An
uncertain response should be reconciled against installation state before
rerunning deployment.

## Terraform and OpenTofu

The [provider repository](https://github.com/tyk-swe/terraform-provider-openllmproxy)
is a separate integration. This repository's CI does not qualify it against
the current management API. Check the provider's pinned SDK against the
server you intend to use before managing resources.

For installation-wide desired state with this checkout, use
[configuration promotion](#configuration-promotion) or the
[reusable workflow](#github-actions). For individual resources, use
[generated management commands](#generated-commands) with their observed
ETags and required idempotency keys.
