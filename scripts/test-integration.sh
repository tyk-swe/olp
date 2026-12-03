#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
source scripts/lib/test.sh

start_services
OLP_TEST_POSTGRES_CONTAINER=$("${test_compose[@]}" ps -q postgres)
export OLP_TEST_POSTGRES_CONTAINER
go_suite 'integration' -tags integration -parallel 8 -timeout=15m ./tests/integration "$@"
