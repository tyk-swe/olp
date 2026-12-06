#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
source scripts/lib/test.sh

case ${1:-} in
  api)
    shift
    start_services
    build_binary
    go test -mod=readonly -count=1 -shuffle=on -tags e2e -parallel 8 -timeout=20m ./tests/e2e "$@"
    ;;
  browser)
    shift
    start_services
    build_binary
    build_vendor
    build_console
    launch_console_stack
    pnpm --dir console exec playwright test "$@"
    ;;
  *)
    printf 'usage: %s api|browser [runner arguments]\n' "$0" >&2
    exit 2
    ;;
esac
