#!/bin/sh
# While migrations are unreleased (released.sh), runs the tests of both builds
# a rollout overlaps on the schema between: the new code without the pending
# contract, the running server's code with the new expand files. In the
# umbrella (UMBRELLA, else the superproject) they run in its tests container,
# alone on the host against make test's stack.
set -eu
cd "$(dirname "$0")/.."
hold=$(sh migrations/pending-contract.sh)
old=$(sh migrations/released-tree.sh)
top=${UMBRELLA:-$(git rev-parse --show-superproject-working-tree)}

# run tests the code in $1 with contracts from $2 on held. Two packages at
# a time: more fill the test database's tmpfs.
run() {
  if [ -n "$top" ]; then
    docker compose -f "$top/docker-compose.yml" --profile test run --rm -e GOFLAGS=-buildvcs=false \
      -e "PGTEST_HOLD_CONTRACT=$2" -w "/src/$(realpath --relative-to="$top/server" "$1")" \
      tests go test -race -p 2 ./internal/... ./e2e/...
  else
    (cd "$1" && PGTEST_HOLD_CONTRACT=$2 go test -race -p 2 ./internal/... ./e2e/...)
  fi
}

failed=0
if [ -n "$hold" ]; then
  echo "rollout-test: the new code without contract $hold"
  run . "$hold" || failed=1
fi
if [ -n "$old" ]; then
  echo "rollout-test: the running server's code on the new expand files"
  run "$old" "" || failed=1
  git worktree remove --force "$old"
fi
exit "$failed"
