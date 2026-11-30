#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
source scripts/lib/test.sh

case ${1:-} in
  prepare)
    prepare_test_binary
    ;;
  api)
    shift
    prepare_services
    start_binary_build
    start_service_containers
    finish_builds
    go_suite 'e2e api' -tags e2e -parallel 8 -timeout=20m ./tests/e2e "$@"
    ;;
  browser)
    shift
    prepare_services
    start_binary_build
    start_vendor_build
    start_console_build
    start_service_containers
    finish_builds
    launch_console_stack
    timed_suite 'e2e browser' pnpm --dir console exec playwright test "$@"
    ;;
  *)
    printf 'usage: %s api|browser [runner arguments]\n' "$0" >&2
    exit 2
    ;;
esac
