# Behavioral validation

Tests run in three tiers, each with its own command and requirements. A test
belongs in the cheapest tier that can catch the failure it guards against.

| Command | Suite | Needs |
| --- | --- | --- |
| `make test-unit-go` | Go tests in the default build | Go with a C compiler |
| `make test-unit-console` | Vitest `unit` and `svelte` projects | pnpm workspace, Node.js |
| `make test-unit-scripts` | Node.js unit tests for repository scripts (`scripts/*.test.mjs`) | Node.js |
| `make test-integration` | `tests/integration` | Docker, Go with a C compiler |
| `make test-e2e-api` | `tests/e2e` | Docker, Go with a C compiler, Node.js, `jq` |
| `make test-e2e-browser` | `console/tests/e2e` | Docker, Go with a C compiler, `pnpm` and Node.js, Chromium, Python 3, `jq`, `curl` |

`make test-unit` runs all three unit suites in parallel, `make test-e2e` runs
both end-to-end suites, and `make test` runs every tier with the cheapest first.
`make check` runs contract freshness, indexed plugin digests, Go module tidiness, formatting, vet
and lint, console formatting, types and lint (failing on warnings), shell and Node.js script
lint (`make check-scripts`), then the unit tier. CI runs the suites
when the [CI path filter](../.github/workflows/ci.yml) selects code changes,
and runs all non-fuzz jobs on `merge_group` (`checks_requested`) and pushes to
`main`. Markdown-only pull requests outside `.github/` generally skip those
jobs. The `contracts_docs` filter runs `contracts` (including `make test-unit-scripts`)
for `docs/operate/deployment.md`. The `console_docs` filter runs `check-console`
and `test-unit-console` for `console/**/*.md` and `docs/use/console.md`.
Five filters run `test-unit-go` for documentation changes. They cover
`docs/operate/observability.md` and `deploy/helm/templates/monitoring.yaml`
(`metrics_docs`), `docs/use/guardrails.md` (`guardrails_docs`),
`docs/operate/configuration.md` (`config_docs`) and `docs/operate/operations.md`
(`operations_docs`). The `api_docs` filter covers `docs/develop/gateway.md`,
`docs/develop/security.md`, `docs/operate/automation.md`, `docs/use/access.md`,
`docs/use/agents.md`, `docs/use/caching.md`, `docs/use/compatibility.md` and
`docs/use/routing.md`.
The final `ci-gate` accepts jobs that succeeded or were skipped.

The service-backed targets start PostgreSQL 19 and Valkey with the
[development](../deploy/compose.dev.yaml) and [test](../deploy/compose.test.yaml)
Compose files. `make test` shares one disposable stack across integration and
end-to-end runs. The browser journeys use a separate database. The standalone
targets start their own stack.

`make check-contracts` generates temporary outputs and compares all tracked
management, guardrail and inference artifacts, including the combined
`management/management.json`, with the working tree. It accepts correct
uncommitted generated changes and reports files that are stale, edited by hand or
missing with an instruction to run `make api`. `make check-console` regenerates
ignored console types before validating them. Checks may write ignored caches and
build metadata, but they do not rewrite tracked files.

## Timeouts and isolation

Go suites run with `-count=1`, so cached results never hide failures, and with
`-shuffle=on`, so a test that leans on another test's leftovers fails early.

Test runners (`go test -timeout`, Vitest `testTimeout` and `hookTimeout`,
Playwright `timeout`) and CI jobs (`timeout-minutes`) carry generous timeouts
solely to abort hung runs. Those values are hang guards rather than recommended
or acceptable normal runtimes, and fast tests remain strongly preferred. Keep
tests in the cheapest tier that catches the failure, run them in parallel on
isolated state, and avoid unnecessary sleeps or slow polling.

## Unit tier

The unit tier needs no containers, services, network, or provider accounts, so a
test of code that calls an outside service such as Vault scripts that service.
Membership is automatic. Every Go `_test.go` file in the default build runs, and
every file matched by the Vitest `unit` and `svelte` projects runs. Console
tests need the generated API types. `make test-unit-console` creates them, and
`pnpm --dir console api:generate` does the same before a direct Vitest run.

A Go unit test is a `_test.go` file beside the code it covers, named for that
file or for the behavior. This includes public packages such as `management/`
and `plugin/` as well as `cmd/`, `tests/harness/` and `internal/`.

In the console, a pure logic test is `*.test.ts` and runs in the Node `unit`
project, and a reactive Svelte component test is `*.svelte.test.ts` and runs in
the jsdom `svelte` project. Both sit beside their code under `console/src`, and
shared helpers in `console/tests/unit/support/` are imported via `#test/*`.

Repository script unit tests run via `make test-unit-scripts`, which executes
`node --test scripts/*.test.mjs` alongside the Go and
console suites during `make test-unit` (and in the CI `contracts` job).

### Go fuzzing

`make test-unit-go` replays seed inputs and saved failures. Active fuzzing runs
separately with `make test-fuzz` and in CI only on pushes to `main`. Each target
gets 10 seconds by default. Use `FUZZTIME=1m make test-fuzz` to change that
budget. The runner discovers untagged fuzz targets in each package listed in
[`scripts/test-fuzz.sh`](../scripts/test-fuzz.sh). Add new packages there.

To fuzz one target, run

```sh
go test -run '^$' -fuzz '^FuzzObjectReadsWhatTheDecoderReads$' -fuzztime=10s ./internal/domain/protocols
```

Go saves a failing input under the package's `testdata/fuzz/<target>/<hash>`.
For a CI failure, extract the `fuzz-reproducers` artifact at the repository
root. Replay the input with `go test -run '<target>/<hash>' ./path/to/package`
using the target and hash from the failure log.

## Integration tier

`make test-integration` runs `tests/integration` behind the `integration` build
tag against disposable PostgreSQL and Valkey containers. Tests call project
packages in process, so this is the tier for behavior that only a real
database or a real Valkey can decide.

A test goes in `tests/integration/<area>_test.go`, named for the behavior area it
covers. An area with more than one file names them `<area>_<part>_test.go`, as
`providers_test.go` and `providers_grants_test.go` do. Search the directory for
the behavior before you add a file. Write contention, duplicate submissions,
authorization races and lock deadlines run in `management_writes_test.go`.
`runtime_changes_test.go` checks that publication can proceed during an authority
edit and that a rejected release stays pending for retry. `routes_test.go` checks
rollback after publication fails. `usage_test.go` covers concurrent redelivery
and regional stream gaps. Health probe tests sit with
workflows in `gateway_workflows_test.go`.

`tests/harness` gives every test its own state. `harness.Database` clones a
migrated template database, so a test pays for a copy instead of every
migration, and `harness.EmptyDatabase` hands migration tests a blank one.
`harness.Valkey` opens a client, and each test works under its own key
namespace. `harness.StartProcess` runs the built binary on free ports and
`harness.Service` drives it over HTTP, which `tests/e2e` and
`tests/qualification` share.

## End-to-end tier

`make test-e2e-api` runs `tests/e2e` behind the `e2e` build tag. It builds the
real `olp` binary and drives it over HTTP, so requests cross the same
composition a deployment runs. Each test starts its own process on its own
database and ports, and provider calls go to the scripted vendor in
`tests/harness/vendor`.

A journey through one flow is `tests/e2e/<flow>_journey_test.go`, and a check of
one behavior that needs the running binary is `<behavior>_test.go`. Some files
collect tests by what they cross. [Gateway journeys](e2e/journey_test.go) cover
route publication through usage settlement, playground streaming and shutdown
of a split gateway during a diagnostic failure. [Startup tests](e2e/harness_test.go)
cover a blocked initial refresh and port collision retries.
[Management writes](e2e/management_writes_test.go) cover concurrent publication,
key creation replay and notification rule validation. The
[management sweeps](e2e/sweep_test.go) check secured reads and cross-project
isolation and run the guardrail and configuration promotion journeys.
[Runtime role tests](e2e/runtime_role_test.go) cover restricted database grants
and epoch recovery without Valkey.

`make test-e2e-browser` generates the console API types, builds the console,
starts one `olp all` that serves it, and runs the Playwright journeys in
`console/tests/e2e` in Chromium. The
`setup` project is the first journey. It creates the owner through first-run
setup, connects and activates a provider, publishes a route, and saves the
signed-in session. It lives in `setup.ts`, and every other journey goes in a
`<flow>.spec.ts` file beside it. The journeys run in parallel and reuse the
session by default. [API key tests](../console/tests/e2e/api-key.spec.ts) issue a key,
call the published route and inspect usage and request details.
[Playground tests](../console/tests/e2e/playground.spec.ts) check unary and
streamed answers and token counts. [Sign-in tests](../console/tests/e2e/sign-in.spec.ts)
start with a fresh browser context to check the return to a protected page
and the persistence of a signed-out theme choice. Journeys create their state
through the console.

`make setup` installs the browser, and
`pnpm --dir console exec playwright install chromium` does the same on its own.
CI installs the headless shell and its system dependencies with
`pnpm --dir console exec playwright install --with-deps --only-shell chromium`.
A failed journey leaves a trace under `console/test-results`, and CI uploads it.

## Qualification lanes

`make qualify-code` runs the fixture lanes in `tests/qualification` against
disposable PostgreSQL and Valkey containers. It uses the `qualification` build
tag through `scripts/qualification.sh`. Install the
[pinned clients](../docs/develop/qualification.md#code-mode-qualification)
and put them on `PATH` before running the target.

These lanes run outside the three pre-merge tiers and are the only exception
to the defect rule below. The release workflow requires `make qualify-code`
to pass before promotion. See what the lanes establish in
[qualification](../docs/develop/qualification.md#code-mode-qualification).

The lanes are also the one stated exception to the rule that a test fails only
when project code changes. Each fixture lane runs an installed third-party
client in an isolated network namespace against the scripted upstream and
records the client version. A missing or failing client reports `no_signal`
and fails the run. Fixture results do not establish live vendor behavior.

## Test rules

A test asserts behavior, never structure or implementation. It must fail
when the feature breaks or is removed, and keep passing through any
refactor that preserves behavior. Break the code once while writing the test
and watch it fail. A test must only fail when project code
changes. Never pin a fact the project does not own as a literal or as a
must-be-absent assertion. Assert the invariant our code guarantees instead.
When an outside fact is truly load-bearing, cite its source and observation
date next to the assertion. Protocol fixtures, signed catalog data with
enforced provenance, and the token oracle fixtures are conformance evidence
under this exception.

Placement follows cost. A test that needs no service is a unit test and sits
beside its code. A test whose answer depends on PostgreSQL or Valkey is an
integration test. A test goes end to end only when the composition is the
behavior, such as process startup, a request crossing HTTP and authentication,
or a screen an operator uses. One journey per flow is enough, and the cases of
that flow belong in a cheaper tier.

A bug fix extends the existing mapped test file for the code it touches, with
one focused regression test that fails without the fix. Create a new test file
only for a new feature that has no mapped test yet, and follow the naming
convention of the directory.

Tests share no state. Every top-level integration and end-to-end test calls
`t.Parallel()` and works on its own database, key namespace, process and ports,
and browser journeys create records under their own names and restore any
installation-wide setting they mutate. A test that passes only alone or only in
one order is a defect.

Keep tests fast by placing them in the cheapest tier, keeping each tier lean,
and avoiding unnecessary sleeps or slow polling. Go tests must run in the
default build or one of the `integration` and `e2e` suites. Console tests must
run in a Vitest project or in `console/tests/e2e`. The release workflow runs
the separate qualification lanes with `make qualify-code`.
A shallow test that cannot fail gets rewritten as a
behavior test or deleted. No signal beats false signal.

## What has no signal

Client and SDK compatibility outside the qualification lanes, benchmarks,
live-provider checks, backup and restore, race detection, and console rendering
beyond the retained Vitest files and the browser journeys have no automated
signal. Release image qualification runs the image mode, service, and Compose
smokes and the vulnerability scan through `scripts/qualify-image.sh`.

## Focused runs

Use `make check-go`, `make check-console`, `make check-contracts`, or
`make check-scripts` for focused static validation. Helm
(`scripts/check-helm.sh`), Dockerfile (`make check-dockerfiles`), dependency (`scripts/check-dependencies.sh`),
workflow, and release checks run separately in CI.

Run one package, file or test directly while iterating. Unit tests run with
`go test -count=1 ./internal/gateway/...` or
`pnpm --dir console test --project unit src/lib/features/usage/pricing/priceEntry.test.ts`.
The service-backed scripts pass extra arguments to their runner, as in
`./scripts/test-integration.sh -run TestSCIM -v`,
`./scripts/test-e2e.sh api -run TestPublishedRoute -v`, and
`./scripts/test-e2e.sh browser playground.spec.ts`. Focused `.only` tests must never
land.

Authorization changes surface as diffs to
`internal/access/testdata/authorization.golden.json`, which records the
callers every management route admits, derived from the contract and the
policy, and is maintained by hand. Review such a diff as a security change.

### Architecture and performance checks

Use `go list -deps ./internal/routing` to check the production graph without
test imports. Check each gateway owner with
`go list -deps ./internal/gateway/pinned` or the corresponding package name.
See the [package boundaries](../docs/develop/architecture.md#structure-conventions).

Run focused race checks with
`go test -race ./internal/access ./internal/release ./internal/routing ./internal/gateway/...`.
For the database races, use
`GOFLAGS=-race ./scripts/test-integration.sh -run 'Test(PublishingDoesNotWait|Concurrent|RevocationPrecedes|CrossedPermission|WriteLockTimeout|RejectedPublication|RegionalStream)'`.

Use the same toolchain, host and benchmark inputs on both revisions. For
example, run the following command from the repository root.

```sh
go test -p=1 -run '^$' -bench '^Benchmark(CompileKeyPolicies|GuardrailSnapshot|ApplySorted|ApplyMessageEdit|PriceCost|CostBound|UnaryRequest)$' \
  -benchmem -count=6 ./internal/guardrails ./internal/routing ./internal/domain/oif \
  ./internal/usage/rates ./internal/gateway/kernel
```

| Benchmark | What it measures |
| --- | --- |
| `CompileKeyPolicies` | Compile 2,000 key attachments across one or 100 projects. Check bytes per operation as the project count grows. |
| `GuardrailSnapshot` | Compile ten routes with 1,000 or 2,000 key attachments. |
| `ApplySorted`, `ApplyMessageEdit` | Replace a model in a wide object or edit one field in a 1,000-message conversation. |
| `PriceCost`, `CostBound` | Settle observed token shares or estimate the pre-dispatch cost bound. |
| `UnaryRequest` | Serve one request against the local fixture provider. |

Compare latency, allocated bytes and allocations per operation. For contention, hold
a project row, wait for a write to block on it, and measure a second project
edit while holding the first row for the same interval on both revisions.
For refresh, count bytes read from a dedicated PostgreSQL connection after the
first successful install and a warm-up poll. Compare unchanged polls and a
new release of the same size. Keep these observations out of pass criteria.

Use the [coordinated upgrade procedure](../docs/operate/deployment.md#upgrade-an-existing-release)
to check a populated database with both binaries. Exercise split modes and
`all`, a replay of a prior management write, an existing key and a new release.

## Retained fixtures

The [recorded client requests](fixtures/clients/README.md) replay in the
protocol unit tests. They exercise the codec against the fixture vendor
without installing a coding client or reaching a live provider.

The language-neutral corpus under `tests/fixtures` (embedded via
`tests/fixtures/fixtures.go` and `tests/fixtures/fidelity/fixtures.go`) stays as
reference data for the routing, stream, batch reader, protocol fidelity, vendor
batch and job payloads (`tests/fixtures/vendors`), and token tests. The
comparator in `tests/fidelity` stays because the protocol tests use it. Neither
is a test suite on its own.

`tests/fixtures/tokens` holds the ground truth for the token estimator in
`internal/domain/operations/tokenization/estimate`. Run `generate.py` with the
Python 3.15 interpreter selected by `uv`. Its Unicode tables determine which
characters the seeded generator can pick. The generator runs offline and
a clean rerun leaves no diff. When updating tiktoken, check the Unicode version
of its regex engine against the assigned characters in
[`classes.go`](../internal/domain/operations/tokenization/estimate/classes.go).
`calibrate.py` is a manual calibration helper for
measuring vendor token-estimation ratios into the reference catalog.

```sh
uv sync --project tests/fixtures/tokens --frozen
uv run --project tests/fixtures/tokens --frozen python tests/fixtures/tokens/generate.py
```
