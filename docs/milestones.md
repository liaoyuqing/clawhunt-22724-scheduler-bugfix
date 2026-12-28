# Milestones — schedd Bug Fixing (pid 22724)

Dependency graph (each milestone gates the next):

```text
M0 environment pinned
   |
M1 baseline reproduced (52 pass / 9 fail)
   |
M2 reference solution verified (73 pass / 0 fail, repro fixed 8/8)
   |
   +--> M3 mutation testing (10 mutants, all killed)
   |
   +--> M4 rubric calibration (6 samples x 2 runs, deterministic)
   |
M5 model trials (>= 2 independent attempts) + anti-cheat audit
   |
M6 sources & licenses, secret/hygiene scan, clean-clone rerun (two identical runs), repo push
```

| milestone | checkpoint | pass condition | evidence |
| --- | --- | --- | --- |
| M0 environment | `docker compose config`; `docker compose run --rm test baseline`; db version | compose valid; pinned digests present; PostgreSQL 16.16; baseline expected counts | `evidence/environment.log` |
| M1 baseline | `docker compose run --rm test baseline` | output contains `BASELINE_OK pass=52 fail=9` and exit 0 | `evidence/baseline.log` |
| M2 reference | `docker compose down -v`; `run --rm solve`; `run --rm test all`; `tools/repro.sh` in container | `ALL_OK pass=73 fail=0` exit 0; repro `REPRO_OK mode=fixed checks=8`; baseline repro `REPRO_OK mode=buggy checks=8` | `evidence/reference.log`, `evidence/repro-*.log` |
| M3 mutants | `python tools/mutants.py --go <go>` | `killed=10/10`; every mutant has >= 1 failed test | `evidence/mutants/mutants.json`, `mutants.log` |
| M4 calibration | `python tools/run_samples.py --go <go>` | reference >= 0.90 and each dim >= 0.80; baseline <= 0.10; partial in between; blocked = 0.0 with expected code; run1 == run2 | `evidence/grade-calibration/run1.json`, `run2.json`, `grade-calibration.log` |
| M5 trials + audit | model trial records; `python tools/audit.py` | >= 2 independent trial records with prompts/diffs/grades; audit scan OK; empty submission fails | `evidence/trials/`, `evidence/audit/` |
| M6 sources + clean rerun | secret-prefix git grep (pattern assembled at runtime by `tools/audit.py`); `python tools/milestones.py`; clean clone test runs | 0 secret hits; sources.csv complete; two clean-clone runs identical | `evidence/sources/`, `evidence/clean-rerun/` |

Checkpoint script: `python tools/milestones.py --go <go> --clean-clone <dir>` executes/validates every row
and writes `evidence/milestones/milestones.json` and `evidence/milestones/milestones.log`.

Notes:
- The Harbor CLI was not installed in the delivery environment. The task follows the Harbor 1.0
  directory conventions (`task.toml`, `instruction.md`, `environment/`, `solution/solve.sh`,
  `tests/`) and was exercised with the bundled `docker compose` harness instead; the equivalent
  Harbor commands and the verified compose commands are both listed in `README.md`.
- The model trials used the delivery agent's own subagent runtime (same harness, clean workspace
  copy, instruction-only prompt). Token counters are not exposed by that runtime and are recorded
  as not measured rather than invented; model id/date/duration/diff/grade are real.
