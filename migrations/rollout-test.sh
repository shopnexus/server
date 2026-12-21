#!/bin/sh
# While migrations are unreleased (released.sh), runs the tests of both builds
# a rollout overlaps on the schema between: the new code without the pending
# contract, the running server's code with the new expand files. They run
# on the test stack, in its tests container with TEST_IN_DOCKER set.
set -eu
cd "$(dirname "$0")/.."
hold=$(sh migrations/pending-contract.sh)
old=$(sh migrations/released-tree.sh)
[ -n "$hold$old" ] || exit 0
key=$PWD/internal/platform/restatex/restatetest/testdata/identity.pem
stack() { docker compose -f docker-compose.test.yml "$@"; }
stack up -d --wait

# run tests the code in $1 with contracts from $2 on held, eight packages at
# a time as make test does. Builds older than the committed test key read it
# from TEST_RESTATE_IDENTITY_FILE.
run() {
  if [ -n "${TEST_IN_DOCKER:-}" ]; then
    stack run --rm --build -e "PGTEST_HOLD_CONTRACT=$2" -w "/src/$1" \
      -e TEST_RESTATE_IDENTITY_FILE=/src/internal/platform/restatex/restatetest/testdata/identity.pem \
      tests go test -race -p 8 ./internal/... ./e2e/...
  else
    (cd "$1" && PGTEST_HOLD_CONTRACT=$2 TEST_RESTATE_IDENTITY_FILE=$key \
      go test -race -p 8 ./internal/... ./e2e/...)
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
