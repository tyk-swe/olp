#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
source scripts/lib/test.sh

start_services
./scripts/test-integration.sh
./scripts/test-e2e.sh all
