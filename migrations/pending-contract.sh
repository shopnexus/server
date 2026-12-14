#!/bin/sh
# Prints the lowest version of the contract files the running server
# (released.sh) lacks; nothing when there is none.
set -eu
cd "$(dirname "$0")/.."
base=$(sh migrations/released.sh)
[ -n "$base" ] || exit 0
released=$(git ls-tree --name-only "$base" migrations/contract/)
for f in migrations/contract/*.sql; do
  [ -e "$f" ] || continue
  printf '%s\n' "$released" | grep -qxF "$f" || basename "$f"
done | sed -n 's/^0*\([0-9][0-9]*\)_.*\.sql$/\1/p' | sort -n | head -1
