#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."

if ! cmp -s LICENSE deploy/helm/LICENSE; then
  echo 'deploy/helm/LICENSE must match the root LICENSE' >&2
  exit 1
fi

version=1.27.0
kubeconform_image=ghcr.io/yannh/kubeconform@sha256:faffaf43f95aa6425306e1ab8d6fcad72acb9049158f38e574c085ea1ec0f64e
kubeconform() {
  docker run --rm -i "$kubeconform_image" \
    -strict -summary -kubernetes-version "$version" -skip ServiceMonitor,PrometheusRule
}

helm lint deploy/helm
helm lint deploy/helm -f deploy/helm/values.production.yaml
helm template olp deploy/helm --kube-version "$version" | kubeconform
helm template olp deploy/helm --kube-version "$version" -f deploy/helm/values.production.yaml | kubeconform
