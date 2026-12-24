#!/usr/bin/env bash
set -euo pipefail
image=${1:?set an immutable image reference}
reports=${2:?set a report directory}
profile=${3:-server}
[[ $image == *@sha256:* ]] || { echo 'Image scan requires a digest.' >&2; exit 2; }
case "$profile" in
  server)
    ecosystems=(golang npm)
    required_docs=(LICENSE NOTICE TIKTOKEN-LICENSE native-link.txt)
    ;;
  runner)
    ecosystems=(golang)
    required_docs=(LICENSE NOTICE)
    ;;
  *)
    echo "Unsupported scan profile: $profile (expected server or runner)." >&2
    exit 2
    ;;
esac
mkdir -p "$reports"
reports=$(cd "$reports" && pwd)
scanner=aquasec/trivy@sha256:6c905f47039ccead7e05e9c452b9a880e02d5a410d7eb6b70fa71fd9f7f54a36
args=(--rm -v /var/run/docker.sock:/var/run/docker.sock
  --mount "type=bind,src=$reports,dst=/reports")
container=
cleanup() {
  local exit_code=$?
  trap - EXIT INT TERM
  [[ -z $container ]] || docker rm -f "$container" >/dev/null 2>&1 || true
  exit "$exit_code"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

status=0
docker run "${args[@]}" "$scanner" image --scanners vuln --format json \
  --cache-dir /reports/cache --output /reports/runtime-vulnerabilities.json \
  --severity HIGH,CRITICAL --exit-code 1 "$image" || status=$?
docker buildx imagetools inspect "$image" --format '{{json .SBOM}}' > "$reports/sboms.json"
for ecosystem in "${ecosystems[@]}"; do
  jq -e --arg prefix "pkg:$ecosystem/" \
    '[.. | objects | .referenceLocator? // empty | select(startswith($prefix))] | length > 0' \
    "$reports/sboms.json" >/dev/null || { echo "The inventory is missing $ecosystem packages." >&2; exit 1; }
done
container=$(docker create "$image")
mkdir -p "$reports/native-inventory"
docker cp "$container:/usr/share/doc/openllmproxy/." "$reports/native-inventory"
docker rm "$container" >/dev/null
container=
for doc in "${required_docs[@]}"; do
  test -s "$reports/native-inventory/$doc"
done
count=0
while IFS= read -r document; do
  count=$((count + 1))
  printf '%s\n' "$document" > "$reports/sbom-$count.json"
  docker run "${args[@]}" "$scanner" sbom --format json --cache-dir /reports/cache \
    --output "/reports/sbom-$count-vulnerabilities.json" --severity HIGH,CRITICAL \
    --exit-code 1 "/reports/sbom-$count.json" || status=$?
done < <(jq -c '.. | objects | select(has("spdxVersion") and has("packages"))' "$reports/sboms.json")
(( count > 0 )) || { echo 'The candidate is missing its SPDX inventory.' >&2; exit 1; }
if (( status != 0 )); then
  for report in "$reports"/*vulnerabilities.json; do
    [[ -f $report ]] || continue
    jq -r '.Results[]?.Vulnerabilities[]? | [.VulnerabilityID, .PkgName, .InstalledVersion, .FixedVersion, .Severity] | @tsv' "$report"
  done
fi
printf 'Scanned %s and %s build inventories.\n' "$image" "$count"
(( status == 0 )) || exit "$status"
