#!/usr/bin/env bash
set -euo pipefail

git config user.name "github-actions[bot]"
git config user.email "41898282+github-actions[bot]@users.noreply.github.com"
tag_ref="refs/tags/$NEW_VERSION"
head=$(git rev-parse HEAD)
require_release_commit() {
  local commit
  commit=$(git rev-parse --verify "$1^{commit}")
  if [[ "$commit" != "$head" ]]; then
    printf '%s tag %s points at %s, expected %s\n' "$2" "$NEW_VERSION" "$commit" "$head" >&2
    exit 1
  fi
}

local_tag=$(git tag --list "$NEW_VERSION")
if [[ -n "$local_tag" ]]; then
  require_release_commit "$tag_ref" local
fi
if git ls-remote --exit-code --refs origin "$tag_ref" > /dev/null; then
  # FETCH_HEAD lets us check the remote commit without replacing a local tag.
  git fetch --no-tags --refmap= origin "$tag_ref"
  require_release_commit FETCH_HEAD remote
else
  status=$?
  # ls-remote returns 2 for a missing ref. Transport failures must stop the release.
  if [[ $status != 2 ]]; then exit "$status"; fi
  if [[ -z "$local_tag" ]]; then
    git tag -a "$NEW_VERSION" -m "Release $NEW_VERSION" "$head"
  fi
  git push origin "$tag_ref:$tag_ref"
fi

assets=(bin/rdtui-* bin/checksums.txt)
# A failed lookup is not a missing release. The paginated list includes drafts
# for this workflow's write token and also supplies the stable release history.
releases=$(gh api 'repos/{owner}/{repo}/releases?per_page=100' --paginate --jq '
  .[] | [.tag_name, .draft, .prerelease] | @tsv
')
release_is_draft=false
published_stable=()
stable_pattern='^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$'
while IFS=$'\t' read -r tag draft prerelease; do
  if [[ "$tag" == "$NEW_VERSION" ]]; then
    if [[ "$draft" == false ]]; then
      gh release upload "$NEW_VERSION" "${assets[@]}" --clobber
      exit 0
    fi
    release_is_draft=true
  elif [[ "$CHANNEL" == stable && "$draft" == false && "$prerelease" == false && $tag =~ $stable_pattern ]]; then
    published_stable+=("$tag")
  fi
done <<< "$releases"

prerelease=false
latest=false
if [[ "$CHANNEL" == rc ]]; then
  prerelease=true
else
  # A newer tag alone does not disqualify this version from being latest.
  highest=$(printf '%s\n' "$NEW_VERSION" "${published_stable[@]}" | LC_ALL=C sort -V | tail -n 1)
  if [[ "$highest" == "$NEW_VERSION" ]]; then
    latest=true
  fi
fi
release_flags=("--latest=$latest" "--prerelease=$prerelease")
if [[ "$release_is_draft" == true ]]; then
  gh release upload "$NEW_VERSION" "${assets[@]}" --clobber
  gh release edit "$NEW_VERSION" --draft=false "${release_flags[@]}"
else
  gh release create "$NEW_VERSION" "${assets[@]}" \
    --verify-tag "${release_flags[@]}" \
    --title "$NEW_VERSION" --notes "Release $NEW_VERSION"
fi
