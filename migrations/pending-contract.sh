#!/bin/sh
# Prints the lowest version of the contract files the released server lacks:
# the commit the umbrella pins, else origin/main. Nothing when there is none.
set -eu
cd "$(dirname "$0")/.."
top=$(git rev-parse --show-superproject-working-tree)
if [ -n "$top" ]; then
  base=$(git -C "$top" rev-parse "HEAD:$(realpath --relative-to="$top" .)")
else
  base=$(git rev-parse --verify -q origin/main) || exit 0
fi
released=$(git ls-tree --name-only "$base" migrations/contract/)
for f in migrations/contract/*.sql; do
  [ -e "$f" ] || continue
  printf '%s\n' "$released" | grep -qxF "$f" || basename "$f"
done | sed -n 's/^0*\([0-9][0-9]*\)_.*\.sql$/\1/p' | sort -n | head -1
