#!/usr/bin/env bash
set -euo pipefail

new_version="$(bash "$(dirname "$0")/release-version.sh" "$BUMP" "$CHANNEL")"
echo "new_version=${new_version}" >> "$GITHUB_OUTPUT"
printf 'Next version: %s (%s, %s bump)\n' "$new_version" "$CHANNEL" "$BUMP"

{
  printf '## 🚀 Release Version\n\n'
  printf '| Field | Value |\n'
  printf '|-------|-------|\n'
  printf '| Channel | `%s` |\n' "$CHANNEL"
  printf '| Bump type | `%s` |\n' "$BUMP"
  printf '| **New version** | **`%s`** |\n' "$new_version"
} >> "$GITHUB_STEP_SUMMARY"
