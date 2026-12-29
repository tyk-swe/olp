#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."

if ! cmp -s LICENSE deploy/helm/LICENSE; then
  echo 'deploy/helm/LICENSE must match the root LICENSE' >&2
  exit 1
fi

kubeconform_image=ghcr.io/yannh/kubeconform@sha256:faffaf43f95aa6425306e1ab8d6fcad72acb9049158f38e574c085ea1ec0f64e
kubeconform_cache_dir=${KUBECONFORM_CACHE_DIR:-$PWD/.local/cache/kubeconform}
mkdir -p "$kubeconform_cache_dir"
kubeconform_cache_dir=$(cd "$kubeconform_cache_dir" && pwd)
kubeconform() {
  docker run --rm -i \
    --user "$(id -u):$(id -g)" \
    -v "$kubeconform_cache_dir:/cache" \
    "$kubeconform_image" \
    -cache /cache -strict -summary -kubernetes-version "$1" -skip ServiceMonitor,PrometheusRule
}

boundary_edge_args=(
  --set config.databaseMaxConnections=10000
  --set config.httpConnectionMaxAgeSeconds=0
  --set config.httpConnectionDrainTimeoutSeconds=1
  --set config.shutdownTimeout=1500ms
  --set config.httpMaxJsonBodyBytes=134217728
  --set config.httpMaxInlineMediaItems=256
  --set config.httpMaxInlineMediaItemBytes=134217728
  --set config.httpMaxInlineMediaTotalBytes=134217728
  --set config.httpMaxMediaBodyBytes=8388608
  --set mediaSpool.capacityBytes=16777216
  --set pluginRuntime.enabled=true
  --set pluginRuntime.idleTimeout=0s
)

boundary_upper_args=(
  --set config.shutdownTimeout=10m
  --set preStopDelaySeconds=3600
  --set terminationGracePeriodSeconds=4210
  --set pluginRuntime.enabled=true
  --set-string pluginRuntime.idleTimeout=0
)

expect_helm_fail() {
  if helm template olp deploy/helm "$@" >/dev/null 2>&1; then
    echo "expected helm template to fail for: $*" >&2
    exit 1
  fi
}

helm lint --strict deploy/helm
helm lint --strict deploy/helm -f deploy/helm/values.production.yaml
helm lint --strict deploy/helm "${boundary_edge_args[@]}"
helm lint --strict deploy/helm "${boundary_upper_args[@]}"
for version in 1.27.0 1.38.0; do
  helm template olp deploy/helm --kube-version "$version" | kubeconform "$version"
  helm template olp deploy/helm --kube-version "$version" -f deploy/helm/values.production.yaml | kubeconform "$version"
  helm template olp deploy/helm --kube-version "$version" "${boundary_edge_args[@]}" | kubeconform "$version"
  helm template olp deploy/helm --kube-version "$version" "${boundary_upper_args[@]}" | kubeconform "$version"
done

expect_helm_fail --set config.databaseMaxConnections=10001
expect_helm_fail --set preStopDelaySeconds=3601 --set terminationGracePeriodSeconds=3700
expect_helm_fail --set config.shutdownTimeout=600001ms --set terminationGracePeriodSeconds=700
expect_helm_fail --set config.httpConnectionDrainTimeoutSeconds=2 --set config.shutdownTimeout=1500ms
expect_helm_fail --set config.shutdownTimeout=10000ms --set preStopDelaySeconds=0 --set terminationGracePeriodSeconds=10
