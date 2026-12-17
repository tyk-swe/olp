#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
source scripts/lib/test.sh

e2e_parallel() {
  if [[ -n ${OLP_TEST_E2E_PARALLEL:-} ]]; then
    printf '%s\n' "$OLP_TEST_E2E_PARALLEL"
    return
  fi
  local cpus
  cpus=$(nproc 2>/dev/null || getconf _NPROCESSORS_ONLN 2>/dev/null || echo 8)
  if (( cpus > 16 )); then
    cpus=16
  elif (( cpus < 4 )); then
    cpus=4
  fi
  printf '%s\n' "$cpus"
}

run_api_tests() {
  go test -mod=readonly -trimpath -count=1 -shuffle=on -tags e2e -parallel "$(e2e_parallel)" -timeout=20m ./tests/e2e "$@"
}

mode=${1:-}
case $mode in
  api|browser|all) shift ;;
  *)
    printf 'usage: %s api|browser|all [runner arguments]\n' "$0" >&2
    exit 2
    ;;
esac

ensure_binary_path
bg_run olp build_binary
olp_pid=$!
if [[ $mode != api ]]; then
  bg_run vendor build_vendor
  vendor_pid=$!
  bg_run console build_console
  console_pid=$!
fi
start_services

case $mode in
  api)
    wait_bg
    run_api_tests "$@"
    ;;
  browser)
    wait_bg
    launch_console_stack
    pnpm --dir console exec playwright test "$@"
    ;;
  all)
    wait_bg_job "$olp_pid"
    bg_run e2e-api run_api_tests "$@"
    api_pid=$!
    wait_bg_job "$vendor_pid"
    wait_bg_job "$console_pid"
    browser_status=0
    if launch_console_stack; then
      pnpm --dir console exec playwright test || browser_status=$?
    else
      browser_status=$?
    fi
    api_status=0
    wait_bg_job "$api_pid" always || api_status=$?
    if [[ $api_status -ne 0 || $browser_status -ne 0 ]]; then
      exit 1
    fi
    ;;
esac
