#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."

command -v docker >/dev/null || {
  echo 'Install docker, then rerun make check-dockerfiles' >&2
  exit 1
}
docker buildx version >/dev/null 2>&1 || {
  echo 'Install docker buildx, then rerun make check-dockerfiles' >&2
  exit 1
}

hadolint_image=ghcr.io/hadolint/hadolint@sha256:fcfb13bca1f605f3eb57d6afe57feb3451d1d4cbdfee1d3bdeeb3e7275b0f569
hadolint() {
  docker run --rm -i \
    -v "$PWD/.hadolint.yaml:/.hadolint.yaml:ro" \
    "$hadolint_image" \
    hadolint --config /.hadolint.yaml -
}

olp_version=$(sed -n 's/  "version": "\([^" ]*\)",/\1/p' package.json)
if [[ -z $olp_version ]]; then
  echo 'Failed to read version from package.json' >&2
  exit 1
fi

for dockerfile in deploy/Dockerfile deploy/Dockerfile.runner; do
  echo "Linting $dockerfile with hadolint..."
  hadolint <"$dockerfile"
done

echo 'Checking deploy/Dockerfile with docker buildx build --check...'
docker buildx build --check \
  --build-arg "OLP_VERSION=$olp_version" \
  --build-arg OLP_GO_TAGS=release \
  -f deploy/Dockerfile .

echo 'Checking deploy/Dockerfile.runner with docker buildx build --check...'
docker buildx build --check \
  --build-arg "OLP_VERSION=$olp_version" \
  -f deploy/Dockerfile.runner .
