#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."

reachable=$(go run golang.org/x/vuln/cmd/govulncheck@v1.11.0 -format json ./... | jq -rs '
  [.[].finding | select(. != null and .trace[0].function != null)
     | "\(.osv) in \(.trace[0].module)@\(.trace[0].version), fixed in \(.fixed_version // "no release"), https://pkg.go.dev/vuln/\(.osv)"]
  | unique | .[]')
if [[ -n "$reachable" ]]; then
  printf '%s\n' "$reachable" >&2
  exit 1
fi

go run github.com/google/go-licenses/v2@v2.0.1 check ./cmd/olp \
  --ignore=github.com/tyk-swe/olp \
  --ignore=github.com/oapi-codegen/nullable \
  --ignore=github.com/segmentio/asm \
  --allowed_licenses=Apache-2.0,BSD-2-Clause,BSD-3-Clause,ISC,MIT,MPL-2.0,Unicode-DFS-2016,Unicode-3.0

pnpm audit --prod --audit-level high
