#!/usr/bin/env bash
# Reproduces the production symptoms against a live PostgreSQL 16.
#   tools/repro.sh          # expects the fixed behaviour (reference solution)
#   tools/repro.sh buggy    # expects the baseline symptoms (unfixed code)
# Run inside the compose app container (PGHOST=db ...) or from a host shell
# with SCHEDD_TEST_DSN / PG* variables pointing at the test database.
set -euo pipefail
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO="$(cd "$HERE/.." && pwd)"
MODE="${1:-fixed}"
export GOPROXY="${GOPROXY:-off}"
cd "$REPO"
go run ./cmd/repro -expect "$MODE" -fixtures testdata/seed_workflows.json
