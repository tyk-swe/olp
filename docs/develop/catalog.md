# Reference catalog

The reference catalog is a signed document containing model facts and list
prices transcribed from vendor documentation. Every release embeds it in the
`olp` binary and publishes it beside the release. The catalog serves as advisory
input to three workflows. Accounting prices only against published revisions,
and pricing reads the catalog through a
[catalog pricing source](../operate/operations.md#accounting-delivery-and-shutdown).
When pricing is empty and `OLP_PRICING_AUTO_SEED_CATALOG` is `true` (the
default), startup in `all`, `control`, or `worker` mode automatically seeds the
bundled signed reference catalog as a system-attributed (`created_by: null`)
pricing source, snapshot, and Revision 1 with daily scheduled refresh and
`auto_publish` enabled. Operators can also review and publish snapshots
manually, configure scheduled refreshes (`sync_interval_seconds`) with optional
`auto_publish`, and monitor read-only `last_sync_at`, `last_sync_status`,
`last_sync_error`, and `next_sync_at` fields. Discovery offers its facts beside
discovered models, and accepting them stores operator model facts tagged
`catalog@<sha256>` while still requiring certification. Route editing warns
about targets whose model the vendor has deprecated or is retiring. Nothing in
the catalog certifies a model or prices an attempt without a published revision.

## Format

The document is limited to 8 MiB and uses `openllmproxy.dev/catalog/v2`, defined by
[`internal/providers/catalog/schema.json`](../../internal/providers/catalog/schema.json).

| Member | Contents |
| --- | --- |
| `published_at` | Orders catalogs so a refresh never accepts an older one. |
| `currency` | The currency of every price. |
| `estimation` | Positive decimal factors for `anthropic`, `gemini` or `other`, with at most one entry per family. |
| `vendors[].id` | An OLP vendor identifier, as `GET /api/v1/provider-vendors` lists. |
| `vendors[].models[]` | The model identifier the vendor's API is sent, its aliases, an `organization/model` canonical identity, context and output limits, input and output modalities, documented capability hints, and documented deprecation and retirement dates. |
| `prices[]` | One price per operation. A [pricing revision](../operate/pricing.md#price-components) can include token, training, storage, cached token-hour and container session rates, media or search units, per-request and tool fees, input-token tiers, time windows and a batch multiplier. |
| `unrepresentable[]` | Every vendor charge component that OLP cannot yet price, named in the vendor's own terms. The vocabulary is closed and never names a component that a price can carry. |
| `provenance` | On every model, price, lifecycle and factor, records the HTTPS page it was transcribed from and when it was observed. |

Each `unrepresentable[].component` value names one of the structures below.

| Component | The vendor structure OLP cannot price |
| --- | --- |
| `ambiguous` | The vendor's figures contradict each other or the model's other rates. |
| `batch_rates` | Batch prices a batch multiplier does not express or does not demonstrably cover. |
| `cache_storage` | Storage charges that a flat rate per million cached token-hours cannot express. |
| `conditions` | Rates or fees that apply only under conditions usage does not record. |
| `free_allowance` | Free quotas, trials or credits. |
| `holiday_calendar` | Rates that change on public holidays. |
| `media_units` | Media pricing by resolution, duration or quality beyond one unit price. |
| `minimum_charge` | Minimum billed quantities. |
| `plan_pricing` | Rates that depend on a subscription plan. |
| `prepaid_credits` | Prepaid packs or credit currencies. |
| `promotion` | Time-limited prices and their scheduled change. |
| `regional_uplift` | Rates that differ by region, endpoint or data residency. |
| `service_tier` | Rates of other service tiers such as priority, flex or reserved. |
| `thinking_mode` | Separate rates for reasoning or thinking output. |
| `tool_usage` | Server-side tool charges not billed per metered invocation. |
| `unpublished_rates` | Rates a vendor names but does not publish. |
| `video_input` | Video input rates distinct from image input, because video tokens are metered as image shares. |

Every model needs a price. Prices are non-negative decimal strings with up to
12 digits on each side of the decimal point and no redundant zeros. A
`tool_calls` map holds 1 to 16 fees. Each tool name starts with an ASCII
letter or digit and allows up to 128 characters in total, including letters,
digits, periods, underscores, colons and hyphens.
Cached text input and cache writes require a base input rate. The catalog
accepts cached audio input, cached image input, cache storage or a batch
multiplier on its own. Tiers must use the same per-million rates as their entry,
with positive thresholds in strictly increasing order. Time windows cannot
overlap on a shared day. Identifiers and aliases must be unique within a vendor.
Observation dates cannot be later than publication.

Vendor documents write thresholds inconsistently. A `K` a vendor writes is read
as 1,024 for Alibaba Cloud (DashScope), BytePlus and MiniMax, whose exact
figures and reseller figures use binary multiples. It is read as 1,000
elsewhere. "Reaches" or "at least" thresholds transcribe as one less than the
stated count because a tier applies above its threshold.

## Canonical form and signature

A signature covers the exact bytes of the document, so anyone can verify it
without reproducing an encoding. The canonical form is two-space indented JSON
with a trailing newline, members in [Go declaration order](../../internal/providers/catalog/catalog.go),
sorted lists and times in UTC to the second. `make catalog` rewrites the catalog canonically, and CI
refuses one that is not.

The signature file beside the document, `catalog.json.sig`, holds one Ed25519
signature per signing key. The [reviewed plugin index](../use/plugins.md#reviewed-plugin-index)
has its own signature file. From the repository root, check the canonical
bytes and signatures of both embedded documents without rewriting either.

```sh
go run ./cmd/olpsign fmt -check internal/providers/catalog/catalog.json internal/plugins/index/index.json
go run ./cmd/olpsign verify internal/providers/catalog/catalog.json internal/plugins/index/index.json
```

These commands verify the signed documents. To check that a module built
from this checkout matches the newest indexed digest, also run the
[indexed plugin check](plugin-authoring.md#verify-an-indexed-plugin).

A development signature has this form.

```json
{
  "signatures": [
    { "key_id": "dev-2026a", "signature": "<base64>" }
  ]
}
```

Verification ignores keys the binary does not trust, requires at least one
trusted signature and checks every signature from a trusted key present in
the file. The `all`, `gateway`, `control` and `worker` modes fail startup if
the embedded catalog fails verification. The same check runs in `olp doctor`.

## Signing keys

Two kinds of key verify catalogs. The development key (`dev-2026a`) has its seed
committed in [`internal/platform/signing/devkey`](../../internal/platform/signing/devkey) and
protects nothing. It lets contributors and CI sign the catalog after an edit
with `make catalog-sign`, and only builds without the `release` build tag trust
it. Release keys live in `releaseKeys()` inside
[`internal/platform/signing/keys.go`](../../internal/platform/signing/keys.go), which already
commits `release-2026a`. Release builds (`-tags release`) trust only those keys.
The [release workflow](../../.github/workflows/release.yml) runs only on `v0.*`
tag pushes, signs both documents with the release key from `OLP_SIGNING_KEY`,
and verifies them with the `release` build tag before building the image. The
release includes `catalog.json`, `catalog.json.sig`, `catalog.schema.json`,
`plugin-index.json`, `plugin-index.json.sig` and the modules rebuilt from the
index. Manual pre-release rehearsals on branches run through the
[release rehearsal workflow](../../.github/workflows/release-rehearsal.yml),
which verifies the committed `dev-2026a` signatures, builds images without
`-tags release`, and never accesses `OLP_SIGNING_KEY`. Rehearsals push server and
runner images to GHCR with `rehearsal-<commit SHA>` tags for qualification.

The release workflow targets the `release` GitHub Actions environment in both
`candidate-build` and `promote`. Maintainers must provision this environment in
repository settings with:

- **Deployment branches and tags**: Selected branches and tags restricted to
  tags matching `v0.*` only.
- **Environment secrets**: `OLP_SIGNING_KEY` (the base64-encoded Ed25519 signing seed).
- **Environment variables**: `OLP_SIGNING_KEY_ID` (the signing key identifier,
  for example `release-2026a`).

Keep `OLP_SIGNING_KEY` and `OLP_SIGNING_KEY_ID` scoped only to the `release`
environment and delete any repository-level copies after migration. Maintainers
with repository admin permissions can provision the environment policies,
migrate the signing credentials without passing raw secret values as CLI
arguments, and verify the result with
`scripts/configure-github-environments.sh`:

```sh
./scripts/configure-github-environments.sh --apply
gh secret set OLP_SIGNING_KEY --env release
gh variable set OLP_SIGNING_KEY_ID --env release --body release-2026a
gh secret delete OLP_SIGNING_KEY
gh variable delete OLP_SIGNING_KEY_ID
./scripts/configure-github-environments.sh --check
```

`gh secret set OLP_SIGNING_KEY --env release` reads the secret interactively or
from standard input so the signing seed does not appear in shell history or
process lists. To generate a new release key, a maintainer runs
`go run ./cmd/olpsign keygen` offline, commits the public key to `releaseKeys()`
in `internal/platform/signing/keys.go`, and updates `OLP_SIGNING_KEY` and
`OLP_SIGNING_KEY_ID` in the `release` environment.

To rotate a release key, follow these steps.

1. Add the incoming key to `releaseKeys()` beside the outgoing one and release.
2. Sign with both keys. `olpsign sign` adds a signature and keeps the others, so
   installations trusting either key verify the same document.
3. After two minor releases, sign with the incoming key alone.
4. Remove the outgoing key in a later release.

If a key is compromised, remove it from `releaseKeys()`, sign with a new key and
release. Installations on older binaries keep trusting the compromised key until
they upgrade. Review sources with `auto_publish` enabled because a changed
snapshot can publish prices without a manual approval.

## Coverage

The catalog is a snapshot of published US-dollar prices for supported operations
across 32 vendor entries. Check the observation date on each price and compare
the model IDs with the ones available to your account. Those entries cover
OpenAI, Anthropic, the Gemini API, Vertex AI, Amazon Bedrock (including Amazon
Polly's engines), IBM watsonx.ai, Mistral, DeepSeek, Groq, xAI, Cohere (as the
two distinct vendor entries `cohere` and `cohere-native-v2`), Voyage, Cerebras,
Moonshot, Jina AI, ElevenLabs, Deepgram, AssemblyAI, Stability AI, Recraft,
Black Forest Labs, Runway, SambaNova, Nebius, Novita, Baseten, Alibaba Cloud
Model Studio (international), Z.ai, MiniMax, BytePlus ModelArk and Cloudflare
Workers AI. Each price is in the unit OLP meters for its operation, namely
tokens, images, seconds of audio or video, characters of speech input or search
units.

Other vendors are left to operator prices for the reasons below.

| Vendors | Reason |
| --- | --- |
| Azure OpenAI | Prices match by model, but an Azure provider calls a deployment the operator names. |
| OpenRouter, Together AI, Fireworks AI, DeepInfra, Hugging Face, Vercel AI Gateway | Aggregators whose large catalogs change daily and whose own model listings carry prices. |
| vLLM, Ollama, LM Studio, llama.cpp, Docker Model Runner, Infinity and custom endpoints | Self-hosted endpoints with no list price. |
| Amazon SageMaker AI, Databricks, Snowflake Cortex | Billed by instance, DBU or credit rather than by token. |
| Moonshot China, DashScope China, Zhipu, MiniMax China, Volcengine Ark, Scaleway, OVHcloud | Priced in yuan or euros while the catalog uses one currency, US dollars. |
| NVIDIA NIM, Featherless, Nscale | No public per-token list price because NVIDIA's hosted endpoints are a free trial, Featherless sells subscriptions, and Nscale shows prices only in its console. |
| Deepgram Aura voices | Each voice is its own model, `aura-2-{voice}-{language}`, billed per character of speech input, so operators configure unit pricing for the specific voices they enable instead of enumerating every voice in the catalog. |

## Maintenance

Prices and facts come only from each vendor's own pricing, model and deprecation
pages, never from aggregators. Check retirement dates separately for each host.
When a vendor keeps accepting an old ID and bills it at the replacement's rates,
list the old ID as an alias of the replacement so pricing still matches it.
The weekly drift workflow
(`.github/workflows/catalog-drift.yml`, running `cmd/catalogdrift`) compares the
catalog against live model listings for 9 vendors (`openai`, `anthropic`,
`google`, `mistral`, `groq`, `xai`, `deepseek`, `cerebras` and `moonshot`) while
still checking all 32 catalog vendors for past retirements and observations
older than 90 days. The remaining 23 catalog vendors appear in the report as
unchecked because no listing credentials are wired for them. The workflow opens
or updates a `catalog-drift` issue for human review, and corrections land as
reviewed pull requests that re-sign the catalog. See
[`cmd/catalogdrift/drift.go`](../../cmd/catalogdrift/drift.go).

The workflow targets the `catalog-drift` GitHub Actions environment. Maintainers
must provision this environment in repository settings with:

- **Deployment branches**: Selected branches restricted to `main` only.
- **Required reviewers**: None (`0`), so unattended Monday cron runs execute
  without manual approval.
- **Environment secrets**: `OLP_LIVE_OPENAI_API_KEY`,
  `OLP_LIVE_ANTHROPIC_API_KEY`, `OLP_LIVE_GEMINI_API_KEY`,
  `OLP_LIVE_MISTRAL_API_KEY`, `OLP_LIVE_GROQ_API_KEY`, `OLP_LIVE_XAI_API_KEY`,
  `OLP_LIVE_DEEPSEEK_API_KEY`, `OLP_LIVE_CEREBRAS_API_KEY` and
  `OLP_LIVE_MOONSHOT_API_KEY`.

To provision the `catalog-drift` environment, cancel any stale `waiting` or
`queued` `catalog-drift.yml` runs left behind by prior environment gates,
configure the nine vendor API key secrets interactively (or via standard input),
and verify the configuration:

```sh
./scripts/configure-github-environments.sh --apply --cancel-stale-runs
for name in \
  OLP_LIVE_OPENAI_API_KEY \
  OLP_LIVE_ANTHROPIC_API_KEY \
  OLP_LIVE_GEMINI_API_KEY \
  OLP_LIVE_MISTRAL_API_KEY \
  OLP_LIVE_GROQ_API_KEY \
  OLP_LIVE_XAI_API_KEY \
  OLP_LIVE_DEEPSEEK_API_KEY \
  OLP_LIVE_CEREBRAS_API_KEY \
  OLP_LIVE_MOONSHOT_API_KEY; do
  gh secret set "$name" --env catalog-drift
done
./scripts/configure-github-environments.sh --check
gh workflow run catalog-drift.yml
```

By default, `go run ./cmd/catalogdrift` fails fast with exit status `1` and an
error on `stderr` (writing nothing to `stdout`) when none of the vendor API key
environment variables are set. In CI, this halts the job before the
`Update the catalog-drift issue` step runs so missing or revoked credentials do
not overwrite the open drift issue. To run an offline retirement and 90-day
staleness check locally, unset the listing credentials and pass
`-allow-no-keys`. The flag permits an empty credential set but still queries any
vendor with a configured key. The workflow maps its `OLP_LIVE_*` secrets to
the [command's environment variables](../../cmd/catalogdrift/main.go), such as
`OPENAI_API_KEY` and `GEMINI_API_KEY`.

```sh
go run ./cmd/catalogdrift -allow-no-keys
```

## Calibration

No measured Anthropic or Gemini factor ships. Unmeasured families retain factor
`1` and heuristic provenance. Run `tests/fixtures/tokens/calibrate.py` against
the checked-in corpus and vendor count endpoints, then review ratios and publish
the upward-rounded factor through the signed catalog workflow. Record model,
endpoint, observation time, totals and source provenance. A measured factor is
neither per-request exactness nor live certification of other models. See
[Qualification](qualification.md#providers-and-token-estimates).
