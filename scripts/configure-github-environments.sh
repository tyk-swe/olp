#!/usr/bin/env bash
set -euo pipefail

# Provision and verify the `release` and `catalog-drift` GitHub Actions
# environments without modifying unrelated environments (such as `copilot` or
# `live-providers`) or handling raw secret values on the command line.

readonly RELEASE_ENV="release"
readonly RELEASE_POLICY_TYPE="tag"
readonly RELEASE_POLICY_NAME="v0.*"
readonly RELEASE_SECRET="OLP_SIGNING_KEY"
readonly RELEASE_VARIABLE="OLP_SIGNING_KEY_ID"

readonly CATALOG_DRIFT_ENV="catalog-drift"
readonly CATALOG_DRIFT_POLICY_TYPE="branch"
readonly CATALOG_DRIFT_POLICY_NAME="main"
readonly CATALOG_DRIFT_WORKFLOW="catalog-drift.yml"
readonly CATALOG_DRIFT_SECRETS=(
  "OLP_LIVE_OPENAI_API_KEY"
  "OLP_LIVE_ANTHROPIC_API_KEY"
  "OLP_LIVE_GEMINI_API_KEY"
  "OLP_LIVE_MISTRAL_API_KEY"
  "OLP_LIVE_GROQ_API_KEY"
  "OLP_LIVE_XAI_API_KEY"
  "OLP_LIVE_DEEPSEEK_API_KEY"
  "OLP_LIVE_CEREBRAS_API_KEY"
  "OLP_LIVE_MOONSHOT_API_KEY"
)

usage() {
  cat <<'EOF'
Usage: configure-github-environments.sh [--check | --apply] [--cancel-stale-runs] [--repo owner/name]

Audit or provision the `release` and `catalog-drift` GitHub Actions environments
according to docs/develop/catalog.md.

Options:
  --check               Read-only audit mode (default). Exits 0 only when all
                        policies, required secrets/variables, duplicate checks,
                        and stale catalog-drift run checks pass.
  --apply               Create or update `release` and `catalog-drift`
                        environments and reconcile their deployment branch/tag
                        policies. Requires repository admin permissions.
  --cancel-stale-runs   Cancel waiting and queued catalog-drift.yml workflow
                        runs (only valid with --apply).
  --repo owner/name     Target GitHub repository (defaults to active gh repo).
  -h, --help            Show this help text.

Secret values are never accepted as CLI arguments or printed by this script.
Use interactive `gh secret set --env` prompts or standard input to set secrets.
EOF
}

require_tool() {
  local tool=$1
  if ! command -v "$tool" >/dev/null 2>&1; then
    printf 'error: required tool %q is not installed or not on PATH\n' "$tool" >&2
    exit 1
  fi
}

resolve_repo() {
  local requested=$1
  if [[ -n $requested ]]; then
    if [[ ! $requested =~ ^[^/]+/[^/]+$ ]]; then
      printf 'error: --repo must be in owner/name format, got %q\n' "$requested" >&2
      exit 2
    fi
    printf '%s\n' "$requested"
    return
  fi

  local detected
  if ! detected=$(gh repo view --json nameWithOwner --jq '.nameWithOwner' 2>/dev/null) || [[ -z $detected ]]; then
    printf 'error: unable to determine repository from gh; pass --repo owner/name\n' >&2
    exit 1
  fi
  printf '%s\n' "$detected"
}

# Fetch an environment JSON payload. Prints the JSON to stdout and returns 0 if
# it exists, returns 1 if HTTP 404 (not found), and exits 1 on other API errors.
fetch_environment() {
  local repo=$1
  local env_name=$2
  local err_file
  err_file=$(mktemp)
  local body
  if body=$(gh api "repos/$repo/environments/$env_name" 2>"$err_file"); then
    rm -f "$err_file"
    printf '%s\n' "$body"
    return 0
  fi

  local err_text
  err_text=$(<"$err_file")
  rm -f "$err_file"
  if grep -Eq 'HTTP 404|404 Not Found' <<<"$err_text"; then
    return 1
  fi

  printf 'error: failed to read environment %q in %s:\n%s\n' "$env_name" "$repo" "$err_text" >&2
  exit 1
}

list_branch_policies() {
  local repo=$1
  local env_name=$2
  gh api --paginate "repos/$repo/environments/$env_name/deployment-branch-policies" \
    --jq '.branch_policies[]?' | jq -s '.'
}

list_env_secrets() {
  local repo=$1
  local env_name=$2
  gh api --paginate "repos/$repo/environments/$env_name/secrets" --jq '.secrets[]?.name'
}

list_env_variables() {
  local repo=$1
  local env_name=$2
  gh api --paginate "repos/$repo/environments/$env_name/variables" --jq '.variables[]?.name'
}

list_repo_secrets() {
  local repo=$1
  gh api --paginate "repos/$repo/actions/secrets" --jq '.secrets[]?.name'
}

list_repo_variables() {
  local repo=$1
  gh api --paginate "repos/$repo/actions/variables" --jq '.variables[]?.name'
}

list_stale_catalog_drift_runs() {
  local repo=$1
  local status
  for status in waiting queued; do
    gh api --paginate "repos/$repo/actions/workflows/$CATALOG_DRIFT_WORKFLOW/runs?status=$status&per_page=100" \
      --jq '.workflow_runs[]? | "\(.id)\t\(.status)\t\(.created_at // "")"'
  done
}

name_present() {
  local needle=$1
  local haystack=$2
  [[ -n $haystack ]] && grep -Fxq -- "$needle" <<<"$haystack"
}

apply_environment() {
  local repo=$1
  local env_name=$2
  local want_type=$3
  local want_name=$4
  local clear_reviewers=$5

  local payload
  if [[ $clear_reviewers == "true" ]]; then
    payload='{"reviewers":[],"deployment_branch_policy":{"protected_branches":false,"custom_branch_policies":true}}'
  else
    payload='{"deployment_branch_policy":{"protected_branches":false,"custom_branch_policies":true}}'
  fi

  printf 'apply: ensuring environment %q in %s\n' "$env_name" "$repo"
  gh api --method PUT "repos/$repo/environments/$env_name" \
    -H "Accept: application/vnd.github+json" \
    --input - <<<"$payload" >/dev/null

  local policies
  policies=$(list_branch_policies "$repo" "$env_name")

  local has_wanted
  has_wanted=$(jq -r --arg name "$want_name" --arg type "$want_type" \
    '[.[] | select(.name == $name and (.type // "branch") == $type)] | length' <<<"$policies")

  if [[ $has_wanted -eq 0 ]]; then
    printf 'apply: adding %s policy %q to environment %q\n' "$want_type" "$want_name" "$env_name"
    local create_payload
    create_payload=$(jq -cn --arg name "$want_name" --arg type "$want_type" '{name: $name, type: $type}')
    gh api --method POST "repos/$repo/environments/$env_name/deployment-branch-policies" \
      -H "Accept: application/vnd.github+json" \
      --input - <<<"$create_payload" >/dev/null
  fi

  local extra_lines
  extra_lines=$(jq -r --arg name "$want_name" --arg type "$want_type" \
    '.[] | select(.name != $name or (.type // "branch") != $type) | "\(.id)\t\(.type // "branch")\t\(.name)"' <<<"$policies")

  if [[ -n $extra_lines ]]; then
    local policy_id policy_type policy_name
    while IFS=$'\t' read -r policy_id policy_type policy_name; do
      [[ -n $policy_id ]] || continue
      printf 'apply: removing extraneous %s policy %q (id %s) from environment %q\n' \
        "$policy_type" "$policy_name" "$policy_id" "$env_name"
      gh api --method DELETE "repos/$repo/environments/$env_name/deployment-branch-policies/$policy_id" \
        -H "Accept: application/vnd.github+json" >/dev/null
    done <<<"$extra_lines"
  fi
}

cancel_stale_runs() {
  local repo=$1
  local runs
  runs=$(list_stale_catalog_drift_runs "$repo")
  if [[ -z $runs ]]; then
    printf 'apply: no waiting or queued %s runs to cancel\n' "$CATALOG_DRIFT_WORKFLOW"
    return
  fi

  local run_id run_status run_created
  while IFS=$'\t' read -r run_id run_status run_created; do
    [[ -n $run_id ]] || continue
    printf 'apply: cancelling %s run %s (status=%s created_at=%s)\n' \
      "$CATALOG_DRIFT_WORKFLOW" "$run_id" "$run_status" "${run_created:-unknown}"
    gh api --method POST "repos/$repo/actions/runs/$run_id/cancel" \
      -H "Accept: application/vnd.github+json" >/dev/null
  done <<<"$runs"
}

audit_repo() {
  local repo=$1
  local issues=0

  printf 'check: auditing GitHub environments in %s\n' "$repo"

  local repo_secrets repo_vars
  repo_secrets=$(list_repo_secrets "$repo")
  repo_vars=$(list_repo_variables "$repo")

  # --- release environment ---
  local release_json
  if ! release_json=$(fetch_environment "$repo" "$RELEASE_ENV"); then
    printf 'FAIL [release]: environment %q does not exist\n' "$RELEASE_ENV"
    printf '  remediation: ./scripts/configure-github-environments.sh --apply --repo %s\n' "$repo"
    issues=$((issues + 1))
  else
    local rel_protected rel_custom
    rel_protected=$(jq -r '.deployment_branch_policy.protected_branches // false' <<<"$release_json")
    rel_custom=$(jq -r '.deployment_branch_policy.custom_branch_policies // false' <<<"$release_json")
    if [[ $rel_protected != "false" || $rel_custom != "true" ]]; then
      printf 'FAIL [release]: deployment_branch_policy must have protected_branches=false and custom_branch_policies=true (got protected_branches=%s custom_branch_policies=%s)\n' \
        "$rel_protected" "$rel_custom"
      printf '  remediation: ./scripts/configure-github-environments.sh --apply --repo %s\n' "$repo"
      issues=$((issues + 1))
    else
      local rel_policies rel_count rel_exact
      rel_policies=$(list_branch_policies "$repo" "$RELEASE_ENV")
      rel_count=$(jq -r 'length' <<<"$rel_policies")
      rel_exact=$(jq -r --arg name "$RELEASE_POLICY_NAME" --arg type "$RELEASE_POLICY_TYPE" \
        '[.[] | select(.name == $name and (.type // "branch") == $type)] | length' <<<"$rel_policies")
      if [[ $rel_count -ne 1 || $rel_exact -ne 1 ]]; then
        local rel_summary
        rel_summary=$(jq -r '[.[] | "\(.type // "branch"):\(.name)"] | join(", ")' <<<"$rel_policies")
        printf 'FAIL [release]: expected deployment policy [%s:%s] only, got [%s]\n' \
          "$RELEASE_POLICY_TYPE" "$RELEASE_POLICY_NAME" "$rel_summary"
        printf '  remediation: ./scripts/configure-github-environments.sh --apply --repo %s\n' "$repo"
        issues=$((issues + 1))
      else
        printf 'OK   [release]: deployment policy restricted to %s %q only\n' \
          "$RELEASE_POLICY_TYPE" "$RELEASE_POLICY_NAME"
      fi
    fi

    local rel_secrets rel_vars
    rel_secrets=$(list_env_secrets "$repo" "$RELEASE_ENV")
    rel_vars=$(list_env_variables "$repo" "$RELEASE_ENV")

    if name_present "$RELEASE_SECRET" "$rel_secrets"; then
      printf 'OK   [release]: secret %s is configured\n' "$RELEASE_SECRET"
    else
      printf 'FAIL [release]: missing environment secret %s\n' "$RELEASE_SECRET"
      printf '  remediation: gh secret set %s --env %s --repo %s\n' "$RELEASE_SECRET" "$RELEASE_ENV" "$repo"
      issues=$((issues + 1))
    fi

    if name_present "$RELEASE_VARIABLE" "$rel_vars"; then
      printf 'OK   [release]: variable %s is configured\n' "$RELEASE_VARIABLE"
    else
      printf 'FAIL [release]: missing environment variable %s\n' "$RELEASE_VARIABLE"
      printf '  remediation: gh variable set %s --env %s --repo %s --body <key-id>\n' \
        "$RELEASE_VARIABLE" "$RELEASE_ENV" "$repo"
      issues=$((issues + 1))
    fi
  fi

  if name_present "$RELEASE_SECRET" "$repo_secrets"; then
    printf 'FAIL [repository]: repository-level secret %s duplicates %s environment secret\n' \
      "$RELEASE_SECRET" "$RELEASE_ENV"
    printf '  remediation: gh secret delete %s --repo %s\n' "$RELEASE_SECRET" "$repo"
    issues=$((issues + 1))
  else
    printf 'OK   [repository]: no repository-level duplicate of %s\n' "$RELEASE_SECRET"
  fi

  if name_present "$RELEASE_VARIABLE" "$repo_vars"; then
    printf 'FAIL [repository]: repository-level variable %s duplicates %s environment variable\n' \
      "$RELEASE_VARIABLE" "$RELEASE_ENV"
    printf '  remediation: gh variable delete %s --repo %s\n' "$RELEASE_VARIABLE" "$repo"
    issues=$((issues + 1))
  else
    printf 'OK   [repository]: no repository-level duplicate of %s\n' "$RELEASE_VARIABLE"
  fi

  # --- catalog-drift environment ---
  local drift_json
  if ! drift_json=$(fetch_environment "$repo" "$CATALOG_DRIFT_ENV"); then
    printf 'FAIL [catalog-drift]: environment %q does not exist\n' "$CATALOG_DRIFT_ENV"
    printf '  remediation: ./scripts/configure-github-environments.sh --apply --repo %s\n' "$repo"
    issues=$((issues + 1))
  else
    local drift_reviewers
    drift_reviewers=$(jq -r '[.protection_rules[]? | select(.type == "required_reviewers") | (.reviewers // []) | length] | add // 0' <<<"$drift_json")
    if [[ $drift_reviewers -ne 0 ]]; then
      printf 'FAIL [catalog-drift]: expected 0 required reviewers, got %s\n' "$drift_reviewers"
      printf '  remediation: ./scripts/configure-github-environments.sh --apply --repo %s\n' "$repo"
      issues=$((issues + 1))
    else
      printf 'OK   [catalog-drift]: required reviewers count is 0\n'
    fi

    local drift_protected drift_custom
    drift_protected=$(jq -r '.deployment_branch_policy.protected_branches // false' <<<"$drift_json")
    drift_custom=$(jq -r '.deployment_branch_policy.custom_branch_policies // false' <<<"$drift_json")
    if [[ $drift_protected != "false" || $drift_custom != "true" ]]; then
      printf 'FAIL [catalog-drift]: deployment_branch_policy must have protected_branches=false and custom_branch_policies=true (got protected_branches=%s custom_branch_policies=%s)\n' \
        "$drift_protected" "$drift_custom"
      printf '  remediation: ./scripts/configure-github-environments.sh --apply --repo %s\n' "$repo"
      issues=$((issues + 1))
    else
      local drift_policies drift_count drift_exact
      drift_policies=$(list_branch_policies "$repo" "$CATALOG_DRIFT_ENV")
      drift_count=$(jq -r 'length' <<<"$drift_policies")
      drift_exact=$(jq -r --arg name "$CATALOG_DRIFT_POLICY_NAME" --arg type "$CATALOG_DRIFT_POLICY_TYPE" \
        '[.[] | select(.name == $name and (.type // "branch") == $type)] | length' <<<"$drift_policies")
      if [[ $drift_count -ne 1 || $drift_exact -ne 1 ]]; then
        local drift_summary
        drift_summary=$(jq -r '[.[] | "\(.type // "branch"):\(.name)"] | join(", ")' <<<"$drift_policies")
        printf 'FAIL [catalog-drift]: expected deployment policy [%s:%s] only, got [%s]\n' \
          "$CATALOG_DRIFT_POLICY_TYPE" "$CATALOG_DRIFT_POLICY_NAME" "$drift_summary"
        printf '  remediation: ./scripts/configure-github-environments.sh --apply --repo %s\n' "$repo"
        issues=$((issues + 1))
      else
        printf 'OK   [catalog-drift]: deployment policy restricted to %s %q only\n' \
          "$CATALOG_DRIFT_POLICY_TYPE" "$CATALOG_DRIFT_POLICY_NAME"
      fi
    fi

    local drift_secrets
    drift_secrets=$(list_env_secrets "$repo" "$CATALOG_DRIFT_ENV")
    local secret_name missing_count=0
    for secret_name in "${CATALOG_DRIFT_SECRETS[@]}"; do
      if ! name_present "$secret_name" "$drift_secrets"; then
        printf 'FAIL [catalog-drift]: missing environment secret %s\n' "$secret_name"
        printf '  remediation: gh secret set %s --env %s --repo %s\n' \
          "$secret_name" "$CATALOG_DRIFT_ENV" "$repo"
        missing_count=$((missing_count + 1))
        issues=$((issues + 1))
      fi
    done
    if [[ $missing_count -eq 0 ]]; then
      printf 'OK   [catalog-drift]: all %d required OLP_LIVE_*_API_KEY secrets are configured\n' \
        "${#CATALOG_DRIFT_SECRETS[@]}"
    fi
  fi

  # --- stale catalog-drift runs ---
  local stale_runs
  stale_runs=$(list_stale_catalog_drift_runs "$repo")
  if [[ -n $stale_runs ]]; then
    local run_id run_status run_created
    while IFS=$'\t' read -r run_id run_status run_created; do
      [[ -n $run_id ]] || continue
      printf 'FAIL [catalog-drift]: stale %s run %s is still %s (created_at=%s)\n' \
        "$CATALOG_DRIFT_WORKFLOW" "$run_id" "$run_status" "${run_created:-unknown}"
      issues=$((issues + 1))
    done <<<"$stale_runs"
    printf '  remediation: ./scripts/configure-github-environments.sh --apply --cancel-stale-runs --repo %s\n' "$repo"
  else
    printf 'OK   [catalog-drift]: no waiting or queued %s runs\n' "$CATALOG_DRIFT_WORKFLOW"
  fi

  if [[ $issues -gt 0 ]]; then
    printf 'summary: %d compliance issue(s) found in %s\n' "$issues" "$repo"
    return 1
  fi

  printf 'summary: all GitHub environment checks passed for %s\n' "$repo"
  return 0
}

main() {
  local mode=""
  local cancel_stale="false"
  local repo_arg=""

  while [[ $# -gt 0 ]]; do
    case $1 in
      --check)
        if [[ -n $mode && $mode != "check" ]]; then
          printf 'error: cannot combine --check and --apply\n' >&2
          exit 2
        fi
        mode="check"
        shift
        ;;
      --apply)
        if [[ -n $mode && $mode != "apply" ]]; then
          printf 'error: cannot combine --check and --apply\n' >&2
          exit 2
        fi
        mode="apply"
        shift
        ;;
      --cancel-stale-runs)
        cancel_stale="true"
        shift
        ;;
      --repo)
        if [[ $# -lt 2 || -z $2 ]]; then
          printf 'error: --repo requires an owner/name argument\n' >&2
          exit 2
        fi
        repo_arg=$2
        shift 2
        ;;
      --repo=*)
        repo_arg=${1#--repo=}
        if [[ -z $repo_arg ]]; then
          printf 'error: --repo requires an owner/name argument\n' >&2
          exit 2
        fi
        shift
        ;;
      -h|--help)
        usage
        exit 0
        ;;
      *)
        printf 'error: unknown argument %q\n' "$1" >&2
        usage >&2
        exit 2
        ;;
    esac
  done

  if [[ -z $mode ]]; then
    mode="check"
  fi

  if [[ $cancel_stale == "true" && $mode != "apply" ]]; then
    printf 'error: --cancel-stale-runs requires --apply\n' >&2
    exit 2
  fi

  require_tool gh
  require_tool jq

  local repo
  repo=$(resolve_repo "$repo_arg")

  if [[ $mode == "apply" ]]; then
    apply_environment "$repo" "$RELEASE_ENV" "$RELEASE_POLICY_TYPE" "$RELEASE_POLICY_NAME" "false"
    apply_environment "$repo" "$CATALOG_DRIFT_ENV" "$CATALOG_DRIFT_POLICY_TYPE" "$CATALOG_DRIFT_POLICY_NAME" "true"
    if [[ $cancel_stale == "true" ]]; then
      cancel_stale_runs "$repo"
    fi
    if ! audit_repo "$repo"; then
      printf 'apply: environment policies applied; complete the remaining manual remediation items above and rerun with --check\n'
    fi
    return 0
  fi

  audit_repo "$repo"
}

main "$@"
