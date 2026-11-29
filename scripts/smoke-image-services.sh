#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
image=${1:?usage: smoke-image-services.sh image [amd64|arm64]}
expected_arch=${2:-$(docker info --format '{{.Architecture}}')}
case "$expected_arch" in x86_64) expected_arch=amd64 ;; aarch64) expected_arch=arm64 ;; esac
actual_arch=$(docker image inspect --format '{{.Architecture}}' "$image")
[[ $actual_arch == "$expected_arch" ]] || { echo "image architecture mismatch: $actual_arch" >&2; exit 1; }
host_arch=$(uname -m)
case "$expected_arch:$host_arch" in amd64:x86_64|arm64:aarch64|arm64:arm64) ;; *) echo 'Native architecture qualification requires a matching host; emulation does not qualify' >&2; exit 1 ;; esac
project="olp-image-$$-$RANDOM"
export OLP_POSTGRES_PORT=0 OLP_VALKEY_PORT=0
compose=(docker compose -p "$project" -f deploy/compose.dev.yaml)
postgres_image=$(awk '/^[[:space:]]*image:[[:space:]]*postgres:/ { print $2; exit }' deploy/compose.dev.yaml)
[[ -n $postgres_image ]] || { echo 'could not read pinned postgres image from deploy/compose.dev.yaml' >&2; exit 1; }
containers=()
scratch=$(mktemp -d)
chmod 755 "$scratch"
# shellcheck source=scripts/secrets.sh
source scripts/secrets.sh "$scratch/secrets"
chmod 755 "$scratch/secrets"
cleanup() {
  local status=$?
  trap - EXIT INT TERM
  for container in "${containers[@]}"; do
    if (( status != 0 )); then docker logs "$container" >&2 || true; fi
    docker rm -f "$container" >/dev/null 2>&1 || true
  done
  "${compose[@]}" down -v --remove-orphans >&2 || true
  rm -rf -- "$scratch"
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
"${compose[@]}" up -d --wait --wait-timeout 180 postgres valkey
version=$(jq -er .version package.json)
[[ $(docker run --rm "$image" --version) == "olp $version" ]]
[[ $(docker image inspect --format '{{.Config.User}}' "$image") == '65532:65532' ]]
docker run --rm --user 0 -v "$scratch/secrets:/secrets" "$postgres_image" sh -c 'chown 65532:65532 /secrets/* && chmod 0440 /secrets/*'
secret_args=(-v "$scratch/secrets:/secrets:ro"
  -e OLP_AUTH_HMAC_KEY_FILE=/secrets/auth.key
  -e OLP_MASTER_KEY_FILE=/secrets/master.json
  -e OLP_BOOTSTRAP_TOKEN_FILE=/secrets/bootstrap.token)
docker run --rm --network "${project}_default" --read-only --cap-drop=ALL --security-opt=no-new-privileges \
  -e OLP_DATABASE_URL='postgres://olp:olp-local@postgres/olp?sslmode=disable' "$image" migrate
for mode in all gateway control worker; do
  container="$project-$mode"
  containers+=("$container")
  docker run -d --name "$container" --network "${project}_default" --read-only --cap-drop=ALL --security-opt=no-new-privileges \
    --tmpfs /tmp:rw,nosuid,nodev,size=128m,mode=1777 \
    -p 127.0.0.1::8080 -p 127.0.0.1::9090 \
    -e OLP_DATABASE_URL='postgres://olp:olp-local@postgres/olp?sslmode=disable' \
    "${secret_args[@]}" -e OLP_VALKEY_URL='redis://:olp-local@valkey/0' "$image" "$mode" >/dev/null
  public=$(docker port "$container" 8080/tcp | head -n 1)
  private=$(docker port "$container" 9090/tcp | head -n 1)
  live=false
  for _ in {1..150}; do
    if curl --fail --silent "http://$private/health/live" >/dev/null; then live=true; break; fi
    [[ $(docker inspect --format '{{.State.Running}}' "$container") == true ]] || break
    sleep 0.1
  done
  [[ $live == true ]] || { echo "$mode did not become live" >&2; exit 1; }
  expected=200
  if [[ $mode == all || $mode == gateway ]]; then expected=503; fi
  status=000
  for _ in {1..100}; do
    status=$(curl --silent --output /dev/null --write-out '%{http_code}' "http://$private/health/ready" || echo 000)
    [[ $status == "$expected" ]] && break
    sleep 0.1
  done
  [[ $status == "$expected" ]] || { echo "$mode readiness: $status, expected $expected" >&2; exit 1; }
  if [[ $expected == 200 ]]; then
    docker exec "$container" /usr/local/bin/olp health-probe
  elif docker exec "$container" /usr/local/bin/olp health-probe; then
    echo 'Unpublished gateway passed readiness' >&2; exit 1
  fi
  if [[ $mode == all || $mode == control ]]; then
    curl --fail --silent "http://$public/api/v1/openapi.json" | cmp - management/management.json
    curl --fail --silent "http://$public/login" | grep -q 'svelte-root'
  fi
  if [[ $mode != worker ]]; then
    public_ready=$(curl --silent --output /dev/null --write-out '%{http_code}' "http://$public/health/ready" || echo 000)
    [[ $public_ready == 404 ]]
  else
    if curl --silent --max-time 1 "http://$public/" >/dev/null; then echo 'worker exposed a public listener' >&2; exit 1; fi
  fi
  docker stats --no-stream --format '{{json .}}' "$container"
  docker stop --time 40 "$container" >/dev/null
  [[ $(docker inspect --format '{{.State.ExitCode}}' "$container") == 0 ]]
  echo "qualified $expected_arch $mode: dependencies, private health, listener ownership, shutdown"
done
docker image inspect --format '{{json .}}' "$image"
