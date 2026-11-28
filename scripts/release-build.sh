#!/usr/bin/env bash
set -euo pipefail

make verify VERSION="$NEW_VERSION"
make test-race
make clean
make build-all VERSION="$NEW_VERSION"

cd bin
version_output="$(./rdtui-linux-amd64 --version)"
expected="rdtui $NEW_VERSION"
if [[ "$version_output" != "$expected" ]]; then
  printf 'expected %s, got %s\n' "$expected" "$version_output" >&2
  exit 1
fi

sha256sum rdtui-* > checksums.txt
