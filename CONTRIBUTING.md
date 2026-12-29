# Contributing

Use the toolchain selected by [go.mod](go.mod) (Go 1.27.5), [`.nvmrc`](.nvmrc)
(Node.js 26) and the [workspace package manager](package.json) (pnpm 12.30.1).
The declared minimums are Go 1.27.0, Node.js 22.22.2 and pnpm 10.26.0.
Go builds and checks also need a C compiler, linker and glibc development
headers. Release platforms are native Linux amd64 and arm64. macOS and musl
are unqualified.

Run commands from the repository root. The development stack uses Docker
Compose and Python 3. Dependency, end-to-end and image scripts use `jq` and
`curl`, and `make check` / `make check-scripts` require `shellcheck` on `PATH` and workspace dependencies installed (`make setup` or `pnpm install --frozen-lockfile`).
[Backup and restore](docs/operate/operations.md#backup-and-restore)
use PostgreSQL 19 clients for the bundled database. Code-mode fixture
qualification also needs [the sandbox and pinned clients](docs/develop/qualification.md#code-mode-qualification).

| Command | Purpose |
| --- | --- |
| `make setup` | Install modules, the pnpm workspace, the Playwright browser, a local Air watcher and Git hooks, then generate contracts |
| `make hooks` | Configure Git (`core.hooksPath`) to run the versioned hooks in `.githooks/` |
| `make dev` | Start this checkout's services, automatically reloaded Go and Vite |
| `make check` | Check contract freshness, Go, console, scripts, and the unit tier without rewriting tracked files |
| `make check-go` | Check indexed plugin digests, Go module tidiness, formatting, vet, and static analysis |
| `make check-console` | Generate ignored console types, then check formatting, Svelte/TypeScript types, and ESLint (fails on warnings) |
| `make check-contracts` | Compare all tracked contracts with temporary generated outputs |
| `make check-dockerfiles` | Lint `deploy/Dockerfile` and `deploy/Dockerfile.runner` with `hadolint` and `docker buildx build --check` (requires Docker) |
| `make check-scripts` | Run `shellcheck -x` on `.sh` files under `scripts/` and hooks under `.githooks/`, plus Prettier and ESLint on `scripts/**/*.mjs` |
| `make test` | Every test tier with the cheapest first, in [tests/README.md](tests/README.md) |
| `make test-unit` | Go, console, and script unit tests, which need no services, in [tests/README.md](tests/README.md#unit-tier) |
| `make test-integration` | Tests against PostgreSQL and Valkey in disposable Docker containers, in [tests/README.md](tests/README.md#integration-tier) |
| `make test-e2e` | API journeys against the real binary and browser journeys against the built console, in [tests/README.md](tests/README.md#end-to-end-tier) |
| `make test-fuzz` | Generate inputs for each [Go fuzz target](tests/README.md#go-fuzzing) for 10 seconds by default |
| `make qualify-code` | Code mode fixture qualification lanes (release gate) in disposable Docker containers, in [tests/README.md](tests/README.md#qualification-lanes) |
| `make api` | Generate Go and TypeScript types without building the gateway |
| `make build` | Build the versioned `.local/bin/olp`, the provider runner and separate `console/build` assets |
| `make build-go` | Build the native Go binary from generated contracts |
| `make build-runner` | Build the optional Linux provider runner at `.local/bin/olp-runner` |
| `make catalog` | Rewrite the reference catalog and plugin index in canonical form |
| `make catalog-sign` | Sign the reference catalog and plugin index with the development key |
| `make fmt` | Format Go, console, and root script source |
| `make dev-stop` | Stop this checkout's development containers and preserve data |
| `make dev-reset` | Delete this checkout's development containers and volumes, preserving local secrets |
| `make trim-go-cache` | Trim the local Go build cache if the last check was at least an hour ago |

`make help` groups targets into four sections, covering Everyday commands,
Focused checks, Tests, and Services and maintenance. Run `make setup` after
cloning or changing dependencies or the watcher version. `make setup` also runs
`make hooks` to point `git config core.hooksPath` at `.githooks`, enabling the
versioned `.githooks/pre-commit` hook automatically. `make dev` and
`make build` consume prepared contracts without reinstalling dependencies or
regenerating tracked files. After editing an API schema or generator, run
`make api` explicitly.

Local Make targets that compile Go run `make trim-go-cache` automatically.
At most once an hour across checkouts, it removes the least recently used
build outputs until the cache reported by `go env GOCACHE` uses about 20 GiB
or less. That cache can include builds from other projects. Entries with a
modification time in the last three hours stay even if the cache is over
budget. This protects two hours of recent use because Go updates those times
at most once an hour. Cleanup skips CI and caches managed by `GOCACHEPROG`.
It leaves downloaded modules and fuzz data alone.

CI runs `check-go`, `check-console`, `check-scripts`, `test-unit-go`,
`test-unit-console`, `test-integration`, `test-e2e-api`, `test-e2e-browser`,
`contracts`, `helm`, `dockerfiles`, `workflows`, `dependencies`, and `build`,
each gated on the paths a pull request touches. `merge_group`
(`checks_requested`) runs all non-fuzz jobs, and pushes to `main` also run
`test-fuzz`. The `ci-gate` job fails when any of
them fails or is cancelled and accepts the ones that were skipped, so it is the
single check to require on `main`.

Markdown-only PRs outside `.github/` generally skip the code jobs.
The `contracts_docs` filter runs `contracts` (including `make test-unit-scripts`)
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
Check links, examples and the documented workflow directly. CI runs Helm,
Dockerfile, dependency, workflow and release checks separately from `make check`.
Contract generation is reproducible.
The fragments in `management/openapi/` are the source of the management
contract. Update them alongside handlers and regenerate with `make api`, as
[Contract fragments](docs/develop/management.md#contract-fragments) describes.
Never edit `management/management.json` or generated Go or TypeScript files by
hand.

## Local development

The [development stack](deploy/compose.dev.yaml) uses PostgreSQL 19 and two
Valkey services. Before reusing a data volume created with an older PostgreSQL
major version, see [installation and versions](docs/operate/operations.md#installation-and-versions).

After `make setup` and `make dev`, open the console address that `make dev`
prints, which is http://127.0.0.1:5173 in the primary checkout, and use
`.local/secrets/bootstrap.token` to create the first owner. Use this origin
so management requests pass the origin check. Vite proxies management, OIDC
callbacks, and the configured inference paths. Console edits hot reload.
Air watches backend source, embedded assets and build metadata, rebuilds Go,
stops the old backend, applies pending migrations, and starts the new binary.
See the [console guide](console/README.md) for proxy limits and running Vite alone.

The development backend has a two-second shutdown deadline, so reloading can
interrupt active requests. A compilation failure stops the old backend and
prints the error while the watcher and console remain running. Fix the source
to rebuild and resume serving. A migration failure leaves the backend stopped.
Fix the migration and save it to retry. Applied migrations remain immutable.
Number each new migration sequentially above the highest existing migration.

`make dev` creates missing private secrets and initializes the schema. Existing
secrets and data survive restarts. Each checkout runs its own stack. The primary
checkout serves Vite on port 5173, Go on 8082 and its private listener on 9092,
and publishes PostgreSQL, Valkey and response cache Valkey on loopback ports
54321, 63791 and 63792. A linked git worktree gets its own Compose project,
three application ports derived from its path and service ports that Docker
picks. `make dev` fails if one of its application ports is occupied. Ctrl-C stops
the watcher, backend and Vite while leaving containers running for the next start.
Stop `make dev` before stopping the containers with the following command.

```sh
make dev-stop
```

Development storage uses schema `olp` and Valkey namespace
`olp:<installation UUID>:`. OLP makes no upgrade promises during 0.x, so a change
may require a fresh database. Stop `make dev`, then remove development volumes
and start again. This deletes local database and Valkey data but retains
`.local/secrets`.

```sh
make dev-reset
make dev
```

## Tests and changes

Keep feature types, validation, SQL, handlers and workflows together. The
[architecture map](docs/develop/architecture.md) identifies backend and console
owners, and [testing](tests/README.md) covers the test tiers, timing and
the placement rules.

Use `gofmt`, `go vet`, and `make lint` for Go. Console source uses Prettier, two
spaces, single quotes, no trailing commas, `camelCase` helpers and
`PascalCase.svelte` components. Keep Svelte route components thin and use the
[console design system](console/README.md#design-system).

Once configured by `make setup` (or `make hooks`), `.githooks/pre-commit` runs
checks against a temporary copy of the staged files. These include `gofmt -l` on staged Go files in
`GOFMT_PATHS`, Prettier and ESLint (failing on warnings) on staged `console/` and
`scripts/**/*.mjs` files, `shellcheck -x` on staged `scripts/**/*.sh` and `.githooks/**` files, and
`./scripts/check-contracts.sh` when staged files touch contract sources or
tracked generated outputs. Fix reported issues with `make fmt`, `make api`, or
`make check-scripts`, and run `make check` before pushing for full Go, console,
contract, script, and unit test verification.

`make lint` checks the whole tree for unchecked error returns, unclosed HTTP
response bodies, discarded database rows, unchecked row iteration errors, error
wrapping, staticcheck rules, `modernize` checks (configured in `.golangci.yml`
with `embedlit` and `newexpr` disabled, and `omitzero` excluded on
`plugin/abi/abi.go` so signed WASM plugin digests stay stable), and, outside
test code, unchecked type assertions.

Place Go unit tests beside their feature as `*_test.go`, console unit tests
as Vitest `*.test.ts` in the `unit` project, and reactive Svelte tests as
`*.svelte.test.ts` in the `svelte` project. Tests that need PostgreSQL or
Valkey go in `tests/integration`, journeys against the real binary go in
`tests/e2e`, and browser journeys go in `console/tests/e2e`. Put a test in
the cheapest tier that can catch the failure.
Cover changed behavior and preserve protocol fixtures. Tests follow the strict
rules in [testing](tests/README.md#test-rules), meaning behavior assertions
only, no pinned outside facts without a cited source and date, and one focused
regression test per bug fix in the existing mapped test file.
The end-to-end tier holds one journey per flow, so most service and browser
behavior has no journey of its own. Validate it by running the affected
functionality directly and record the command and output.

Use conventional commit subjects and name agent-created branches `tyk-{name}`.
Follow the [PR template](.github/PULL_REQUEST_TEMPLATE.md) and describe the problem,
the resulting behavior and the validation performed. Include screenshots for
visible console changes. Regenerate affected contracts with `make api`.
Migrations are forward-only and sequential, and Helm values, schema and templates
change together.

During 0.x, target the current storage, configuration and management API formats.
Compatibility with provider protocols and official OpenAI, Anthropic and Gemini
SDKs remains part of the product contract.

For a performance change, [compare the relevant benchmarks](tests/README.md#architecture-and-performance-checks)
on the same host and keep correctness checks separate from timing. If a
shared package changes an indexed WebAssembly build, follow the
[plugin verification steps](docs/develop/plugin-authoring.md#verify-an-indexed-plugin)
before opening the PR.

## Licensing and contributor agreement

All contributions to OpenLLMProxy are accepted under the
[Contributor License Agreement](CLA.md). You retain copyright ownership of your
contributions and grant OpenLLMProxy Maintainers (`tyk-swe`) a perpetual,
irrevocable copyright and patent license that includes the right to sublicense
and relicense contributions under alternative open-source, source-available or
commercial licenses.

Before opening a pull request, read [CLA.md](CLA.md) and confirm acceptance in
the [PR template](.github/PULL_REQUEST_TEMPLATE.md). If you contribute as part
of your employment or on behalf of an organization, make sure you have
authority to grant those rights. Do not include third-party code or data unless
its license is explicitly documented and compatible with the dependency policy
below. See [LICENSING.md](LICENSING.md) for the full scope of `AGPL-3.0-only`
across code, SDKs, plugin templates and documentation.

## Dependency policy

Use current stable dependencies and update Go and pnpm through their package
managers. Commit the corresponding lockfiles with each update.
`scripts/check-dependencies.sh` runs in CI to check reachable Go
vulnerabilities, Go dependency licenses, and production JavaScript packages. The
Go license check ignores the root module itself and rejects third-party
strong-copyleft dependencies (such as AGPL, GPL, or LGPL) so the repository
stays eligible for future relicensing and commercial licensing.
`scripts/check-helm.sh` runs in CI to verify `deploy/helm/LICENSE`,
`helm lint --strict`, and Kubernetes schema compliance via `kubeconform`.
CI pins Helm v4.3.3. The script caches schemas in `.local/cache/kubeconform`
by default. Set `KUBECONFORM_CACHE_DIR` to change that path. Image qualification
also scans runtime and build SBOMs and retains native linking and license
evidence.

The embedded OpenAI token ranks carry their MIT notice, while oracle fixtures
use test-only tiktoken under `tests/fixtures/tokens`.

TypeScript stays on the newest 6.0 patch until both
[typescript-eslint](https://typescript-eslint.io/users/dependency-versions/) and
Svelte support 7.x and the console passes its checks.
Other version exceptions need a concrete incompatibility and removal condition.

## Releases

Root `package.json` owns the version. `node scripts/check-release-version.mjs`
enforces version parity across `console/package.json`, `deploy/helm/Chart.yaml`,
`deploy/Dockerfile`, `deploy/Dockerfile.runner`, `deploy/compose.yaml`,
`management/openapi/document.json`, `management/management.json`, the versioned
pin in `docs/operate/deployment.md`, and the release tag. The Makefile injects
the version into the binary. Build
Linux amd64 and arm64 images natively because static console assets ship
separately in the nonroot distroless image.

Platform digests form separate candidate indexes for OLP and its provider
runner. [Packaged image qualification](scripts/qualify-image.sh) uses the
candidate OLP digest and the matching runner image, running Trivy vulnerability
and SPDX inventory scans across both the server and runner images. Manual
rehearsals run through
[`.github/workflows/release-rehearsal.yml`](.github/workflows/release-rehearsal.yml)
on `workflow_dispatch`; they verify the committed `dev-2026a` signatures, leave
`OLP_GO_TAGS` empty, need no release signing keys, and publish
`rehearsal-<sha>` candidate images for qualification without promoting a
release. Actual releases run through
[`.github/workflows/release.yml`](.github/workflows/release.yml), which triggers
only on `v0.*` tags and runs both `candidate-build` and `promote` in the
tag-protected `release` environment. During `candidate-build`, CI signs the
embedded catalog and plugin index documents with `OLP_SIGNING_KEY` and
`OLP_SIGNING_KEY_ID` and builds with `OLP_GO_TAGS=release` (see
[signing keys](docs/develop/catalog.md#signing-keys) for environment and key
setup). After all gates pass, `promote` attests and promotes both images as
`:<version>` without rebuilding, and publishes the Helm chart,
`management.json`, signed catalog and plugin assets, and `SHA256SUMS` release
checksums with build provenance attestations. The newest release in each minor
series also gets the `:<major>.<minor>` alias.

Provider, protocol and media reviews must cover native conformance, refused or
lossy semantics, body, time and admission limits, pricing and missing usage,
cancellation, privacy, SDK pins and recovery or credential-reference effects.
Publish the generated management OpenAPI contract and record deliberate 0.x
breaking changes in the [changelog](CHANGELOG.md). Weekly scans in
[`.github/workflows/released-image-scan.yml`](.github/workflows/released-image-scan.yml)
run Trivy and SPDX checks across both `linux/amd64` and `linux/arm64` for the
released `server` and `runner` images, retain digest-specific reports, and
upload a per-image and per-architecture vulnerability artifact
(`released-image-vulnerabilities-<name>-<arch>`) from each matrix leg; findings
are triaged through the [security policy](SECURITY.md).
