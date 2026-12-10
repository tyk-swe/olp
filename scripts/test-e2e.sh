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
  go test -mod=readonly -count=1 -shuffle=on -tags e2e -parallel "$(e2e_parallel)" -timeout=20m ./tests/e2e "$@"
}

case ${1:-} in
  api)
    shift
    ensure_binary_path
    if [[ ! -x $OLP_TEST_BINARY ]]; then
      bg_run olp build_binary
    fi
    start_services
    wait_bg
    run_api_tests "$@"
    ;;
  browser)
    shift
    ensure_binary_path
    if [[ ! -x $OLP_TEST_BINARY ]]; then
      bg_run olp build_binary
    fi
    bg_run vendor build_vendor
    bg_run console build_console
    start_services
    wait_bg
    launch_console_stack
    pnpm --dir console exec playwright test "$@"
    ;;
  all)
    shift
    ensure_binary_path
    olp_pid=""
    olp_log=""
    if [[ ! -x $OLP_TEST_BINARY ]]; then
      bg_run olp build_binary
      olp_pid=${test_bg_pids[-1]}
      olp_log=${test_bg_logs[-1]}
    fi
    bg_run vendor build_vendor
    vendor_pid=${test_bg_pids[-1]}
    vendor_log=${test_bg_logs[-1]}
    bg_run console build_console
    console_pid=${test_bg_pids[-1]}
    console_log=${test_bg_logs[-1]}
    start_services
    if [[ -n $olp_pid ]]; then
      wait_bg_job "$olp_pid" "$olp_log"
    fi
    bg_run e2e-api run_api_tests "$@"
    api_pid=${test_bg_pids[-1]}
    api_log=${test_bg_logs[-1]}
    wait_bg_job "$vendor_pid" "$vendor_log"
    wait_bg_job "$console_pid" "$console_log"
    browser_status=0
    if launch_console_stack; then
      pnpm --dir console exec playwright test || browser_status=$?
    else
      browser_status=$?
    fi
    api_status=0
    wait "$api_pid" || api_status=$?
    test_bg_pids=()
    test_bg_logs=()
    [[ ! -s $api_log ]] || cat "$api_log"
    if [[ $api_status -ne 0 || $browser_status -ne 0 ]]; then
      exit 1
    fi
    ;;
  *)
    printf 'usage: %s api|browser|all [runner arguments]\n' "$0" >&2
    exit 2
    ;;
esac
