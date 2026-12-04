#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."

golangci_version=v2.15.0
lint_bin=".local/bin/golangci-lint-$golangci_version"
if [[ ! -x $lint_bin ]]; then
  mkdir -p .local/bin
  find .local/bin -maxdepth 1 -name 'golangci-lint-*' -delete
  tools=$(mktemp -d)
  trap 'rm -rf -- "$tools"' EXIT
  GOBIN=$tools go install "github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$golangci_version"
  mv -f "$tools/golangci-lint" "$lint_bin"
  rm -rf -- "$tools"
  trap - EXIT
fi

"$lint_bin" run --show-stats=false ./...
