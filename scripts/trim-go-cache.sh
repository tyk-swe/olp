#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."

parse_size_bytes() {
  local raw=$1
  local num
  case $raw in
    *GiB)
      num=${raw%GiB}
      [[ $num =~ ^[0-9]+$ ]] || { printf 'Unsupported size format: %s\n' "$raw" >&2; return 1; }
      printf '%s\n' $((num * 1024 * 1024 * 1024))
      ;;
    *MiB)
      num=${raw%MiB}
      [[ $num =~ ^[0-9]+$ ]] || { printf 'Unsupported size format: %s\n' "$raw" >&2; return 1; }
      printf '%s\n' $((num * 1024 * 1024))
      ;;
    *KiB)
      num=${raw%KiB}
      [[ $num =~ ^[0-9]+$ ]] || { printf 'Unsupported size format: %s\n' "$raw" >&2; return 1; }
      printf '%s\n' $((num * 1024))
      ;;
    *B)
      num=${raw%B}
      [[ $num =~ ^[0-9]+$ ]] || { printf 'Unsupported size format: %s\n' "$raw" >&2; return 1; }
      printf '%s\n' "$num"
      ;;
    *)
      [[ $raw =~ ^[0-9]+$ ]] || { printf 'Unsupported size format: %s\n' "$raw" >&2; return 1; }
      printf '%s\n' "$raw"
      ;;
  esac
}

trim_dir() {
  local dir=$1
  local limit=$2
  [[ $dir == /* && -d $dir ]] || exit 0

  local max_bytes
  max_bytes=$(parse_size_bytes "$limit")

  local kept_bytes=0
  local initial_bytes=0
  local deleted=0
  local -a to_delete=()
  local blocks size_bytes path

  while IFS=' ' read -r _ blocks path; do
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
  done < <(find "$dir" -type f -printf '%T@ %b %p\n' | sort -rn)

  if ((${#to_delete[@]} > 0)); then
    rm -f -- "${to_delete[@]}"
  fi
  if ((deleted > 0)); then
    find "$dir" -mindepth 1 -type d -empty -delete
  fi

  printf 'trim-dir dir=%s limit=%s initial_bytes=%s final_bytes=%s deleted=%s\n' \
    "$dir" "$limit" "$initial_bytes" "$kept_bytes" "$deleted"
}

if [[ ${1:-} == --trim-dir ]]; then
  trim_dir "$2" "$3"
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
