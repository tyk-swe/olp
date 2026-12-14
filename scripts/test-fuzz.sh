#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."

packages=(
  ./internal/domain/protocols
  ./internal/domain/protocols/wire
  ./internal/domain/protocols/sse
  ./internal/domain/protocols/openai
  ./internal/identity/scim
  ./internal/gateway/batch
  ./internal/routes/simulate
)

for pkg in "${packages[@]}"; do
  listing=$(go test -mod=readonly -vet=off -count=1 -list '^Fuzz' -fuzz '^Fuzz' "$pkg")
  targets=$(grep '^Fuzz' <<<"$listing") || {
    echo "No fuzz targets in $pkg" >&2
    exit 1
  }
  while IFS= read -r target; do
    echo "$pkg $target"
    go test -mod=readonly -vet=off -count=1 -run '^$' -fuzz "^$target$" \
      -fuzztime="${FUZZTIME:-10s}" -fuzzminimizetime=10s -parallel=2 -timeout=10m "$pkg"
  done <<<"$targets"
done
