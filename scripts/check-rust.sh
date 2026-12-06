#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."

echo "==> Checking Rust formatting"
cargo fmt --all -- --check

echo "==> Checking Clippy (workspace, all targets, warnings denied)"
cargo clippy --workspace --all-targets -- -D warnings

echo "==> Checking forbidden native dependencies in Cargo.lock"
forbidden=(openssl-sys aws-lc-rs aws-lc-sys cmake bindgen libpq-sys)
tree_output="$(cargo tree --workspace --edges normal,build --prefix none --format '{p}')"
failed=0
for dep in "${forbidden[@]}"; do
  if printf '%s\n' "$tree_output" | grep -Eq "^${dep} "; then
    printf 'Forbidden native dependency found in workspace graph: %s\n' "$dep" >&2
    cargo tree --workspace -i "$dep" >&2 || true
    failed=1
  fi
done
if (( failed != 0 )); then
  exit 1
fi

echo "==> Checking architectural crate boundaries"
if cargo tree -p olp-domain -p olp-protocols --edges normal --prefix none --format '{p}' | grep -Eq '^(tokio|sqlx|axum|reqwest|redis|olp-platform) '; then
  echo "olp-domain/olp-protocols must remain pure with zero I/O dependencies" >&2
  exit 1
fi
if cargo tree -p olp-gateway -p olp-gateway-kernel --edges normal --prefix none --format '{p}' | grep -Eq '^olp-access '; then
  echo "Serving plane crates must never depend on olp-access" >&2
  exit 1
fi
if cargo tree -p olp-access --edges normal --prefix none --format '{p}' | grep -Eq '^(olp-gateway|olp-gateway-kernel|olp-mgmt-)'; then
  echo "olp-access must never depend on gateway or feature crates" >&2
  exit 1
fi
if cargo tree -p olp-mgmt-identity -p olp-mgmt-control -p olp-mgmt-ops --edges normal --prefix none --format '{p}' | grep -Eq '^(olp-gateway|olp-gateway-kernel) '; then
  echo "Management crates must never depend on gateway crates" >&2
  exit 1
fi

echo "==> Checking Rust source file and function size limits"
python3 - <<'PY'
import os, re, sys

max_file_lines = 500
max_fn_lines = 100
violations = []

fn_re = re.compile(r'^\s*(?:pub(?:\([^)]*\))?\s+)?(?:async\s+)?(?:unsafe\s+)?(?:const\s+)?fn\s+([A-Za-z0-9_]+)')
cfg_test_re = re.compile(r'^\s*#\[cfg\(test\)\]')

for root, _, files in os.walk("crates"):
    if "/tests" in root or root.endswith("/tests"):
        continue
    for name in sorted(files):
        if not name.endswith(".rs") or name.endswith("_test.rs"):
            continue
        path = os.path.join(root, name)
        with open(path, "r", encoding="utf-8") as fh:
            lines = fh.readlines()

        prod_limit = len(lines)
        for idx, line in enumerate(lines):
            if cfg_test_re.match(line):
                prod_limit = idx
                break

        prod_lines = lines[:prod_limit]
        if len(prod_lines) > max_file_lines:
            violations.append(f"{path}: {len(prod_lines)} non-test lines exceeds limit {max_file_lines}")

        i = 0
        while i < len(prod_lines):
            m = fn_re.match(prod_lines[i])
            if not m:
                i += 1
                continue
            fn_name = m.group(1)
            start = i
            depth = 0
            saw_brace = False
            j = i
            while j < len(prod_lines):
                stripped = re.sub(r'"(?:\\.|[^"\\])*"', '""', prod_lines[j])
                stripped = re.sub(r'//.*', '', stripped)
                if '{' in stripped:
                    saw_brace = True
                depth += stripped.count('{') - stripped.count('}')
                if saw_brace and depth == 0:
                    length = j - start + 1
                    if length > max_fn_lines:
                        violations.append(f"{path}:{start+1}: fn {fn_name} is {length} lines (limit {max_fn_lines})")
                    break
                if not saw_brace and ';' in stripped:
                    break
                j += 1
            i = j + 1

if violations:
    for v in violations:
        print(v, file=sys.stderr)
    sys.exit(1)
print("All Rust file and function size limits passed")
PY

echo "Rust checks passed"
