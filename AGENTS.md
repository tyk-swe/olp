## Agent skills

Skills live in `.agents/skills/` as the canonical copy, with `.claude/skills/` and `.devin/skills/` symlinking to it, and Codex, OpenCode and Muse Code reading `.agents/skills/` directly. Update lockfile skills with `npx skills@latest update`. `sol-loop` and `babysit-pr` are local forks of `t3dotgg/tstack` without lockfile entries (adding `@codex review` PR fallback, `chatgpt-codex-connector` support, and defaulting `pr-wait` to `--until green` because this repo has no review bots), so refresh them by hand from upstream and keep the local changes. Do not also install the Claude Code or Codex plugin for these skills, or every skill will appear twice in that harness

## Local CI parity

Run all commands from the repository root. See [`CONTRIBUTING.md`](CONTRIBUTING.md) and [`tests/README.md`](tests/README.md) for toolchain, placement, and policy details.

### Everyday checks, formatting, contracts, and build

| Command | Purpose |
| --- | --- |
| `make check` | Baseline static and unit gate (`check-contracts`, `check-go`, `check-console`, `check-scripts`, `test-unit`) without rewriting tracked files |
| `make check-go` | Check indexed plugin digests, `go mod tidy -diff`, Go formatting, `go vet`, and `golangci-lint` (including `modernize` per `.golangci.yml`, with `embedlit` and `newexpr` disabled and `omitzero` excluded on `plugin/abi/abi.go`) |
| `make check-console` | Generate ignored console types, then check Prettier formatting, TypeScript/Svelte types, and ESLint (fails on warnings) |
| `make check-contracts` | Verify all tracked generated contracts match fresh outputs |
| `make check-scripts` | Run `shellcheck -x` across all `.sh` files under `scripts/` (including `scripts/configure-github-environments.sh`, whose `--apply` mode requires maintainer admin access) and all hooks under `.githooks/`, plus Prettier and ESLint (using `console/` configs and binaries, failing on warnings) across `scripts/**/*.mjs` (requires `shellcheck` on `PATH` and workspace dependencies from `make setup`; path-gated in CI by `scripts`: `scripts/**`, `.githooks/**`, `Makefile`, `.github/workflows/ci.yml`, `console/eslint.config.mjs`, `console/prettier.config.js`) |
| `make fmt` | Format Go, console, and root script (`scripts/**/*.mjs`) source |
| `make api` | Regenerate tracked contracts and ignored console types |
| `make build` | Build `.local/bin/olp`, `.local/bin/olp-runner`, and static `console/build` assets from prepared contracts |

Never edit `management/management.json` or generated Go or TypeScript files by hand; update the source fragments in `management/openapi/` and regenerate with `make api`.

### Test tiers and focused runs

| Command | Scope | Notes / prerequisites |
| --- | --- | --- |
| `make test-unit` | Go + console + script unit suites in parallel | No Docker required |
| `make test-unit-go` | Go unit tests in the default build | Go with C compiler |
| `make test-unit-console` | Console Vitest `unit` and `svelte` projects | Regenerates ignored console API types first |
| `make test-unit-scripts` | Node.js unit tests for repository scripts (`scripts/*.test.mjs`) | Node.js |
| `make test-integration` | `tests/integration` against PostgreSQL 19 and Valkey | Requires Docker |
| `make test-e2e` | Both API and browser end-to-end suites | Requires Docker and Playwright Chromium |
| `make test-e2e-api` | `tests/e2e` against the real `olp` binary over HTTP | Requires Docker, Node.js, `jq` |
| `make test-e2e-browser` | `console/tests/e2e` Playwright journeys in Chromium | Requires Docker and Chromium (`make setup` or `pnpm --dir console exec playwright install chromium`) |
| `make test` | Every tier, cheapest first, sharing one disposable stack | Requires Docker and Playwright Chromium |
| `make test-fuzz` | Fuzz Go targets (`FUZZTIME` defaults to `10s`) | Runs in CI on `main` pushes only |
| `make qualify-code` | Code-mode fixture qualification lanes in disposable containers | Release gate; requires Docker and pinned clients |

Focused single-package and single-test examples (run `pnpm --dir console api:generate` before direct Vitest runs if console types are missing):

```sh
go test -count=1 ./internal/gateway/...
pnpm --dir console test --project unit src/lib/features/usage/pricing/priceEntry.test.ts
./scripts/test-integration.sh -run TestSCIM -v
./scripts/test-e2e.sh api -run TestPublishedRoute -v
./scripts/test-e2e.sh browser playground.spec.ts
```

### Standalone path-gated CI checks

These CI checks in [`.github/workflows/ci.yml`](.github/workflows/ci.yml) run outside `make check` depending on which paths a pull request touches:

| Check | Triggered by (`changes` filter) | Purpose |
| --- | --- | --- |
| `make test-unit-scripts`, `node scripts/check-release-version.mjs` | `code`, `contracts_docs` (runs in `contracts` job) | Release version script unit tests and version parity across `package.json`, `console/package.json`, Helm, Docker/Compose, contracts, and deployment docs |
| `./scripts/check-helm.sh` | `helm` (`LICENSE`, `deploy/helm/**`, `scripts/check-helm.sh`, `.github/workflows/ci.yml`) | Helm `LICENSE` parity, `helm lint --strict`, and `kubeconform` schema validation (caches schemas in `.local/cache/kubeconform`; override with `KUBECONFORM_CACHE_DIR`) |
| `make check-dockerfiles` (`./scripts/check-dockerfiles.sh`) | `dockerfiles` (`deploy/Dockerfile`, `deploy/Dockerfile.runner`, `.hadolint.yaml`, `scripts/check-dockerfiles.sh`, `Makefile`, `.github/workflows/ci.yml`) | Lint `deploy/Dockerfile` and `deploy/Dockerfile.runner` with digest-pinned `hadolint` and verify BuildKit syntax with `docker buildx build --check` (requires Docker) |
| `./scripts/check-dependencies.sh` | `deps` (`go.mod`, `go.sum`, `**/*.go`, `**/package.json`, `pnpm-lock.yaml`, `pnpm-workspace.yaml`, `scripts/check-dependencies.sh`, `.github/workflows/ci.yml`) | Go vulnerability and license checks plus production JS dependency checks |
| `zizmor` (`zizmorcore/zizmor-action`) | `workflows` (`.github/**`) | Static security analysis for GitHub Actions workflows |
| `actionlint` (`raven-actions/actionlint`) | `workflows` (`.github/**`) | Static syntax, expression, and inline `shellcheck` validation for GitHub Actions workflows (run `actionlint` locally with `shellcheck` on `PATH`; config in `.github/actionlint.yaml`) |

The `code` filter matches `**` excluding `**/*.md`, `docs/**`, `LICENSE`, `NOTICE`, `skills-lock.json`, `.agents/**`, `.claude/**`, `.devin/**`, `.github/CODEOWNERS`, `.github/ISSUE_TEMPLATE/**`, and `.github/dependabot.yml`, and gates `check-go`, `check-console`, `test-unit-go`, `test-unit-console`, `test-integration`, `test-e2e-api`, `test-e2e-browser`, `contracts`, and `build`. Markdown changes outside `.github/` generally skip these jobs. The `scripts` filter (`scripts/**`, `.githooks/**`, `Makefile`, `.github/workflows/ci.yml`, `console/eslint.config.mjs`, `console/prettier.config.js`) gates `check-scripts`. The `contracts_docs` filter runs `contracts` for `docs/operate/deployment.md`, and `console_docs` runs `check-console` and `test-unit-console` for `console/**/*.md` and `docs/use/console.md`. The `metrics_docs` (`docs/operate/observability.md`, `deploy/helm/templates/monitoring.yaml`), `guardrails_docs` (`docs/use/guardrails.md`), `config_docs` (`docs/operate/configuration.md`), and `operations_docs` (`docs/operate/operations.md`) filters run `test-unit-go`. The `api_docs` filter also runs `test-unit-go` for `docs/operate/automation.md`, `docs/use/access.md`, `docs/use/agents.md`, and `docs/use/routing.md`. Verify links, commands, and paths directly.

## Local Git hooks and verification

`make setup` runs `make hooks` to set `git config core.hooksPath .githooks`. On each commit, `.githooks/pre-commit` inspects staged files and runs `gofmt -l` (for `GOFMT_PATHS`), console Prettier and ESLint (for staged `console/` files, treating warnings as errors), root script Prettier and ESLint (for staged `scripts/**/*.mjs` files, using `console/` configs and treating warnings as errors), `shellcheck -x` (for staged `scripts/**/*.sh` and `.githooks/**` files), and `./scripts/check-contracts.sh` (when contract sources or generated outputs are staged). Run `make hooks` to configure hooks without running full setup, `make fmt` to format Go, console, and root script files, `make api` to regenerate contracts, and `make check` (or focused `make check-go`, `make check-console`, `make check-contracts`, `make check-scripts`) before pushing.
