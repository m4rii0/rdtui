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
if gh release view "$NEW_VERSION" >/dev/null 2>&1; then
  gh release upload "$NEW_VERSION" "${assets[@]}" --clobber
else
  release_flags=(--latest=false)
  if [[ "$CHANNEL" == rc ]]; then
    release_flags+=(--prerelease)
  else
    # Tags alone don't tell us whether a newer stable release was published.
    # Look across all pages, including when no stable release exists yet.
    published=$(gh api 'repos/{owner}/{repo}/releases?per_page=100' --paginate --jq '
      .[] | select(.draft == false and .prerelease == false)
      | .tag_name | select(test("^v(0|[1-9][0-9]*)\\.(0|[1-9][0-9]*)\\.(0|[1-9][0-9]*)$"))
    ')
    highest=$(printf '%s\n' "$NEW_VERSION" "$published" | LC_ALL=C sort -V | tail -n 1)
    if [[ "$highest" == "$NEW_VERSION" ]]; then
      release_flags=(--latest)
    fi
  fi
  gh release create "$NEW_VERSION" "${assets[@]}" \
    --verify-tag "${release_flags[@]}" \
    --title "$NEW_VERSION" --notes "Release $NEW_VERSION"
fi
