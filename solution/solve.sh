#!/usr/bin/env bash
# Reference solution for the schedd Bug Fixing task.
# Harbor: bash solution/solve.sh (workspace is /workspace or the repo next to solution/)
# Compose: docker compose run --rm solve (workspace volume /work)
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
TARGET="${SCHEDD_WORKSPACE:-/work}"
if [ ! -f "$TARGET/go.mod" ]; then
  for cand in /workspace /app "$HERE/../environment/repo"; do
    if [ -f "$cand/go.mod" ]; then TARGET="$cand"; break; fi
  done
fi
if [ ! -f "$TARGET/go.mod" ]; then
  echo "solve.sh: schedd workspace not found (set SCHEDD_WORKSPACE)" >&2
  exit 1
fi
cp "$HERE/files/lease/lease.go" "$TARGET/lease/lease.go"
cp "$HERE/files/dag/dag.go" "$TARGET/dag/dag.go"
cp "$HERE/files/retry/retry.go" "$TARGET/retry/retry.go"
mkdir -p "$TARGET/tests/edge"
cp "$HERE/edge_test.go" "$TARGET/tests/edge/edge_test.go"
echo "solve.sh: reference patch applied to $TARGET"
