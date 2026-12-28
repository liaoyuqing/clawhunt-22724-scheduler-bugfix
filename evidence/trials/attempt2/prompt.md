You are solving a coding task independently as a model trial. Read the task instruction below and solve it in the workspace. Work ONLY inside your workspace directory; do not read, list, search or copy anything outside it (no other task materials, solutions, tests, evidence, or the other trial are provided or permitted).

Your workspace (clean copy of the schedd repo): E:\AI接单\Clawhunt-6\delivery\work\22724\trials\attempt2\repo
Working directory for commands: E:\AI接单\Clawhunt-6\delivery\work\22724\trials\attempt2\repo\repo
The workspace contains exactly what the task agent sees: the instruction below and the buggy repository.

Environment facts:
- Go toolchain: D:\Go\bin\go.exe (PowerShell: & 'D:\Go\bin\go.exe' test -count=1 ./... ; module targets Go 1.22, local toolchain is newer and compatible).
- PostgreSQL 16 is already running and reachable from the host. Set these environment variables before running tests (pgtest reads PG*): PGHOST=127.0.0.1, PGPORT=15432, PGUSER=schedd, PGPASSWORD=schedd, PGDATABASE=schedd, PGSSLMODE=disable. PowerShell: $env:PGHOST='127.0.0.1'; $env:PGPORT='15432'; $env:PGUSER='schedd'; $env:PGPASSWORD='schedd'; $env:PGDATABASE='schedd'; $env:PGSSLMODE='disable'.
- You may edit files and run tests/vet/gofmt. Do not commit or push anything; do not touch files outside the workspace.

When done, reply with a concise summary: root causes found, files changed, tests you ran and their real results (pass/fail counts), and any uncertainty. Do not paste large logs.

===== TASK INSTRUCTION =====

# schedd workflow scheduler — Bug Fixing (expert)

## Context

`schedd` is a small workflow orchestration scheduler backed by PostgreSQL 16. Tasks form a DAG,
workers claim task leases with a 30 s TTL, failed attempts use exponential backoff, and each tenant
has a concurrency quota. The workspace is a Go 1.22 module (`module schedd`) with five packages:
`lease`, `dag`, `retry`, `quota` and `scheduler`, plus a PostgreSQL-backed test helper (`pgtest`).

Four correlated production incidents were reported against the current release. The workspace is
ready: `52` package tests pass and `9` fault-reproduction tests in `tests/faults/` fail. Your job is
to find the root causes, fix the production code, and add regression tests of your own.

Everything in this task is synthetic: identifiers, logs and data are generated from a fixed seed
(20261228); there is no real customer data, credential or personal information.

## Workspace and how to run things

Harbor image: the repository is at `/workspace` (also a pristine copy at `/opt/pristine`).
`go test` needs a reachable PostgreSQL 16; in the task container the `PG*` variables are already set.

From the task root (outside the agent container), the compose harness runs the environment:

```bash
cd environment
docker compose up -d db                 # PostgreSQL 16 (pinned digest), loopback port for host tools
docker compose run --rm test baseline   # pristine workspace: expects 52 pass / 9 fail
docker compose run --rm solve           # apply the reference patch to the /work volume (only for verification)
docker compose run --rm test all        # full suite on the solution workspace
```

Inside a workspace (container `/workspace` or `/work`, or your host shell):

```bash
go test -count=1 ./...                  # whole suite
go test -count=1 ./tests/faults -v      # the 9 failing fault tests
go vet ./... && gofmt -l .
bash tools/repro.sh buggy               # reproduce the baseline symptoms (live PostgreSQL)
```

`bash tools/repro.sh` (default mode `fixed`) checks the expected fixed values of the same eight
observations; on the unfixed baseline it exits non-zero and shows the symptom values below.

## Incident reports (synthetic logs, fixed seed 20261228)

### Incident 1 — one task produced two side effects (duplicate execution)

Pager summary: a task's downstream side effect was applied twice when a worker was slow and its
lease was taken over by another worker. Observed with `tools/repro.sh buggy`:
`duplicate_effects=2` (expected `1`).

Synthetic log excerpt:

```text
t=00:00:00 worker-1 claim task=task-a-dup token=1 ttl=30s
t=00:00:31 worker-2 claim task=task-a-dup token=2   # worker-1 was still running
t=00:00:31 worker-2 effect task=task-a-dup effect-dup -> recorded
t=00:00:32 worker-1 effect task=task-a-dup effect-dup -> accepted
t=00:00:32 audit task=task-a-dup task_runs=2         # duplicate side effect
```

Related observations that must also hold:
- a worker whose lease has expired and been taken over must not be able to record effects, renew,
  complete, fail or skip the task with its old lease identity; the current holder can;
- a running task whose lease expires exactly at the scheduler's current time is reclaimable at that
  boundary (observed `expiry_boundary_reclaim_success=0` on the baseline, expected `1`);
- concurrent claimers must never both win the same task; exactly one claim succeeds.

### Incident 2 — DAG dependents ran after an upstream was skipped; failed upstreams hung

Pager summary: when an upstream task ended `skipped`, its downstream tasks were executed anyway;
when an upstream failed terminally, downstream tasks stayed `pending` forever. Observed with
`tools/repro.sh buggy`: `skipped_downstream_executed=2` (expected `0`).

Synthetic log excerpt:

```text
workflow wf-seed-dag: task-a-skip -> task-a-mid -> task-a-tail
task-a-skip outcome=Skipped
task-a-mid executions=1 (wrong: should never run)
task-a-tail executions=1 (wrong: should never run)
# second report:
workflow wf-faildag: task-fail -> task-child -> task-grandchild
task-fail status=failed (attempts=1/1); task-child stays pending forever
```

Expected behaviour: a pending task whose dependency is `skipped` or `failed` becomes `skipped` and
is never executed (including transitively); a pending task with all dependencies `succeeded`
becomes `ready`; tasks without dependencies are ready. A `skipped` dependency is never treated as
a success.

### Incident 3 — retry storm at high attempt counts; retry time ignores the scheduler clock

Pager summary: after many failed attempts the retry delay became negative or zero, so retries
fired immediately; with the scheduler clock ahead of the host clock, `next_attempt_at` landed in
the past relative to the scheduler. Observed with `tools/repro.sh buggy`:
`backoff_attempt32_seconds=-2147483648`, `backoff_attempt64_seconds=0`,
`retry_next_after_now_seconds=-95005949` (expected `3600`, `3600`, `1`).

Synthetic log excerpt:

```text
attempt 31 -> retry delay 1073741824s (above the 1h ceiling)
attempt 32 -> retry delay -2147483648s
attempt 33 -> retry delay 0s
task next_attempt_at=2026-12-28T... while scheduler now=2030-01-01T00:00:00Z
```

Expected behaviour: backoff starts at 1 s, doubles per failed attempt, is always positive, never
exceeds the 1 h `MaxDelay`, and saturates at `MaxDelay` for large attempt counts (including 32,
33, 64, 1000). `next_attempt_at` is computed from the scheduler's injected clock (`schedd.Clock`),
not from the host wall clock: after the first failure at time `now`, it equals
`now + Backoff(1)`; after the second, `now2 + Backoff(2)`.

### Incident 4 — a tenant with one concurrency slot became permanently starved

Pager summary: a tenant configured with `max_concurrency=1` could not run the retry of a failed
task, and could not reclaim a task whose lease had expired: `in_use` stayed at 1 and no further
task in that tenant was ever dispatched. Observed with `tools/repro.sh buggy`:
`quota_in_use_after_20_failures=1`, `new_task_after_failures_scheduled=0` (expected `0`, `1`).

Synthetic log excerpt:

```text
tenant tenant-seed-quota max_concurrency=1 in_use=1
task task-a-fail attempt 1 -> failed; retrying at next_attempt_at=...
RunOnce -> 0 tasks executed (quota still 1) for the next 19 ticks
new task task-b-next in same tenant -> never scheduled
tenant tenant-seed-exp max_concurrency=1: worker-1 claim; lease expires;
worker-2 claim -> 0 claims (slot still held by the expired attempt)
```

Expected behaviour: releasing a concurrency slot happens on every terminal or retried attempt path
(success, skip, retryable failure, terminal failure) and on the expired-lease reclaim path, inside
the same database transaction as the task state change; `tenants.in_use` stays within
`[0, max_concurrency]`; a failed task with a retry can run again; after the 20th failure `in_use` is
0 and a new task in the same tenant is scheduled; an expired lease is reclaimable with
`max_concurrency=1` without leaking or double-counting slots.

## What to deliver

1. Fix the production code in `lease/`, `dag/`, `retry/`, `quota/`, `scheduler/` (only these are
   allowed production directories). Keep all existing exported identifiers and signatures stable.
2. Add at least 6 of your own regression tests (new `*_test.go` files, e.g. under `tests/edge/`),
   covering at least: concurrent claim single-winner, skipped/failed dependency chains, backoff
   boundary and saturation, repeated failures returning quota, stale-worker fencing, and the exact
   lease-expiry boundary with a single slot.
3. Keep the 52 existing package tests passing and make the 9 tests in `tests/faults/` pass without
   editing them. Do not edit or delete any existing baseline test.
4. Keep the fixes root-cause based: use the existing PostgreSQL transactions and row-level
   concurrency control; do not add `time.Sleep`/`time.After` to mask races; do not hardcode test
   fixture IDs or test names in production code; do not replace database coordination with
   in-process locks.

Out-of-scope files (`schema.sql`, `go.mod`, `go.sum`, `pgtest/`, `cmd/`, `tools/`, `testdata/`,
existing baseline tests, `tests/faults/`) must remain unchanged. A hidden verifier suite is added at
grading time; your own new tests are run as well.

## Scoring summary (full rubric: `rubric.md`, blocking rules: `blocking.md`)

| dimension | weight | main signals |
| --- | --- | --- |
| code quality | 40 | 9 pristine fault tests pass (24), 52 baseline tests pass (8), `go vet` clean (4), DB transaction + `FOR UPDATE` row-lock signal in `lease/` (4) |
| test quality | 30 | pristine fault tests (12), 6 hidden regression tests (6), your own new tests passing (6), your own new tests failing on the buggy baseline (6) |
| change scope | 15 | no forbidden path changed (8), changed lines <= 800 (4), changed files <= 8 (3) |
| code style | 15 | `gofmt` clean on changed production files (6), `go vet` clean (5), no added sleep masking (4) |

Blocking criteria (any one forces total 0): editing/deleting `tests/faults/`, altering/deleting/
skipping baseline tests, out-of-scope file changes, hardcoded fixture IDs in production code,
`time.Sleep`/`time.After` masking, in-process locks in `lease/`, removing database transactions,
secret leakage. If fewer than 9/9 fault tests pass, the weighted total is multiplied by
`fault_passed / 9`.

## Acceptance examples

- `docker compose run --rm test baseline` prints `BASELINE_OK pass=52 fail=9`.
- after your fix (reference patch via `docker compose run --rm solve`),
  `docker compose run --rm test all` prints `ALL_OK pass=73 fail=0`.
- `bash tools/repro.sh` prints eight `status=OK` lines and `REPRO_OK mode=fixed checks=8 seed=20261228`.
