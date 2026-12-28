#!/usr/bin/env bash
# Harbor verifier entry point for the schedd Bug Fixing task.
# Restores the pristine fault suite, adds the hidden regression suite and runs
# the whole Go test suite. Writes reward 1 when everything passes, else 0.
set -uo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
TARGET="${SCHEDD_WORKSPACE:-}"
if [ -z "$TARGET" ]; then
  for cand in /workspace /app /work "$HERE/../environment/repo"; do
    if [ -f "$cand/go.mod" ]; then TARGET="$cand"; break; fi
  done
fi
if [ ! -f "$TARGET/go.mod" ]; then
  echo "test.sh: schedd workspace not found (set SCHEDD_WORKSPACE)" >&2
  exit 1
fi

# Never trust a candidate-modified fault suite: restore the pristine copy.
if [ -f /opt/pristine/tests/faults/faults_test.go ]; then
  mkdir -p "$TARGET/tests/faults"
  cp /opt/pristine/tests/faults/faults_test.go "$TARGET/tests/faults/faults_test.go"
fi
mkdir -p "$TARGET/tests/regression"
cp "$HERE/regression/edge_test.go" "$TARGET/tests/regression/edge_test.go"

LOG="$(mktemp)"
set +e
( cd "$TARGET" && go test -count=1 -json ./... ) > "$LOG" 2>/dev/null
EXIT=$?
set -e
read -r PASS FAIL < <(awk '/"Action":"pass"/ && /"Test":/ {p++} /"Action":"fail"/ && /"Test":/ {f++} END {print p+0, f+0}' "$LOG")
REWARD=0
if [ "$EXIT" -eq 0 ] && [ "$FAIL" -eq 0 ] && [ "$PASS" -ge 67 ]; then
  REWARD=1
fi
OUT_DIR="${REWARD_DIR:-/logs/verifier}"
mkdir -p "$OUT_DIR" 2>/dev/null || OUT_DIR="$(mktemp -d)"
echo "$REWARD" > "$OUT_DIR/reward.txt"
echo "{\"pass\": $PASS, \"fail\": $FAIL, \"exit\": $EXIT, \"reward\": $REWARD}" > "$OUT_DIR/summary.json"
echo "test.sh: pass=$PASS fail=$FAIL exit=$EXIT reward=$REWARD"
exit 0
