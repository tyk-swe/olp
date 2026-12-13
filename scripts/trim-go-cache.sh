#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."

cache=$1
limit=$2
[[ -z ${CI:-} && $cache == /* && -f $cache/README ]] || exit 0
[[ -z $(go env GOCACHEPROG) ]] || exit 0

stamp=$cache/olp-trim.txt
exec 9>>"$stamp"
if command -v flock >/dev/null; then
  flock -n 9 || exit 0
fi
if [[ -s $stamp && -n $(find "$stamp" -mmin -60) ]]; then
  exit 0
fi

go tool gocachetrim -cache "$cache" -max-size "$limit" -size-metric allocated -max-age 0 -min-age 3h
date +%s >"$stamp"
