#!/bin/sh
# Prints the server commit that runs now: RELEASED when set, else the one
# the umbrella pins, else origin/main; nothing when none is known.
set -eu
cd "$(dirname "$0")/.."
if [ -n "${RELEASED:-}" ]; then
  git rev-parse "$RELEASED^{commit}"
  exit
fi
top=$(git rev-parse --show-superproject-working-tree)
if [ -n "$top" ]; then
  git -C "$top" rev-parse "HEAD:$(realpath --relative-to="$top" .)"
else
  git rev-parse --verify -q origin/main || true
fi
