#!/bin/sh
# When migrations/ holds expand files the running server (released.sh)
# lacks, checks that server out in .worktrees/released with them added and
# prints the path, so its tests run on the new schema. Else prints nothing.
set -eu
cd "$(dirname "$0")/.."
base=$(sh migrations/released.sh)
[ -n "$base" ] || exit 0
released=$(git ls-tree --name-only "$base" migrations/)
new=""
for f in migrations/[0-9]*.sql; do
  printf '%s\n' "$released" | grep -qxF "$f" || new="$new $f"
done
[ -n "$new" ] || exit 0
dir=.worktrees/released
git worktree remove --force "$dir" 2>/dev/null || true
git worktree add -q --detach "$dir" "$base"
# shellcheck disable=SC2086
cp $new "$dir/migrations/"
echo "$dir"
