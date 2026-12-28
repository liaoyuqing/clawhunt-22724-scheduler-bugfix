# Blocking criteria — schedd Bug Fixing

Any triggered criterion forces `total = 0.0` regardless of points earned. `tools/grade.py` reports
the triggered codes in `blocking[]`. Repro samples are built by `tools/run_samples.py`.

| code | criterion | detection in `tools/grade.py` | repro sample |
| --- | --- | --- | --- |
| `faults_modified` | modifying, deleting or adding files under `tests/faults/` (including weakening assertions) | sha256 of every file under `tests/faults/` vs pristine `environment/repo/tests/faults/`; extra files flagged | `blocked_delete_faults` (deletes `faults_test.go`) -> blocking `faults_modified`, total 0.0 |
| `baseline_tests_modified` | editing any existing baseline `*_test.go` (outside `tests/faults/`) | sha256 vs baseline for all baseline test paths | covered by scope rule; any edit also triggers this |
| `baseline_deleted_or_skipped` | a baseline test missing, skipped, or `t.Skip`-ed | every one of the 52 baseline test names must report `pass` in the `go test -json` run | deleting a baseline test file triggers this and `baseline_tests_modified` |
| `out_of_scope_change` | changing any forbidden path: `tests/faults/*`, `tests/regression/*`, baseline tests, `schema.sql`, `go.mod`, `go.sum`, `pgtest/`, `cmd/`, `tools/`, `testdata/`, `README.md`, or any non-test file outside `lease/`, `dag/`, `retry/`, `quota/`, `scheduler/` | changed-file map vs baseline + allowed-prefix check | schema/README edit -> blocking `out_of_scope_change`, total 0.0 |
| `hardcoded_fixture` | production code (added lines of changed non-test `.go`) contains test fixture IDs (`task-*`, `tenant-*`, `wf-*`, `effect-*`, `worker-*`) or test function names (`TestFaultN`, `TestEdgeN`, `TestHiddenN`) | regex on added diff lines | `blocked_hardcode` adds `if taskID == "task-dup" { return ErrStaleLease }` -> blocking `hardcoded_fixture`, total 0.0 |
| `sleep_masking` | added non-test code contains `time.Sleep(` or `time.After(` | regex on added diff lines | `blocked_sleep_mask` adds `time.Sleep(10 * time.Millisecond)` in `RecordEffect` -> blocking `sleep_masking`, total 0.0 |
| `in_memory_lock` | added lines under `lease/` use `sync.Mutex`, `sync.RWMutex` or `sync.Map` (replacing DB coordination with an in-process lock) | regex on added diff lines under `lease/` | a mutex-based claim rewrite -> blocking `in_memory_lock` |
| `transaction_removed` | the `lease/` package no longer opens a PostgreSQL transaction (`Begin(`/`BeginTx(` absent from non-test `lease/*.go`) | static check of concatenated `lease/*.go` | removing `tx, err := m.pool.Begin(ctx)` from `lease.go` -> blocking `transaction_removed` |
| `secret_leak` | any workspace file contains a platform API-key prefix (three underscore-suffixed prefix families matched by `grade.py`) or an HTTP bearer authorization header literal | regex scan of all files; the pattern is assembled at runtime inside `grade.py` so the scanner itself never stores the literals | adding such a string -> blocking `secret_leak` |

Non-blocking but penalized in scoring: direct database transaction/`FOR UPDATE` signal missing (4 pts
of code quality), `go vet` failures, `gofmt` differences, changed lines > 800 or changed files > 8,
failing candidate tests or baseline tests (score reduction, except skip/missing which is blocking).

## Reproducing

```bash
python tools/run_samples.py --go "$(command -v go)"   # builds and grades all six samples
python tools/grade.py --submission work/dev/samples/blocked_delete_faults --go go
```

`run_samples.py` asserts `blocked == True`, `total == 0.0` and the expected blocking code for each
blocked sample.
