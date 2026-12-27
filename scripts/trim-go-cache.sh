#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."

# The lint cache is only trimmed on Linux CI runners after the linter exits.
trim_lint_cache() {
  local dir="$HOME/.cache/golangci-lint" limit=$1
  [[ $dir == /* && -d $dir && ! -L $dir ]] || return 0

  local max_bytes
  if [[ ! $limit =~ ^[0-9]+([KMG]iB|B)?$ ]]; then
    printf 'Unsupported size format: %s\n' "$limit" >&2
    return 1
  fi
  max_bytes=$(numfmt --from=iec-i -- "${limit%B}")

  local kept_bytes=0
  local initial_bytes=0
  local deleted=0
  local -a to_delete=()
  local blocks size_bytes path

  while IFS=' ' read -r -d '' _ blocks path; do
    size_bytes=$((blocks * 512))
    initial_bytes=$((initial_bytes + size_bytes))
    if ((kept_bytes + size_bytes <= max_bytes)); then
      kept_bytes=$((kept_bytes + size_bytes))
    else
      to_delete+=("$path")
      deleted=$((deleted + 1))
      if ((${#to_delete[@]} >= 500)); then
        rm -f -- "${to_delete[@]}"
        to_delete=()
      fi
    fi
  done < <(find "$dir" -type f -printf '%T@ %b %p\0' | sort -zrn)

  if ((${#to_delete[@]} > 0)); then
    rm -f -- "${to_delete[@]}"
  fi
  if ((deleted > 0)); then
    find "$dir" -mindepth 1 -type d -empty -delete
  fi

  printf 'trim-lint-cache dir=%s limit=%s initial_bytes=%s final_bytes=%s deleted=%s\n' \
    "$dir" "$limit" "$initial_bytes" "$kept_bytes" "$deleted"
}

if [[ ${1:-} == --trim-lint-cache ]]; then
  trim_lint_cache "$2"
  exit 0
fi

ci_mode=false
if [[ ${1:-} == --ci ]]; then
  ci_mode=true
  shift
fi

cache=$1
limit=$2
min_age=${3:-3h}

if [[ $ci_mode == false ]]; then
  [[ -z ${CI:-} ]] || exit 0
fi
[[ $cache == /* && -f $cache/README ]] || exit 0
[[ -z $(go env GOCACHEPROG) ]] || exit 0

if [[ $ci_mode == true ]]; then
  go tool gocachetrim -cache "$cache" -max-size "$limit" -size-metric allocated -max-age 0 -min-age "$min_age"
  exit 0
fi

stamp=$cache/olp-trim.txt
exec 9>>"$stamp"
if command -v flock >/dev/null; then
  flock -n 9 || exit 0
fi
if [[ -s $stamp && -n $(find "$stamp" -mmin -60) ]]; then
  exit 0
fi

go tool gocachetrim -cache "$cache" -max-size "$limit" -size-metric allocated -max-age 0 -min-age "$min_age"
date +%s >"$stamp"
