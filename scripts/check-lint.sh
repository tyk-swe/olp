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

base=${LINT_BASE:-origin/main}
if ! git merge-base "$base" HEAD >/dev/null; then
  echo "check-lint: cannot find where this branch left $base, fetch it or set LINT_BASE" >&2
  exit 1
fi
"$lint_bin" run --show-stats=false --no-config --default=none --enable=errcheck,forcetypeassert \
  --build-tags=integration,e2e,qualification,qualificationlive --allow-parallel-runners \
  --max-issues-per-linter=0 --max-same-issues=0 --new-from-merge-base "$base" ./...

gateway=github.com/tyk-swe/olp/internal/gateway
gateway_list=$(go list -f '{{.ImportPath}} {{join .Imports " "}}' ./internal/gateway/...)
while IFS=' ' read -r package imports; do
  [[ $package == "$gateway" ]] && continue
  allowlist="internal/gateway/${package#"$gateway/"}/imports.txt"
  if [[ ! -f $allowlist ]]; then
    echo "check-lint: declare which gateway packages $package may import in $allowlist, one per line" >&2
    exit 1
  fi
  gateway_imports=()
  read -r -a imported_list <<<"$imports"
  for imported in "${imported_list[@]+"${imported_list[@]}"}"; do
    [[ $imported == "$gateway/"* ]] || continue
    rel=${imported#"$gateway/"}
    gateway_imports+=("$rel")
    if ! grep -qxF -- "$rel" "$allowlist"; then
      echo "check-lint: $package must not import $imported" >&2
      exit 1
    fi
  done
  while IFS= read -r allowed || [[ -n $allowed ]]; do
    if [[ -z $allowed ]]; then
      echo "check-lint: $allowlist has an empty line" >&2
      exit 1
    fi
    used=0
    for rel in "${gateway_imports[@]+"${gateway_imports[@]}"}"; do
      if [[ $rel == "$allowed" ]]; then
        used=1
        break
      fi
    done
    if [[ $used -eq 0 ]]; then
      echo "check-lint: $allowlist lists unused gateway import $allowed" >&2
      exit 1
    fi
  done <"$allowlist"
  if duplicate=$(sort "$allowlist" | uniq -d) && [[ -n $duplicate ]]; then
    echo "check-lint: $allowlist lists duplicate gateway import $duplicate" >&2
    exit 1
  fi
done <<<"$gateway_list"

internal_list=$(go list -f '{{.ImportPath}} {{join .Imports " "}}' ./internal/...)
edges=$(awk -v root=github.com/tyk-swe/olp/internal/ '
  function module(path, rest) {
    if (index(path, root) != 1) return ""
    rest = substr(path, length(root) + 1)
    sub(/\/.*/, "", rest)
    return rest
  }
  {
    from = module($1)
    for (i = 2; i <= NF; i++) {
      to = module($i)
      if (to != "" && to != from) print from, to
    }
  }' <<<"$internal_list" | sort -u)
if ! loop=$(tsort <<<"$edges" 2>&1 >/dev/null); then
  echo "$loop" >&2
  echo "check-lint: modules under internal/ import each other in a cycle. Move the shared piece into internal/domain or inject it from cmd/olp" >&2
  exit 1
fi

if branches=$(git grep -nE '(VendorID|(Provider|provider|cfg|config)\.Kind) *(==|!=) *"|connectors\.Kind[A-Z]' -- 'internal/gateway/kernel/*.go' ':!*_test.go'); then
  echo "$branches" >&2
  echo "check-lint: the kernel must not branch on a provider kind or vendor. Declare the fact on connectors.Config or domain/vendors, or move the branch into its surface" >&2
  exit 1
fi
