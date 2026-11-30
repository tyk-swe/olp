# shellcheck shell=bash

report_timing() {
  local name=$1 ran=$2 wall=${3:-}
  if [[ -n $wall ]]; then
    printf '%s: ran %ss (%ss wall with builds)\n' "$name" "$ran" "$wall"
  else
    printf '%s: ran %ss\n' "$name" "$ran"
  fi | tee -a "${GITHUB_STEP_SUMMARY:-/dev/null}"
}

take_test_slot() {
  local name=$1
  exec 9>"/tmp/olp-test-slot-$(id -u)-${name// /-}.lock"
  flock --nonblock 9 && return
  printf '%s: waiting for another checkout to finish this suite\n' "$name" >&2
  flock 9
}

release_test_slot() {
  exec 9>&-
}

go_test() {
  go test -mod=readonly -count=1 -shuffle=on "$@"
}

cached_unit_tests() {
  local packages group destination status=0
  local -a paths
  if ! packages=$(go list -mod=readonly ./... | LC_ALL=C sort | awk -F / '{
    name = $NF ~ /^v([2-9]|[1-9][0-9]+)$/ ? $(NF-1) : $NF
    print ++groups[name], $0
  }'); then
    go_test "$@" ./...
    return
  fi
  while read -r group; do
    destination="$test_cache_dir/unit/$group"
    mkdir -p "$destination" || return
    mapfile -t paths < <(awk -v group="$group" '$1 == group {print $2}' <<< "$packages")
    go_test "$@" -ldflags=-w -o "$destination" "${paths[@]}" || status=$?
  done < <(awk '{print $1}' <<< "$packages" | sort -nu)
  return "$status"
}

run_go_tests() {
  local name=$1
  shift
  if [[ -z ${OLP_TEST_RUN_DIR:-} || -n $(go env GOFLAGS) ]]; then
    go_test "$@"
    return
  fi
  case $name in
    'unit go')
      cached_unit_tests "${@:1:$#-1}"
      ;;
    integration|'e2e api')
      mkdir -p "$test_cache_dir" || return
      go_test -ldflags=-w -o "$test_cache_dir/${name// /-}.test" "$@"
      ;;
    *)
      go_test "$@"
      ;;
  esac
}

go_suite() {
  local name=$1
  shift
  take_test_slot "$name"
  local log status=0 began=$SECONDS
  log=$(mktemp)
  test_temp_files+=("$log")
  run_go_tests "$name" "$@" 2>&1 9>&- |
    awk '!/\[no test files\]$/ { print; fflush() }' 9>&- | tee "$log" 9>&- || status=$?
  release_test_slot
  local package_seconds
  package_seconds=$(awk '($1 == "ok" || $1 == "FAIL") && $3 ~ /^[0-9.]+s$/ { sum += $3 } END { printf "%.1f", sum }' "$log")
  rm -f -- "$log"
  [ "$status" -eq 0 ] || return "$status"
  report_timing "$name" "$package_seconds" "$((SECONDS - began))"
}

timed_suite() {
  local name=$1
  shift
  take_test_slot "$name"
  local status=0 began=$SECONDS
  "$@" 9>&- || status=$?
  release_test_slot
  [ "$status" -eq 0 ] || return "$status"
  report_timing "$name" "$((SECONDS - began))"
}

test_temp_files=()
test_cache_dir="$PWD/.local/test-cache"

cleanup_temp_files() {
  local status=$?
  trap - EXIT INT TERM
  if [[ ${#test_temp_files[@]} -gt 0 ]]; then
    rm -f -- "${test_temp_files[@]}"
  fi
  exit "$status"
}

trap cleanup_temp_files EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

prepare_services() {
  test_scratch=$(mktemp -d)
  test_console_scratch=
  test_processes=()
  test_build_pids=()
  test_build_logs=()
  test_compose=(docker compose -p "olp-test-$$" -f deploy/compose.dev.yaml -f deploy/compose.test.yaml)
  export OLP_POSTGRES_PORT=0 OLP_VALKEY_PORT=0
  trap stop_services EXIT
  trap 'exit 130' INT
  trap 'exit 143' TERM
}

start_service_containers() {
  "${test_compose[@]}" up -d --wait --wait-timeout 180 postgres valkey
  local postgres valkey
  postgres=$("${test_compose[@]}" port postgres 5432 | head -n 1)
  valkey=$("${test_compose[@]}" port valkey 6379 | head -n 1)
  export OLP_TEST_DATABASE_URL="postgres://olp:olp-local@$postgres/olp?sslmode=disable"
  export OLP_TEST_VALKEY_URL="redis://:olp-local@$valkey/0"
}

start_services() {
  prepare_services
  start_service_containers
}

start_build() {
  local log="$test_scratch/$1-build.log"
  shift
  "$@" >"$log" 2>&1 &
  test_build_logs+=("$log")
  test_build_pids+=("$!")
}

finish_builds() {
  local status=0 index
  for index in "${!test_build_pids[@]}"; do
    if wait "${test_build_pids[$index]}"; then
      continue
    fi
    cat "${test_build_logs[$index]}" >&2
    status=1
  done
  test_build_pids=()
  test_build_logs=()
  return "$status"
}

compile_test_binary() {
  local version
  version=$(jq -er .version package.json) || return
  CGO_ENABLED=1 go build -mod=readonly -trimpath -ldflags="-X main.Version=$version" -o "$1" ./cmd/olp
}

prepare_test_binary() (
  mkdir -p "$test_cache_dir"
  exec 8>"$test_cache_dir/build.lock"
  flock 8
  compile_test_binary "$test_cache_dir/olp"
  cp -- "$test_cache_dir/olp" "$OLP_TEST_RUN_DIR/"
)

start_binary_build() {
  if [[ -n ${OLP_TEST_RUN_DIR:-} ]]; then
    export OLP_TEST_BINARY="$OLP_TEST_RUN_DIR/olp"
    return
  fi
  export OLP_TEST_BINARY="$test_scratch/olp"
  start_build olp compile_test_binary "$OLP_TEST_BINARY"
}

build_binary() {
  start_binary_build
  finish_builds
}

start_vendor_build() {
  start_build vendor go build -mod=readonly -trimpath -o "$test_scratch/vendor" ./tests/harness/cmd/vendor
}

start_console_build() {
  if [[ -n ${OLP_TEST_RUN_DIR:-} ]]; then
    mkdir -p console/.svelte-kit
    test_console_scratch=$(mktemp -d "$PWD/console/.svelte-kit/olp-e2e.XXXXXX")
    start_build console env OLP_TEST_BROWSER_BUILD_DIR="$test_console_scratch" \
      UV_THREADPOOL_SIZE="${UV_THREADPOOL_SIZE:-8}" pnpm --dir console build
    return
  fi
  start_build console pnpm --dir console build
}

free_port() {
  python3 -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])'
}

launch_console_stack() {
  # shellcheck source=scripts/secrets.sh
  source scripts/secrets.sh "$test_scratch/secrets"
  local public private vendor olp_pid vendor_pid console_dir
  public=127.0.0.1:$(free_port)
  private=127.0.0.1:$(free_port)
  vendor=127.0.0.1:$(free_port)
  export OLP_DATABASE_URL=$OLP_TEST_DATABASE_URL OLP_VALKEY_URL=$OLP_TEST_VALKEY_URL
  export OLP_LISTEN_ADDR=$public OLP_OBSERVABILITY_LISTEN_ADDR=$private OLP_PUBLIC_ORIGIN=http://$public
  console_dir=${test_console_scratch:+$test_console_scratch/site}
  export OLP_CONSOLE_DIR="${console_dir:-console/build}" OLP_MEDIA_SPOOL_DIR=$test_scratch/spool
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
  for _ in {1..2400}; do
    if ! kill -0 "$olp_pid" 2>/dev/null; then
      echo 'olp exited before becoming live' >&2
      return 1
    fi
    if ! kill -0 "$vendor_pid" 2>/dev/null; then
      echo 'fixture vendor exited before becoming ready' >&2
      return 1
    fi
    if curl --silent --fail --output /dev/null "http://$private/health/live"; then
      ready=true
      break
    fi
    sleep 0.05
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
  if [[ ${#test_build_pids[@]} -gt 0 ]]; then
    kill "${test_build_pids[@]}" 2>/dev/null || true
    wait "${test_build_pids[@]}" 2>/dev/null || true
  fi
  if [[ ${#test_processes[@]} -gt 0 ]]; then
    kill "${test_processes[@]}" 2>/dev/null || true
    wait "${test_processes[@]}" 2>/dev/null || true
  fi
  if [[ ${#test_temp_files[@]} -gt 0 ]]; then
    rm -f -- "${test_temp_files[@]}"
  fi
  "${test_compose[@]}" down --volumes --remove-orphans >/dev/null 2>&1 || true
  if [[ -n $test_console_scratch ]]; then
    rm -rf -- "$test_console_scratch"
  fi
  rm -rf -- "${test_scratch:-}"
  exit "$status"
}
