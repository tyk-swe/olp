#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
source scripts/lib/test.sh

start_services
OLP_TEST_POSTGRES_CONTAINER=$("${test_compose[@]}" ps -q postgres)
export OLP_TEST_POSTGRES_CONTAINER
go test -mod=readonly -count=1 -shuffle=on -tags integration -timeout=15m ./tests/integration "$@"
