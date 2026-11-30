#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
source scripts/lib/test.sh

console_tests() {
  local script_tests=()
  shopt -s nullglob
  script_tests=(scripts/*.test.mjs)
  shopt -u nullglob
  pnpm --dir console test --project unit --project svelte "$@" &&
    node --test "${script_tests[@]}"
}

prepare_console() (
  cd console
  pnpm exec openapi-typescript ../management/management.json -o src/lib/management/schema.d.ts &
  local schema_pid=$!
  node scripts/generate-requirements.mjs &
  local requirements_pid=$!
  node scripts/generate-enums.mjs &
  local enums_pid=$!
  local status=0 pid
  for pid in "$schema_pid" "$requirements_pid" "$enums_pid"; do
    wait "$pid" || status=$?
  done
  return "$status"
)

case ${1:-} in
  prepare-console)
    prepare_console
    ;;
  go)
    shift
    if [[ $# -eq 0 ]]; then
      go_suite 'unit go' -vet=off -timeout=10m ./...
    else
      go_suite 'unit go' -vet=off -timeout=10m "$@"
    fi
    ;;
  console)
    shift
    if [[ -z ${OLP_TEST_RUN_DIR:-} ]]; then
      pnpm --dir console api:generate
    fi
    timed_suite 'unit console' console_tests "$@"
    ;;
  *)
    printf 'usage: %s go|console [runner arguments]\n' "$0" >&2
    exit 2
    ;;
esac
