# FinOps export and invoice reconciliation

FinOps has three separate content-free workflows. The `metering` stream sends
priced attempt records to CloudEvents consumers and Stripe Billing meters. FOCUS
1.4 datasets publish cost and usage data to object storage. Provider invoice
imports store daily billed totals so operators can reconcile them against OLP's
attributed spend.

The export worker delivers metering records from a durable queue. A separate
FOCUS worker generates and delivers datasets through the FOCUS ledger. The
billing importer polls provider cost reports independently and uses PostgreSQL
and provider egress without the export queue or coordination store. Export
retries preserve event or dataset identity, while a later invoice import replaces
the stored totals for the days it fetched.

## Metering stream

The `metering` stream enqueues one record per priced attempt. A priced attempt
is billable, usage-complete, and has an estimated cost or a charge. A committed
attempt with zero marginal cost still counts. The consumer project resolves as
the API key's project, else the provider's project, else the route's project.

For retained requests whose HTTP exchange is still in progress, financial records reach unfiltered sinks with outcome `pending`. Sinks filtering on success or failure receive the record once the HTTP outcome is known.

The record payload is one JSON object per attempt:

| Field | Value |
| --- | --- |
| `attempt_id`, `request_id`, `observed_at` | Attempt identity and instant. |
| `project_id` | Resolved consumer project. |
| `api_key_id`, `route`, `provider_id`, `upstream_model`, `operation`, `surface` | Scope and workload. |
| `input_tokens`, `output_tokens`, `cached_input_tokens`, `cache_write_input_tokens`, `cache_write_5m_input_tokens`, `cache_write_1h_input_tokens` | Text and cache usage. |
| `audio_input_tokens`, `cached_audio_input_tokens`, `audio_output_tokens`, `image_input_tokens`, `cached_image_input_tokens`, `image_output_tokens`, `media_units` | Modality usage. |
| `invocation_count`, `training_tokens` | Verified invocation and training token counts. |
| `storage_byte_seconds`, `cache_token_seconds` | Retained storage and cache-storage usage, serialized as exact decimal strings. |
| `container_sessions` | Container session counts keyed by memory tier (such as `1g`, `4g`, `16g`, or `64g`). |
| `tool_calls`, `batch` | Tool-call counts and the batch marker. |
| `cost`, `charge`, `list_cost`, `currency` | Priced amounts and list price. |
| `pricing_revision_id`, `rate_card_revision_id`, `discount_id` | Pricing provenance. |
| `commitment_weight` | Commitment allocation weight, when present. |
| `attribution`, `end_user_digest` | Attribution labels and end-user identity. |

`metering` supports `https` sinks with `json` or `cloudevents`, `otlp_logs`
with `otlp`, object storage with `jsonl` and `stripe_meter` with `stripe`.
`otlp_traces` and `csv_gzip` sinks reject this stream.
A `stripe_meter` sink enqueues only when
the consumer project maps to a Stripe customer and the configured value is
positive, as detailed below. Queue records age out at `retention.requests_days`
(default 30 days), and a record a sink never delivered becomes an
`olp_export_gap_total` and `export_gaps` row rather than a delivery.

### CloudEvents sinks

An `https` sink with format `cloudevents` carries `metering` only. Each record
becomes one structured-mode CloudEvents 1.0 event POSTed with
`Content-Type: application/cloudevents+json`:

| Attribute | Value |
| --- | --- |
| `id` | The attempt id. |
| `source` | `settings.source`, else `/olp/installations/<installation id>`. |
| `type` | `dev.openllmproxy.attempt.priced`. |
| `subject` | The consumer project id, or `installation`. |
| `time` | The attempt's `observed_at`, RFC 3339. |
| `data` | The payload above, with `datacontenttype` set to `application/json`. |

Every request carries `X-OLP-Event-ID` with the durable record id, the
credential's custom headers when set, and `X-OLP-Signature` when the credential
provides `signing_secret`. A redelivery resends byte-identical payloads, so a
consumer deduplicates on `id`. OpenMeter is the reference consumer.

The first claim that prepares an event for delivery freezes its payload
settings before sending it. Settings edits apply until that point. Destination
and credential changes still apply to retries so operators can repair transport
configuration.

#### Delivery lookup

Exports can answer what OLP knows about one priced attempt on one CloudEvents
sink. Open the sink's delivery lookup in the console, or call
`GET /api/v1/observability/sinks/{export_sink_id}/metering-deliveries/{attempt_id}`
with the attempt ID, which is also the CloudEvents event `id`. The caller needs
current access to the sink and to the consumer project, and an attempt outside
that scope answers exactly like one with no evidence. The reply carries the
durable record ID sent as `X-OLP-Event-ID`, the claim count, the safe error
category of the last failure and the relevant timestamps. It never carries a
payload or the destination URL, and there is no replay or backfill.

The worker durably records that a send may have occurred in the claim commit
before the outbound call, and that marker is never cleared, so a later local
failure or rejection cannot erase an earlier possible send. Queue cleanup
settles each removed CloudEvents metering record into a compact per-sink
receipt under the same pending row lock the claim takes, so expiry cannot race
that transition. Receipts are kept for `retention.requests_days` (default 30
days) after they settle and are then purged by the same maintenance pass.

| Outcome | Meaning |
| --- | --- |
| Pending | Queued and never claimed. |
| Retrying | Queued after at least one claim. |
| Accepted by sink | The sink answered 2xx and OLP recorded it. This says nothing about downstream ledger posting. |
| Delivery unconfirmed | Retries ended after a send may have occurred and no 2xx was recorded, for example when the receiver stored the event but its response was lost. |
| Expired before delivery | Durable evidence rules out every send, for example a record that expired before any worker claimed it. |
| No retained evidence | Nothing attempt-specific remains in scope, because the attempt never queued for this sink, its receipt aged out, or it is outside the caller's scope. An aggregate gap alone proves nothing about one attempt. |

### Stripe meter sinks

A `stripe_meter` sink with format `stripe` carries `metering` only and posts
`application/x-www-form-urlencoded` to `<destination>/v1/billing/meter_events`
with `Authorization: Bearer <key>`:

| Setting | Meaning |
| --- | --- |
| `event_name` | The configured Stripe meter event name (required). |
| `value` | What the event reports, chosen from `charge`, `cost`, `input_tokens`, `output_tokens`, `total_tokens`, or `requests` (default `charge`). |
| `customers` | A map of consumer project id to `cus_...` customer id, requiring 1 to 1000 projects that each exist and, on a project sink, match the sink's own project. |
| `customer_key` | The meter payload key for the customer (default `stripe_customer_id`). |
| `value_key` | The meter payload key for the value (default `value`). |

The credential is `{"api_key": "sk_...|rk_..."}`, sealed as `sink_credential`.
The server validates the `sk_` or `rk_` key prefix (at most 512 bytes, with no
newlines) and decodes the document strictly, rejecting all unknown fields so
only `api_key` is accepted. Each event sends the deterministic identifier
`olp-<sink id without hyphens>-<attempt id without hyphens>` and repeats it as
the `Idempotency-Key`, so a redelivery represents the same event to Stripe. A
`duplicate_meter_event` response counts as delivered. The first claim that
prepares a reportable meter event with a mapped customer fixes its meter
settings for all retries, while destination and credential edits apply to
retries. Stripe enforces identifier uniqueness for at least 24 hours while OLP
retries within minutes, and accepts event timestamps up to 35 days old, so the
default 30-day request retention stays inside that window. No `Stripe-Version`
header is sent.

An attempt with no mapped project, or a null or non-positive value, never
queues for the sink. Adding a project to `customers` does not backfill
attempts that were already priced, because the mapping must exist when the
attempt settles. If a settings edit makes a queued event unmapped before
delivery, it can resume on retry after the mapping or reportable value is
restored.

## FOCUS 1.4 datasets

An object-storage sink (`s3`, `gcs` or `azure_blob`) with format `csv_gzip` and
stream `focus` produces a daily [FOCUS 1.4](https://focus.finops.org/) cost
and usage dataset per UTC charge date. `settings.cost_basis` is `cost` or
`charge` and is immutable after creation. `settings.start_date` bounds how far
back generation reaches, up to 90 days before the day it is set and never
before the usage-retention cutoff. When omitted, generation starts on the sink's
UTC creation date.

### Layout

A day's objects live under one prefix:

```
focus/v1.4/billing_period=<YYYY-MM>/charge_date=<YYYY-MM-DD>/revision=NNNN/part-00000.csv.gz
focus/v1.4/billing_period=<YYYY-MM>/charge_date=<YYYY-MM-DD>/manifest.json
```

Each part is an RFC 4180 CSV, UTF-8 with no BOM and `\n` endings, gzip
compressed and uploaded with `Content-Type: application/gzip`, carrying the
header and at most 50,000 rows. A day with no rows still writes a header-only
part. The manifest (`application/json`) is always the last object written. It
is the commit point, and a retry after a failed manifest rewrites the same
revision's part keys.

### Manifest

This abbreviated cost-basis example omits the column definitions and uses
placeholders for identifiers, amounts and checksums. The
[manifest writer](../../internal/export/focus/manifest.go) defines the full record.

```json
{
  "focus_version": "1.4",
  "dataset": "CostAndUsage",
  "cost_basis": "cost",
  "charge_date": "2026-10-11",
  "billing_period": "2026-10",
  "revision": 1,
  "generated_at": "2026-10-12T03:00:00Z",
  "installation_id": "...",
  "sink_id": "...",
  "currency": "USD",
  "applicability_criteria": [ "..." ],
  "correction_handling": "Late facts restate the day's dataset as a new revision that replaces the previous revision in place.",
  "parts": [{ "key": "...", "rows": 3, "bytes": 1182, "sha256": "..." }],
  "totals": { "billed_cost": "...", "effective_cost": "...", "list_cost": "...", "contracted_cost": "..." },
  "accounting_totals": { "cost": "...", "charge": null },
  "commitment_totals": { "purchased_cost": "10", "allocated_cost": "7", "unused_cost": "3", "provisional": false, "complete": true },
  "completeness": {
    "included_attempts": 1, "fallback_line_attempts": 0, "unpriced_attempts": 0,
    "incomplete_attempts": 0, "uncharged_attempts": 0,
    "caller_paid_excluded_attempts": 0, "ingestion_gap": false,
    "raw_detail_unavailable": false
  },
  "metadata": {
    "DataGenerator": "OLP ...",
    "DatasetInstance": {
      "DatasetInstanceId": "...",
      "DatasetInstanceName": "Example Cost and Usage Daily",
      "FocusDatasetId": "CostAndUsage"
    },
    "Recency": {
      "DatasetInstanceId": "...",
      "RecencyLastUpdateDate": "2026-10-12T03:00:00Z",
      "DatasetInstanceLastUpdated": "2026-10-12T03:00:00Z",
      "DatasetInstanceComplete": true
    },
    "Schema": {
      "SchemaId": "...",
      "FocusVersion": "1.4",
      "DataGeneratorVersion": "...",
      "CreationDate": "2026-10-12T03:00:00Z",
      "DatasetInstanceId": "...",
      "ColumnDefinition": []
    }
  }
}
```

`sha256` covers the stored (gzipped) object bytes. `accounting_totals.cost` is
the exact sum of `estimated_cost` of the facts a cost-basis day included, and
`accounting_totals.charge` is the exact `charge` sum on a charge basis, with
the unused basis set to null. `completeness` counts billable attempts and
attempts whose billing is uncertain. An uncertain attempt makes the dataset
incomplete and contributes no billing rows or amounts. `ingestion_gap` records
whether a request-metadata ingestion gap overlaps the day. `raw_detail_unavailable` records whether
retained hourly history in scope cannot supply the attempt detail needed by
this cost basis. Such datasets have `DatasetInstanceComplete=false`, without
fabricating rows or changing retained ledger totals. Increasing usage retention
does not restore expired detail. New rollups track this separately for cost and
charge. Complete cost-basis attempts preserved in the commitment ledger remain
available, while charge-basis exports require raw facts. `commitment_totals.complete` continues to describe
commitment reconciliation independently. This provenance applies when
generating or restating a dataset, and existing exported artifacts are not
rebuilt solely because raw detail expired. Check
`metadata.Recency.DatasetInstanceComplete` before consuming a revision.

For a dataset with `ingestion_gap`, check the export day against the
[accounting loss evidence](operations.md#accounting-delivery-and-shutdown).
The live `cost_admission` status covers active budget windows. It can return
to `ready` while an older export day still has missing records.
Unpriced cost, uncharged usage on a charge basis, incomplete attempts and
unsettled commitments can also make a dataset incomplete.

### Eligibility, restatement and revisioning

A day becomes eligible two hours after it ends. The `focus_export` worker
waits 60 seconds between passes, with a five-minute budget per pass and five-minute
PostgreSQL leases, independent of Valkey. It processes at most four days per
sink per pass, oldest first. A late fact marks its delivered
day dirty, as does every day in a committed fact's bucket. A dirty day
regenerates no sooner than one hour after the previous delivery, writes the
next `revision=NNNN` keys and bumps the manifest revision. Restatement applies
even after the day's billing month has closed. Days older than the
usage-retention cutoff are excluded from delivery and pending metrics. When
the worker purges their dirty markers, it preserves which deliveries still
need a correction if the retention window expands. Failure records a content-free `last_error_code`
(`endpoint`, `credential`, `authentication`, `status`, `network`, `timeout`,
`generation`) and backs off geometrically up to one hour. The next retry
rewrites the same revision keys, so a dataset's revisions never gap.

For an enabled FOCUS sink, `olp_focus_pending_datasets` includes eligible
backfill dates that no worker has claimed yet. Its window starts at the later
of the retention cutoff and the sink's start date (or UTC creation date). It
also counts failed, undelivered and dirty dates in that window. A worker
checks the selected revision again at claim time and skips a day that another
worker has already published.

### Cost basis vs charge basis

| Basis | Facts included | Amount columns |
| --- | --- | --- |
| `cost` | `estimated_cost IS NOT NULL`, excluding caller-paid and budget-exempt attempts. | `BilledCost`, `EffectiveCost`, `ContractedCost` and `ListCost` from estimated cost and price lines. |
| `charge` | `charge IS NOT NULL`. | All four cost columns equal quantity times charge unit price. |

### Row grain and price lines

Each usage row groups by UTC day, consumer project, provider, upstream model,
operation, route, API key, attribution set, committed flag, and price-line
component, tier, unit, list unit price and contracted unit price. Facts store
`cost_lines` and `charge_lines` from the exact decomposition produced by the
Go pricing engine (`internal/usage/rates`). Each line carries a `quantity` in
its unit (`1000000 Tokens`, `Requests`, `Calls`, `Units`,
`1000000 Training Tokens`, `GiB Day`, `1000000 Token Hours`, or `Session`), a
`list_unit_price` that already includes the window and batch multipliers, and a
`contracted_unit_price` that also includes the discount. A fact can have no
stored lines when the line-total guard did not match the fact totals, in which
case FOCUS falls back to a single `attempt` component line priced from the fact
totals. The manifest counts such facts in `fallback_line_attempts`. Line
amounts are exact, while accounting rounds each attempt to 12 decimal places,
so `accounting_totals` can differ slightly from `totals`, and the manifest
reports both.

### Column mapping

On every row, `BillingAccountId` and `BillingAccountName` carry the
installation id and name, `BillingCurrency` carries the installation pricing
currency, and `BillingPeriodStart` and `BillingPeriodEnd` span the UTC month of
`ChargePeriodStart`, which spans the charge day for usage rows. `ChargeCategory`
is `Usage` (or `Purchase` for commitment rows), `ChargeFrequency` is
`Usage-Based` (or `Recurring` for Purchase), and `ChargeDescription` is
`<SkuMeter> for <model> <operation> via <connection>`. `ServiceCategory` is
`AI and Machine Learning`, `ServiceSubcategory` is `Generative AI`,
`ServiceName` is the vendor contract name (else the connection name), and
`ServiceProviderName`, `HostProviderName` and `InvoiceIssuerName` take the
contract maintainer and fall back directly to the connection name. On the
charge basis, `ServiceProviderName` and `InvoiceIssuerName` instead use the
installation name while `HostProviderName` keeps the provider name. `Tags`
holds the attribution object or is empty when no attribution tags are present.

| FOCUS column | Cost basis | Charge basis |
| --- | --- | --- |
| `BilledCost` | `ContractedCost`, or `0` when committed. | Quantity times charge unit price. |
| `EffectiveCost` | `ContractedCost`, or allocated commitment when committed. | Quantity times charge unit price. |
| `ListCost`, `ContractedCost` | Quantity times list or contracted unit price. | Quantity times charge unit price. |
| `ListUnitPrice`, `ContractedUnitPrice` | The price line's list and contracted prices. | The charge unit price for both. |
| `PricingCategory` | `Committed` or `Standard`. | `Standard`. |
| `PricingQuantity`, `PricingUnit` | Line quantity and unit (`1000000 Tokens`, `Requests`, `Calls`, `Units`, `1000000 Training Tokens`, `GiB Day`, `1000000 Token Hours`, `Session`, or `Commitments` on Purchase rows). | Same. |
| `ConsumedQuantity`, `ConsumedUnit` | Natural units (`Tokens`, `Requests`, `Calls`, `Units`, `1000000 Training Tokens`, `GiB Day`, `1000000 Token Hours`, `Session`). | Same. |
| `SkuId` | `<vendor>/<model>/<operation>/<component>`. | Same. |
| `SkuPriceId` | `SkuId@<list unit price>`, with `@above=<tier>` appended when tiered. | `SkuId@<charge unit price>`, with `@above=<tier>` appended when tiered. |
| `SkuMeter` | Component display name, such as `Input Tokens`, `Requests` or `Tool Calls (web_search)`. The `attempt` component displays as `Attempts`. | Same. |
| `SubAccountId`, `SubAccountName` | Consumer project. | Consumer project. |
| `CommitmentDiscount*` | Set on committed usage and Purchase rows. | Empty. |
| `x_ApiKeyId`, `x_ConnectionId`, `x_ConnectionName`, `x_Model`, `x_Operation`, `x_PriceComponent`, `x_PriceTier`, `x_Route`, `x_Attempts` | Row context and distinct attempt count. | Same. |

The vendor name resolves `options.vendor_id`, else the kind's default vendor,
else the kind. Plugin providers use `plugin` and fall back to the connection
name for service names.

### Commitments

Commitment schedules, period obligations, and global list-price allocation rules
are defined in [pricing](pricing.md#commitments). In FOCUS 1.4 exports,
`CommitmentDiscountId` identifies the durable schedule while ownership,
connection name, provider revision, amount, and currency preserve publication
provenance.

Unfiltered installation cost exports emit one `Purchase` row per durable period
on its original UTC bucket-start date, and a `Usage` row with
`CommitmentDiscountStatus=Unused` for any unallocated amount (carrying
commitment and resource identity, zero billed cost, unallocated effective cost,
and empty consumer, route, API key, and consumed-usage fields). Scoped exports
contain allocated usage only, and charge exports contain consumer charges.

`commitment_totals` in the manifest and dataset API carries exact-string
`purchased_cost`, `allocated_cost`, and `unused_cost`, plus `provisional` and
`complete`. Installation totals cover entire periods touching the day (so
monthly totals repeat on each day's manifest and must not be summed across
days), scoped totals report that day's allocated share with purchased and unused
set to zero, and charge-basis datasets return null. Purchases outside the export
window remain on their original date, `complete=false` discloses partial
coverage, ingestion gaps, or missing evidence, and `provisional=true` marks
periods still open or inside the two-hour closing delay.

The worker materializes at most 512 periods and backfills at most 512 facts and
512 historical hourly summaries per pass from published snapshots (never draft
configuration), dirtying affected days for restatement under normal manifest-last
delivery.

### Conformance

Every manifest declares these FOCUS 1.4 applicability criteria:

```
ACCOUNT_NAMING_SUPPORTED, COMMITMENT_DISCOUNT_SUPPORTED,
MULTIPLE_PRICING_CATEGORIES_SUPPORTED, NEGOTIATED_PRICING_SUPPORTED,
PUBLIC_PRICE_LIST_SUPPORTED, SUB_ACCOUNT_SUPPORTED, TAGGING_SUPPORTED,
UNIT_PRICING_SUPPORTED, USAGE_MEASUREMENT_SUPPORTED
```

The repository does not ship a FOCUS conformance checker. The official
focus-validator 2.2.1 cannot validate these datasets because it crashes on a
dependency cycle through the Dynamic CommitmentDiscountQuantity rules and
mis-evaluates removed and conditional rules.

## Invoice reconciliation

### Billing imports

An OpenAI, Anthropic, Bedrock, Vertex AI or Azure OpenAI connection gains a
billing import at `PUT /api/v1/providers/{provider_id}/billing-import` with
`{enabled, scope, credential}`. The billing credential is sealed under purpose
`billing_credential` and is separate from the inference credential. It is
required on create, omitting it keeps the stored credential, and `null` is
rejected. Omitting `scope` on update retains the existing scope. Omitting
`enabled` defaults to true even on update, so send `false` to keep a disabled
import disabled. For a conditional `PUT`, send the provider's ETag on creation
and the import's ETag on update.

`GET` returns the import and its status, including the latest
contiguous covered date range, last error and applied source revision. Older
covered days may remain outside that range. `POST .../run` schedules an enabled
import immediately and returns HTTP 202. A disabled import returns
`409 billing_import_disabled`. `DELETE` removes the import and sealed credential while keeping
imported costs and coverage available for historical reconciliation. Changing
the source or scope clears the current import's coverage status, while
previously imported days remain available for reconciliation until a later
import replaces them or retention purges them.

Amounts retain the source currency, and reconciliation does not convert
currencies. Imports from connections with overlapping account, project,
workspace, linked-account or subscription scopes can count the same invoice
costs twice. Choose non-overlapping scopes when combining connections.

For OpenAI and Anthropic, use a vendor admin key. Scope is
`{"project_ids": ["proj_..."]}` for OpenAI or
`{"workspace_ids": ["wrkspc_...", "default"]}` for Anthropic. Each list can
contain up to 100 entries and `{}` imports the whole organization. OpenAI
amounts come from its organization costs endpoint, and Anthropic amounts come
from its organization cost report.

For Bedrock, configure a legacy AWS Cost and Usage Report with hourly time
granularity, CSV format, GZIP or ZIP compression and **create new report
versions** enabled. Include resource IDs and deliver the report to S3. Set
`scope` to
`{"payer_account_id":"123456789012", "bucket":"billing-bucket", "report_prefix":"prefix/report-name", "region":"us-east-1"}`.
The prefix includes the report name and is relative to the bucket. Optionally provide
`"linked_account_ids":["123456789013"]` to limit the import to up to 100 linked
accounts. Without that list all linked accounts in the payer's report are
included. Keep scopes disjoint when multiple providers use the same payer,
since overlapping imports each record the same matching costs.

Use a dedicated billing identity with `s3:ListBucket` on the bucket limited to
the report prefix and `s3:GetObject` on objects under that prefix. Grant any
KMS decrypt permission required by the bucket's encryption key. Supply
`{"auth_mode":"static", "access_key_id":"...", "secret_access_key":"..."}`
as the billing credential, adding `session_token` for temporary credentials,
or `{"auth_mode":"workload"}` to use the workload's AWS credential chain.
The workload chain uses the bounded AWS metadata transport, while S3 access
uses the connection's normal network and egress policy. A web identity token is
exchanged only with the default STS endpoint for the report's region, and
configured endpoint URLs such as `AWS_ENDPOINT_URL_STS` are ignored for that
exchange. The import reads only Bedrock service rows, uses effective costs for
reserved and Savings Plan usage, and excludes commitment fees and negation
lines. It uses the assembly manifest and its S3 modification time as the
revision and ordering marker. Parquet exports and reports that overwrite
previous versions are not supported.

### Azure Cost Management setup

Create a Cost Management export for cost and usage details (amortized), with CSV
format and daily delivery of month-to-date costs to a Blob Storage container.
Each delivery must start on the first day of its billing month. Partitioned and
gzip exports are supported. Parquet, actual cost, usage-only and FOCUS exports
use different schemas and are not accepted. Management group exports do not
support amortized costs. The export must already exist and historical imports
are limited to deliveries still present in the container. Azure can deliver
prior month corrections during the first five days of the month
([Microsoft export documentation](https://learn.microsoft.com/en-us/azure/cost-management-billing/costs/tutorial-improved-exports)).

Grant the chosen identity Storage Blob Data Reader on the container or a
narrower appropriate scope. The billing connection uses its own storage
account endpoint and the provider connection's network and egress settings.
Use `azure_default` for an explicitly selected workload identity, or supply a
client secret for `azure_client_secret`. Both credentials are write-only. For
example, create the import with the following scope and workload credential,
replacing the values with your own:

```json
{
  "enabled": true,
  "scope": {
    "billing_scope": "/providers/Microsoft.Billing/billingAccounts/1234567",
    "export_name": "costs",
    "storage_account": "billingaccount",
    "container": "exports",
    "prefix": "billing",
    "subscription_ids": ["11111111-1111-4111-8111-111111111111"]
  },
  "credential": {"auth_mode": "azure_default"}
}
```

The `billing_scope` must match the export resource scope. `prefix` is the
export's storage directory and may be omitted. Omit `subscription_ids` to
include all subscriptions in that scope. A client-secret credential is
`{"auth_mode":"azure_client_secret","tenant_id":"...","client_id":"...","client_secret":"..."}`.
Choose disjoint subscription scopes when multiple providers share an export,
or their reported invoice totals overlap.

Azure imports only the documented Cognitive Services meter subcategories
Azure Open AI and Azure Open AI Reservation. Vendor meter names can change, so
review the export if expected charges are missing. Amounts use
`CostInBillingCurrency` from the amortized export. Non-tax credit and adjustment
rows are retained when the export assigns them to those meters. Account-wide
credits cannot be allocated to the meters. Tax and other Azure services are
excluded, so these amounts do not necessarily equal the final invoice. The
importer validates the export resource ID, manifest and part counts before
storing closed UTC days. Blob manifests have no documented completion status,
so a delivery that appears complete from its manifest can still be subject to
later correction. If no manifests are found at the configured location, the
import reports a response error and retries. See the
[Cost Management overview](https://learn.microsoft.com/en-us/azure/cost-management-billing/cost-management-billing-overview).

For Vertex AI, first enable the [detailed Cloud Billing export to BigQuery](https://cloud.google.com/billing/docs/how-to/export-data-bigquery-tables/detailed-usage).
Grant the billing principal `bigquery.jobs.create` in the query project and
`bigquery.tables.getData` on the export table. Set the required scope to the
Cloud Billing account ID, BigQuery project ID, dataset ID and detailed export
table ID. `project_ids` optionally limits the imported workloads. Keep scopes
disjoint across providers using the same export because overlapping imports
record the same matching costs more than once:

```json
{
  "billing_account_id": "012345-ABCDEF-012345",
  "bigquery_project_id": "billing-project",
  "dataset_id": "billing_export",
  "table_id": "gcp_billing_export_resource_v1_012345_ABCDEF_012345",
  "project_ids": ["workload-project"]
}
```

The credential is `{"auth_mode":"service_account","service_account":{...}}`
with the complete service account key JSON, or `{"auth_mode":"adc"}` to
explicitly use the worker's application default credentials. The credential is
sealed and is never returned by the API. Configuration promotion passes the
same JSON object serialized as the value of the billing credential's secret
binding. Keep this binding out of the configuration document itself.

The Google query selects the Vertex AI [billing service ID](https://cloud.google.com/billing/docs/how-to/budgets-spend-caps)
`C7E2-9256-1C43` and sums costs by UTC usage day, service, SKU and currency.
Regular charges, adjustments and credit types have separate line items.
Corrections stay on the original usage day even when their invoice month is
later. Google stores detailed export costs and credits as FLOAT. The query
converts each value through its decimal string representation to BIGNUMERIC
before summing and the importer keeps the returned decimal without converting
it through a Go float. This cannot recover precision already lost in the source
FLOAT.

The importer queries retained billing periods and records the export watermark
with each period. It revisits retained historical periods alongside the current
and previous periods, and replaces a covered day only with an equal or newer
watermark. The watermark covers the configured account and projects, starts at
the beginning of the queried period and includes later arrivals. A day is
covered only when the export contains activity for the configured account and
projects on that UTC day, across any service, and the day closed before the
watermark. An evidenced day with no Vertex charges is covered zero. Days
without scope activity remain not imported. Each applied import of a period
replaces every covered day in its queried range, so a day the result no longer
evidences returns to not imported, including a day imported under an earlier
source or scope. Google exports can begin after historical usage, contain gaps
or arrive late. Activity and a watermark provide evidence of coverage, while
not guaranteeing that the export contained every historical cost.

### Importer

The `billing_import` worker waits 60 seconds between passes. Each pass has a
two-minute budget and claims up to ten due imports, one at a time under a
ten-minute lease. The worker fetches through the
connection's egress-validated client with a 30-second
request timeout. OpenAI and Anthropic imports cover closed UTC days only. The
first covers the 30 days before today, and later imports refresh the last 7 so
vendor restatements land. AWS imports cover closed UTC days within retention on
the first pass and refresh the current and previous billing periods on later
passes. Incomplete historical periods are retried until covered. A delivery
covers only days closed before its manifest was written, and gaps remain
unimported. AWS uses unblended cost for ordinary and other included rows,
reservation effective cost for `DiscountedUsage`, and Savings Plan effective
cost for `SavingsPlanCoveredUsage`. It excludes tax, commitment fees and
negations. AWS reads have a 45-second deadline and cumulative compressed and
expanded byte, row and aggregation limits. Azure searches retained billing
periods on the first pass, then refreshes the current and previous periods and
retries missing or incomplete historical periods. A run covers only days closed
before it was submitted, and gaps remain unimported. Newer complete runs
replace their period's totals, and older runs cannot overwrite them. Azure
keeps service-scoped credits and adjustments present in the export separate
from usage and excludes taxes. Azure streams up to 200 CSV parts, 128 MiB
compressed and 512 MiB expanded per pass, with two million rows, 100,000
aggregates and a one-minute import budget. Each day's returned line items are
summed per `(day, line_item, currency)` and replace the stored rows. A returned
bucket with no results records an invoiced zero. On success the import
schedules one hour out. When AWS or Azure reaches the pass budget after
completing a period, it continues the remaining periods on the next worker
scan. An individual period that exceeds the limits still fails and backs off.
Google schedules the next worker scan after a successful pass while retained
historical periods have not yet been queried, and returns to hourly refresh
once they have all been visited. On failure `last_error_code` records
`credential`, `status`, `network`, `timeout`, `response` or `endpoint`, and the
retry backs off from five minutes to one hour. Rows older than
`retention.usage_days` are purged in bounded batches and their coverage is
cleared. If retention later increases, AWS and Azure imports retry the newly
uncovered historical periods. Google revisits retained billing periods in
rotation, including newly retained periods and days without scope evidence.

Google uses the fixed BigQuery endpoint through the same connection egress
policy, with a 1 GiB maximum bytes billed per query, a 20-second job timeout, a
45-second import budget and a maximum of 200,000 aggregate rows per query. A
pass submits at most three queries, for a maximum of 3 GiB billed, and rotates
their order so a slow period does not starve other periods. A failed query or
an incomplete result does not replace that period's invoice rows. Token
exchanges use the configured connection proxy while validating the Google
authentication destination without provider address or HTTP exceptions in
[strict mode](configuration.md#provider-egress-policy). Workload credentials
are used only when ADC is explicitly selected.

For both invoiced costs and reconciliation, supply `start` and `end` as UTC
dates in `YYYY-MM-DD` format. The interval includes `start`, excludes `end`
and must span 1 to 93 days.

`GET /api/v1/providers/{provider_id}/invoiced-costs?start=...&end=...` lists
stored line items (`day`, `line_item`, `currency`, `amount`, `source`,
`fetched_at`) with `read` authority and access to the provider.

### Reconciliation report

`GET /api/v1/usage/reconciliation?start=...&end=...[&provider_id=]` requires
`usage` authority. It reports visible providers with current or retained
billing import data. Each row covers a UTC day with import coverage, invoice
lines or usage records. A provider filter with no matching visible import
history returns HTTP 404.

| Field | Meaning |
| --- | --- |
| `attributed_cost` | `estimated_cost` plus allocated commitment for the day's billable attempts. |
| `invoiced_cost` | Imported line-item total for a covered day with one invoice currency, or null when the day has mixed currencies or no coverage. A covered day with no costs has value `0`. |
| `invoiced_currency` | Comma-joined invoice currency codes for the day's imported line items, or null when the day has no invoiced rows. |
| `capture_rate` | `attributed / invoiced` to six decimals, or null with `capture_rate_unavailable_reason` (`not_imported`, `zero_invoice`, `currency_mismatch`). |
| `priced_attempts`, `unpriced_attempts`, `incomplete_attempts` | Billable attempt counts, where `unpriced_share` is `unpriced / (priced + unpriced)`. |
| `excluded_caller_attempts` | Billable attempts excluded for caller-paid or budget-exempt status. |
| `provisional` | True within two days of today, when no applicable import success exists, or when it was before 30 hours after the day began. |
| `import` | The import's `last_success_at` and `last_error_code`, or null after deletion. |

For a covered day, `provisional` uses that day's last successful import. For an
uncovered day, it uses the import's latest success, if any. A non-provisional
result does not establish coverage. Uncovered days have a null `invoiced_cost`
and a `capture_rate_unavailable_reason` of `not_imported`.

Totals per provider add `attributed_cost` (whole range),
`attributed_cost_covered` (covered days only, the numerator `capture_rate`
uses), `invoiced_cost`, `capture_rate` and `unpriced_share`. The invoice total
is null when the range has no coverage or includes a currency other than the
report currency. Caller-paid and budget-exempt attempts are excluded from
attributed cost. Hourly rollups keep the excluded attempt count and
approximate priced and incomplete attempt counts. A retry can put the request
marker and its spend in different hourly buckets. Reconciliation uses positive
cost or commitment weight as additional pricing evidence for the provider's
UTC day, without adding the same evidence twice.

The exporter exposes the process-local `olp_billing_imports_total{provider,outcome}`
counter. The `olp_billing_capture_rate{provider}` gauge covers the seven UTC
days immediately before today. It appears only when an enabled import covers
that entire window and its invoice total is nonzero in the installation
currency, with no other currencies present.

### Promotion and fixtures

A provider entry carries `billing_import` (`enabled`, `scope`, `credential_ref`
set to `<provider name>/billing`) in [configuration promotion](automation.md#configuration-promotion),
binding its source-specific credential through `secret_bindings` and deleting
the import when omitted. The OpenAI and Anthropic fixtures in
[billing test data](../../internal/usage/billing/source/testdata/README.md) follow documented response shapes, and the
billing integration test builds Cost and Usage Report deliveries from the
documented AWS [report versions](https://docs.aws.amazon.com/cur/latest/userguide/understanding-report-versions.html),
[latest report locations](https://docs.aws.amazon.com/cur/latest/userguide/view-latest-cur.html),
[identity columns](https://docs.aws.amazon.com/cur/latest/userguide/identity-columns.html)
and [line item columns](https://docs.aws.amazon.com/cur/latest/userguide/Lineitem-columns.html),
reviewed October 31, 2026. Neither has been qualified against live billing
accounts.
