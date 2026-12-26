#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."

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
