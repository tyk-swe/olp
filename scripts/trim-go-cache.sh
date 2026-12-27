#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."

parse_size_bytes() {
  local raw=$1
  if [[ $raw =~ ^([0-9]+)[Gg][Ii]?[Bb]?$ ]]; then
    printf '%s\n' $((BASH_REMATCH[1] * 1024 * 1024 * 1024))
  elif [[ $raw =~ ^([0-9]+)[Mm][Ii]?[Bb]?$ ]]; then
    printf '%s\n' $((BASH_REMATCH[1] * 1024 * 1024))
  elif [[ $raw =~ ^([0-9]+)[Kk][Ii]?[Bb]?$ ]]; then
    printf '%s\n' $((BASH_REMATCH[1] * 1024))
  elif [[ $raw =~ ^[0-9]+$ ]]; then
    printf '%s\n' "$raw"
  else
    printf 'Invalid size limit: %s\n' "$raw" >&2
    return 1
  fi
}

trim_dir_to_limit() {
  local dir=$1
  local limit_bytes=$2
  [[ $dir == /* && $dir != / && -d $dir ]] || return 0

  local total_bytes=0
  local entry rest size path
  local -a entries=()

  while IFS= read -r -d '' entry; do
    entries+=("$entry")
    rest=${entry#*$'\t'}
    size=${rest%%$'\t'*}
    total_bytes=$((total_bytes + size))
  done < <(find "$dir" -type f -printf '%T@\t%s\t%p\0' | sort -z -n)

  if ((total_bytes <= limit_bytes)); then
    printf 'trim-dir: %s is %d bytes (limit %d bytes), nothing to delete\n' "$dir" "$total_bytes" "$limit_bytes"
    return 0
  fi

  local deleted_bytes=0
  local -a to_delete=()
  for entry in "${entries[@]}"; do
    ((total_bytes <= limit_bytes)) && break
    rest=${entry#*$'\t'}
    size=${rest%%$'\t'*}
    path=${rest#*$'\t'}
    to_delete+=("$path")
    total_bytes=$((total_bytes - size))
    deleted_bytes=$((deleted_bytes + size))
  done

  if ((${#to_delete[@]} > 0)); then
    printf '%s\0' "${to_delete[@]}" | xargs -0 -r rm -f --
    find "$dir" -mindepth 1 -type d -empty -delete
  fi

  printf 'trim-dir: %s deleted %d files (%d bytes), final %d bytes (limit %d bytes)\n' \
    "$dir" "${#to_delete[@]}" "$deleted_bytes" "$total_bytes" "$limit_bytes"
}

if [[ ${1:-} == --trim-dir ]]; then
  shift
  dir=$1
  limit_bytes=$(parse_size_bytes "$2")
  trim_dir_to_limit "$dir" "$limit_bytes"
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
