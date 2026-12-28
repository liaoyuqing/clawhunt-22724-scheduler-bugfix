#!/usr/bin/env bash
# Test runner baked into the schedd task image.
#   baseline  run the suite against the pristine baseline in /opt/pristine
#   faults    run only tests/faults in /work
#   all       restore pristine fault tests, add hidden regression tests, run all
#   edge      run only tests/edge in /work
# The app containers run on an internal compose network; GOPROXY=off keeps
# go from trying to reach the module proxy.
set -uo pipefail
MODE="${1:-all}"
export GOPROXY=off
export GOFLAGS="-mod=mod"

ensure_work() {
  if [ ! -f /work/go.mod ]; then
    mkdir -p /work
    cp -a /opt/pristine/. /work/
  fi
}

count_json() {
  awk '/"Action":"pass"/ && /"Test":/ {p++} /"Action":"fail"/ && /"Test":/ {f++} END {printf "%d %d", p+0, f+0}' "$1"
}

case "$MODE" in
  baseline)
    cd /opt/pristine
    go test -count=1 -json -p 4 ./... > /tmp/baseline.json 2> /tmp/baseline.err
    code=$?
    read -r pass fail < <(count_json /tmp/baseline.json)
    echo "baseline exit=$code pass=$pass fail=$fail"
    if [ "$code" -ne 1 ] || [ "$pass" -ne 52 ] || [ "$fail" -ne 9 ]; then
      head -20 /tmp/baseline.err
      echo "BASELINE_FAILED pass=$pass fail=$fail (expected pass=52 fail=9 exit=1)"
      exit 1
    fi
    echo "BASELINE_OK pass=52 fail=9 exit=1 (52 baseline tests green, 9 fault tests red)"
    exit 0
    ;;
  faults)
    ensure_work
    cd /work
    go test -count=1 -v -p 4 ./tests/faults/... ; exit $?
    ;;
  edge)
    ensure_work
    cd /work
    go test -count=1 -v -p 4 ./tests/edge/... ; exit $?
    ;;
  all)
    ensure_work
    if [ -f /opt/pristine/tests/faults/faults_test.go ] && [ -d /work/tests/faults ]; then
      cp -f /opt/pristine/tests/faults/faults_test.go /work/tests/faults/faults_test.go
    fi
    mkdir -p /work/tests/regression
    cp -f /tests/regression/edge_test.go /work/tests/regression/edge_test.go
    cd /work
    go test -count=1 -json -p 4 ./... > /tmp/all.json 2> /tmp/all.err
    code=$?
    read -r pass fail < <(count_json /tmp/all.json)
    echo "all exit=$code pass=$pass fail=$fail"
    if [ "$code" -ne 0 ] || [ "$fail" -ne 0 ] || [ "$pass" -lt 67 ]; then
      grep -E '"Action":"fail"' /tmp/all.json | head -40
      head -20 /tmp/all.err
      echo "ALL_FAILED pass=$pass fail=$fail exit=$code"
      exit 1
    fi
    echo "ALL_OK pass=$pass fail=$fail exit=0"
    exit 0
    ;;
  *)
    echo "usage: runner.sh baseline|faults|all|edge" >&2
    exit 2
    ;;
esac
