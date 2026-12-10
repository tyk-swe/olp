# shellcheck shell=bash

init_test_env() {
  if [[ -n ${test_scratch:-} ]]; then
    return 0
  fi
  test_scratch=$(mktemp -d)
  test_processes=()
  test_bg_pids=()
  test_bg_logs=()
  test_compose=()
  test_browser_db=""
  test_owns_services=false
  trap stop_services EXIT
  trap 'exit 130' INT
  trap 'exit 143' TERM
}

bg_run() {
  init_test_env
  local name="$1"
  shift
  local log="$test_scratch/$name.log"
  "$@" >"$log" 2>&1 &
  test_bg_pids+=("$!")
  test_bg_logs+=("$log")
}

wait_bg_job() {
  local pid="$1" log="$2" status=0
  wait "$pid" || status=$?
  if [[ $status -eq 0 ]]; then
    return 0
  fi
  [[ ! -s $log ]] || cat "$log" >&2
  return "$status"
}

wait_bg() {
  local status=0 index
  for index in "${!test_bg_pids[@]}"; do
    if ! wait_bg_job "${test_bg_pids[$index]}" "${test_bg_logs[$index]}"; then
      status=1
    fi
  done
  test_bg_pids=()
  test_bg_logs=()
  return "$status"
}

start_services() {
  init_test_env
  if [[ -n ${OLP_TEST_DATABASE_URL:-} && -n ${OLP_TEST_VALKEY_URL:-} ]]; then
    return 0
  fi
  test_owns_services=true
  test_compose=(docker compose -p "olp-test-$$" -f deploy/compose.dev.yaml -f deploy/compose.test.yaml)
  export OLP_POSTGRES_PORT=0 OLP_VALKEY_PORT=0
  "${test_compose[@]}" up -d --wait --wait-timeout 180 postgres valkey
  local postgres valkey
  postgres=$("${test_compose[@]}" port postgres 5432 | head -n 1)
  valkey=$("${test_compose[@]}" port valkey 6379 | head -n 1)
  export OLP_TEST_DATABASE_URL="postgres://olp:olp-local@$postgres/olp?sslmode=disable"
  export OLP_TEST_VALKEY_URL="redis://:olp-local@$valkey/0"
  OLP_TEST_POSTGRES_CONTAINER=$("${test_compose[@]}" ps -q postgres)
  export OLP_TEST_POSTGRES_CONTAINER
}

ensure_binary_path() {
  init_test_env
  if [[ -z ${OLP_TEST_BINARY:-} ]]; then
    export OLP_TEST_BINARY="$test_scratch/olp"
  fi
}

build_binary() {
  ensure_binary_path
  if [[ -x $OLP_TEST_BINARY ]]; then
    return 0
  fi
  local version
  version=$(jq -er .version package.json) || return
  CGO_ENABLED=1 go build -mod=readonly -trimpath -ldflags="-X main.Version=$version" -o "$OLP_TEST_BINARY" ./cmd/olp
}

build_vendor() {
  init_test_env
  go build -mod=readonly -trimpath -o "$test_scratch/vendor" ./tests/harness/cmd/vendor
}

build_console() {
  pnpm --dir console api:generate && pnpm --dir console build
}

free_ports() {
  python3 -c '
import socket, sys
socks = []
for _ in range(int(sys.argv[1])):
    s = socket.socket()
    s.bind(("127.0.0.1", 0))
    socks.append(s)
print(" ".join(str(s.getsockname()[1]) for s in socks))
for s in socks:
    s.close()
' "$1"
}

launch_console_stack() {
  init_test_env
  # shellcheck source=scripts/secrets.sh
  source scripts/secrets.sh "$test_scratch/secrets"
  local public_port private_port vendor_port public private vendor olp_pid vendor_pid db_url
  read -r public_port private_port vendor_port <<<"$(free_ports 3)"
  public=127.0.0.1:$public_port
  private=127.0.0.1:$private_port
  vendor=127.0.0.1:$vendor_port
  db_url=$OLP_TEST_DATABASE_URL
  if [[ -n ${OLP_TEST_POSTGRES_CONTAINER:-} ]]; then
    test_browser_db="test_browser_$$"
    docker exec "$OLP_TEST_POSTGRES_CONTAINER" psql -U olp -d olp -v ON_ERROR_STOP=1 -q -c "CREATE DATABASE $test_browser_db"
    db_url="${OLP_TEST_DATABASE_URL/\/olp\?/\/$test_browser_db?}"
  fi
  export OLP_DATABASE_URL=$db_url OLP_VALKEY_URL=$OLP_TEST_VALKEY_URL
  export OLP_LISTEN_ADDR=$public OLP_OBSERVABILITY_LISTEN_ADDR=$private OLP_PUBLIC_ORIGIN=http://$public
  export OLP_CONSOLE_DIR=console/build OLP_MEDIA_SPOOL_DIR=$test_scratch/spool
  export OLP_PROVIDER_EGRESS_ALLOW_CIDRS=127.0.0.0/8 OLP_PROVIDER_EGRESS_ALLOW_HTTP_HOSTS=127.0.0.1
  export OLP_SHUTDOWN_TIMEOUT=2s OLP_LOG_LEVEL=warn
  "$OLP_TEST_BINARY" migrate >/dev/null
  "$OLP_TEST_BINARY" all >"$test_scratch/olp.log" 2>&1 &
  olp_pid=$!
  test_processes+=("$olp_pid")
  "$test_scratch/vendor" -listen "$vendor" >"$test_scratch/vendor.log" 2>&1 &
  vendor_pid=$!
  test_processes+=("$vendor_pid")
  local ready=false
  for _ in {1..6000}; do
    if ! kill -0 "$olp_pid" 2>/dev/null; then
      echo 'olp exited before becoming live' >&2
      return 1
    fi
    if ! kill -0 "$vendor_pid" 2>/dev/null; then
      echo 'fixture vendor exited before becoming ready' >&2
      return 1
    fi
    if curl --silent --fail --output /dev/null "http://$private/health/live" &&
      curl --silent --fail --output /dev/null "http://$vendor/fixture"; then
      ready=true
      break
    fi
    sleep 0.02
  done
  [[ $ready == true ]] || { echo 'olp did not become live in time' >&2; return 1; }
  export OLP_E2E_ORIGIN=http://$public OLP_E2E_VENDOR=http://$vendor
  OLP_E2E_SETUP_TOKEN=$(<"$OLP_BOOTSTRAP_TOKEN_FILE")
  export OLP_E2E_SETUP_TOKEN
}

stop_services() {
  local status=$?
  trap - EXIT INT TERM
  if [[ $status -ne 0 ]]; then
    [[ ! -s ${test_scratch:-}/olp.log ]] || tail -n 40 "$test_scratch/olp.log" >&2
    [[ ! -s ${test_scratch:-}/vendor.log ]] || tail -n 40 "$test_scratch/vendor.log" >&2
  fi
  if [[ ${#test_bg_pids[@]} -gt 0 ]]; then
    kill "${test_bg_pids[@]}" 2>/dev/null || true
    wait "${test_bg_pids[@]}" 2>/dev/null || true
  fi
  if [[ ${#test_processes[@]} -gt 0 ]]; then
    kill "${test_processes[@]}" 2>/dev/null || true
    wait "${test_processes[@]}" 2>/dev/null || true
  fi
  if [[ ${test_owns_services:-false} == true ]]; then
    "${test_compose[@]}" down --volumes --remove-orphans >/dev/null 2>&1 || true
  elif [[ -n ${test_browser_db:-} && -n ${OLP_TEST_POSTGRES_CONTAINER:-} ]]; then
    docker exec "$OLP_TEST_POSTGRES_CONTAINER" psql -U olp -d olp -q -c "DROP DATABASE IF EXISTS $test_browser_db WITH (FORCE)" >/dev/null 2>&1 || true
  fi
  rm -rf -- "${test_scratch:-}"
  exit "$status"
}
