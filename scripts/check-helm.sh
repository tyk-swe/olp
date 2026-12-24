#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."

if ! cmp -s LICENSE deploy/helm/LICENSE; then
  echo 'deploy/helm/LICENSE must match the root LICENSE' >&2
  exit 1
fi

kubeconform_image=ghcr.io/yannh/kubeconform@sha256:faffaf43f95aa6425306e1ab8d6fcad72acb9049158f38e574c085ea1ec0f64e
kubeconform() {
  docker run --rm -i "$kubeconform_image" \
    -strict -summary -kubernetes-version "$1" -skip ServiceMonitor,PrometheusRule
}

boundary_args=(
  --set config.databaseMaxConnections=10000
  --set config.httpConnectionMaxAgeSeconds=0
  --set config.httpConnectionDrainTimeoutSeconds=1
  --set-string config.shutdownTimeout=1500ms
  --set config.httpMaxJsonBodyBytes=134217728
  --set config.httpMaxMediaBodyBytes=8388608
  --set config.httpMaxInlineMediaItems=256
  --set config.httpMaxInlineMediaItemBytes=134217728
  --set config.httpMaxInlineMediaTotalBytes=134217728
  --set mediaSpool.capacityBytes=16777216
  --set pluginRuntime.enabled=true
  --set-string pluginRuntime.idleTimeout=0s
)

helm lint deploy/helm
helm lint deploy/helm -f deploy/helm/values.production.yaml
helm lint deploy/helm "${boundary_args[@]}"
helm lint deploy/helm --set pluginRuntime.enabled=true --set-string pluginRuntime.idleTimeout=0
for version in 1.27.0 1.38.0; do
  helm template olp deploy/helm --kube-version "$version" | kubeconform "$version"
  helm template olp deploy/helm --kube-version "$version" -f deploy/helm/values.production.yaml | kubeconform "$version"
  helm template olp deploy/helm --kube-version "$version" "${boundary_args[@]}" | kubeconform "$version"
done
