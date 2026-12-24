#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
candidate_image=${OLP_CANDIDATE_IMAGE:-}
: "${candidate_image:?set OLP_CANDIDATE_IMAGE to the immutable candidate image}"
[[ $candidate_image == *@sha256:* ]] || { echo 'Candidate must be selected by digest.' >&2; exit 2; }
runner_image=${OLP_PLUGIN_RUNNER_IMAGE:-}
: "${runner_image:?set OLP_PLUGIN_RUNNER_IMAGE to the immutable runner image}"
[[ $runner_image == *@sha256:* ]] || { echo 'Runner image must be selected by digest.' >&2; exit 2; }
platform=${OLP_IMAGE_PLATFORM:?set the native image platform}
scan_root=${RUNNER_TEMP:-/tmp}/olp-candidate-scan
docker pull --platform "$platform" "$candidate_image"
docker pull --platform "$platform" "$runner_image"
./scripts/smoke-image-modes.sh "$candidate_image"
scan_status=0
./scripts/scan-image.sh "$candidate_image" "$scan_root/server" server || scan_status=$?
./scripts/scan-image.sh "$runner_image" "$scan_root/runner" runner || scan_status=$?
(( scan_status == 0 )) || exit "$scan_status"
./scripts/smoke-image-services.sh "$candidate_image" "${platform#linux/}"
./scripts/smoke-image-compose.sh "$candidate_image"
