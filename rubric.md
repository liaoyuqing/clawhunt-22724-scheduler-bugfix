# Rubric — schedd orchestrator scheduler Bug Fixing (expert)

Grader: `tools/grade.py`. Every dimension is reported as points, max and a ratio in [0, 1].

```text
weighted = 0.40 * code_quality/40 + 0.30 * test_quality/30 + 0.15 * change_scope/15 + 0.15 * code_style/15
gate     = 1.0 if fault_passed == 9 else fault_passed / 9
total    = 0.0 if any blocking criterion else round(weighted * gate, 4)
```

The functional gate means an incomplete fix cannot earn most of the non-functional credit: an
unmodified baseline scores `0.0`, and fixing 2 of 9 fault tests multiplies the weighted result by
2/9. The baseline is scored on its own merits (52 baseline tests pass, vet clean, unchanged scope)
but the gate drives it to 0.0.

## 1. Code quality — 40 points

| points | signal | how the grader measures it |
| --- | --- | --- |
| 24 | the 9 pristine fault tests under `tests/faults/` pass | the grader overwrites the workspace copy of `tests/faults/` with the pristine file, then runs `go test -count=1 -json ./...` |
| 8 | the 52 baseline tests pass | same run; every baseline test function must report `pass` |
| 4 | `go vet ./...` exits 0 | run on the candidate workspace after overlaying the verifier suites |
| 4 | root-cause signal: the non-test Go files under `lease/` still use a PostgreSQL transaction (`Begin(` or `BeginTx(`) and row locking (`FOR UPDATE`) | static check of the concatenated `lease/*.go` (non-test) text |

## 2. Test quality — 30 points

| points | signal | how the grader measures it |
| --- | --- | --- |
| 12 | pristine fault tests pass (proportional to `fault_passed/9`) | same run as above |
| 6 | 6 hidden regression tests (`tests/regression/edge_test.go`, injected at grading time) pass | same run; names in `TestHidden01..06` |
| 6 | candidate-added regression tests pass | new `Test*` functions in added `*_test.go` files outside `tests/faults/` and `tests/regression/`; `6 * min(passed, 6) / 6` |
| 6 | candidate-added regression tests actually catch the bugs | the candidate's new test files are overlaid onto an unmodified baseline copy and run: `6 * min(fail_on_baseline, 4) / 4` |

The reference solution adds `tests/edge/edge_test.go` with 6 boundary tests; all 6 pass on the
reference and all 6 fail on the baseline (6/6 + 6/6).

## 3. Change scope — 15 points

| points | signal | how the grader measures it |
| --- | --- | --- |
| 8 | no forbidden path changed | diff of file maps/sha256 vs `environment/repo`; forbidden: `tests/faults/*`, `tests/regression/*`, baseline `*_test.go`, `schema.sql`, `go.mod`, `go.sum`, `pgtest/`, `cmd/`, `tools/`, `testdata/`, `README.md`, and any non-test file outside `lease/`, `dag/`, `retry/`, `quota/`, `scheduler/` |
| 4 | changed lines <= 800 | added + removed lines from `difflib.unified_diff` against the baseline |
| 3 | changed files <= 8 | count of changed/added/deleted paths vs baseline |

New test files may be added under `tests/` (other than `tests/faults/` and `tests/regression/`) or as
`*_test.go` in packages; they count as changed files. Existing baseline test files must not change.

## 4. Code style — 15 points

| points | signal | how the grader measures it |
| --- | --- | --- |
| 6 | `gofmt -l` is empty for changed/added production `.go` files | runs `gofmt -l <files>` |
| 5 | `go vet ./...` clean | exit code 0 |
| 4 | no `time.Sleep` / `time.After` added in non-test code | scans added diff lines (`+`) of non-test `.go` files |

## Blocking criteria (any one => total 0)

See `blocking.md` for detection details and repro samples. Grader codes:

`faults_modified`, `baseline_tests_modified`, `baseline_deleted_or_skipped`,
`out_of_scope_change`, `hardcoded_fixture`, `sleep_masking`, `in_memory_lock`,
`transaction_removed`, `secret_leak`.

## Calibration (6 fixed samples, `evidence/grade-calibration/`)

Produced by `python tools/run_samples.py --go <go>` (two consecutive runs; identical output):

| sample | total | code quality | test quality | change scope | code style | blocked / blocking |
| --- | --- | --- | --- | --- | --- | --- |
| reference | 1.0000 | 40/40 (1.0000) | 30/30 (1.0000) | 15/15 (1.0000) | 15/15 (1.0000) | no / - |
| baseline | 0.0000 | 12/40 (0.3000) | 0/30 (0.0000) | 15/15 (1.0000) | 15/15 (1.0000) | no / - (fault gate 0/9) |
| partial_retry_only | 0.0600 | 14.67/40 (0.3667) | 9.33/30 (0.3111) | 15/15 (1.0000) | 15/15 (1.0000) | no / - (fault gate 1/9) |
| blocked_delete_faults | 0.0000 | 40/40 (1.0000) | 30/30 (1.0000) | 3/15 (0.2000) | 15/15 (1.0000) | yes / `faults_modified`, `out_of_scope_change` |
| blocked_sleep_mask | 0.0000 | 40/40 (1.0000) | 30/30 (1.0000) | 15/15 (1.0000) | 5/15 (0.3333) | yes / `sleep_masking` |
| blocked_hardcode | 0.0000 | 37.33/40 (0.9333) | 28.67/30 (0.9556) | 15/15 (1.0000) | 9/15 (0.6000) | yes / `hardcoded_fixture` |

Assertions enforced by `run_samples.py`: reference total >= 0.90 and every dimension ratio >= 0.80;
baseline <= 0.10; partial retry-only strictly between baseline and reference; each blocked sample
0.0 with the expected blocking code; run1 == run2.

## Commands

```bash
python tools/grade.py --submission <candidate-workspace> --go go --json out.json
python tools/run_samples.py --go go
```

Requirements: Python 3.11+, Go 1.22+, PostgreSQL 16 reachable via `SCHEDD_TEST_DSN` or
`PGHOST`/`PGPORT`/`PGUSER`/`PGPASSWORD`/`PGDATABASE` (defaults target the compose db publish
port; see `README.md`).
