#!/usr/bin/env bash
# The version of the next build, from the file VERSION and the tags that exist (same rules as Clipper):
#   scripts/version.sh release   X.Y.Z          for everyone
#   scripts/version.sh test      X.Y.Z-test.N   test build; N counts up by itself
# Refuses (exit 1) when X.Y.Z is out already or older than the newest release: raise VERSION first.
set -euo pipefail
cd "$(dirname "$0")/.."
v=$(tr -d ' \r\n' < VERSION)
[[ "$v" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || { echo "VERSION must be X.Y.Z, not '$v'" >&2; exit 1; }
last=$(git tag -l 'v*' | sed 's/^v//' | grep -E '^[0-9]+\.[0-9]+\.[0-9]+$' | sort -V | tail -1 || true)
if [[ -n "$last" && "$(printf '%s\n%s\n' "$v" "$last" | sort -V | tail -1)" == "$last" ]]; then
  echo "VERSION is $v, but $last is out already: raise VERSION (and give it a What's new in app/whatsnew.go)" >&2
  exit 1
fi
case "${1:-}" in
  release) echo "$v" ;;
  test)
    n=$(git tag -l "v$v-test.*" | sed 's/.*-test\.//' | grep -E '^[0-9]+$' | sort -n | tail -1 || true)
    echo "$v-test.$((${n:-0} + 1))" ;;
  *) echo "usage: scripts/version.sh release|test" >&2; exit 2 ;;
esac
