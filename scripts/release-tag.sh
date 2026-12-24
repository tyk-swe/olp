#!/usr/bin/env bash
set -euo pipefail

release_tags() {
  gh api --paginate "repos/$GITHUB_REPOSITORY/releases" --jq '.[] | select(.draft == false and .prerelease == false) | .tag_name'
}

case ${1:-} in
  latest)
    # GraphQL variables are supplied by gh, not the shell.
    # shellcheck disable=SC2016
    tag=$(gh api graphql \
      -f query='query($owner: String!, $name: String!) { repository(owner: $owner, name: $name) { latestRelease { tagName } } }' \
      -f owner="${GITHUB_REPOSITORY%%/*}" \
      -f name="${GITHUB_REPOSITORY#*/}" \
      --jq '.data.repository.latestRelease.tagName // empty')
    if [[ -z $tag ]]; then
      exit 0
    fi
    [[ $tag =~ ^v0\.[0-9]+\.[0-9]+$ ]] || { printf 'Unexpected published release tag: %s\n' "$tag" >&2; exit 1; }
    printf '%s\n' "$tag"
    ;;
  require-unpublished)
    tag=${2:?release tag is required}
    releases=$(release_tags)
    if grep -Fxq -- "$tag" <<<"$releases"; then
      printf 'Release %s already exists. Published artifacts cannot be replaced.\n' "$tag" >&2
      exit 1
    fi
    ;;
  minor-alias)
    tag=${2:?release tag is required}
    [[ $tag =~ ^v0\.[0-9]+\.[0-9]+$ ]] || exit 2
    releases=$(release_tags)
    minor=${tag%.*}
    newest=$(printf '%s\n' "$tag" "$releases" | awk -v prefix="$minor." '
      index($0, prefix) == 1 && substr($0, length(prefix) + 1) ~ /^[0-9]+$/
    ' | sort -V | tail -n 1)
    if [[ $newest == "$tag" ]]; then
      printf '%s\n' "${minor#v}"
    fi
    ;;
  *)
    printf 'usage: release-tag.sh latest|require-unpublished|minor-alias [tag]\n' >&2
    exit 2
    ;;
esac
