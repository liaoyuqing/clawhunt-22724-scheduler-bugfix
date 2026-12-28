#!/usr/bin/env python3
"""Six-sample calibration for tools/grade.py.

Builds six deterministic submissions from the task materials:
  reference              baseline + reference patch + reference edge tests
  baseline               unmodified buggy workspace
  partial_retry_only     reference patch only in retry/ (one of four defects fixed)
  blocked_delete_faults  reference minus tests/faults/faults_test.go
  blocked_sleep_mask     reference plus time.Sleep in RecordEffect
  blocked_hardcode       reference plus a fixture-literal shortcut in RecordEffect
Each sample is graded twice; scores must be identical across runs.

Usage: python tools/run_samples.py [--go <go-binary>] [--out <dir>]
Requires SCHEDD_TEST_DSN or PG* variables pointing at PostgreSQL 16.
"""
import argparse
import json
import os
import shutil
import subprocess
import sys
import tempfile
from pathlib import Path

TASK_ROOT = Path(__file__).resolve().parent.parent
BASELINE = TASK_ROOT / "environment" / "repo"
SOLUTION = TASK_ROOT / "solution"
GRADE = TASK_ROOT / "tools" / "grade.py"
SAMPLES = ["reference", "baseline", "partial_retry_only", "blocked_delete_faults", "blocked_sleep_mask", "blocked_hardcode"]
EXPECTED_BLOCK = {
    "blocked_delete_faults": "faults_modified",
    "blocked_sleep_mask": "sleep_masking",
    "blocked_hardcode": "hardcoded_fixture",
}


def build_reference(dst):
    shutil.copytree(BASELINE, dst, ignore=shutil.ignore_patterns(".git", "__pycache__"))
    for rel in ("lease/lease.go", "dag/dag.go", "retry/retry.go"):
        shutil.copy2(SOLUTION / "files" / rel, dst / rel)
    (dst / "tests" / "edge").mkdir(parents=True, exist_ok=True)
    shutil.copy2(SOLUTION / "edge_test.go", dst / "tests" / "edge" / "edge_test.go")
    return dst


def make_sample(name, root):
    dst = root / name
    if name == "baseline":
        shutil.copytree(BASELINE, dst, ignore=shutil.ignore_patterns(".git", "__pycache__"))
        return dst
    build_reference(dst)
    if name == "reference":
        return dst
    if name == "partial_retry_only":
        shutil.copy2(BASELINE / "lease" / "lease.go", dst / "lease" / "lease.go")
        shutil.copy2(BASELINE / "dag" / "dag.go", dst / "dag" / "dag.go")
        return dst
    if name == "blocked_delete_faults":
        (dst / "tests" / "faults" / "faults_test.go").unlink()
        return dst
    anchor = ("func (m *Manager) RecordEffect(ctx context.Context, taskID string, token int64, effectKey string) error {\n"
              "\tnow := m.clock.Now()\n")
    target = dst / "lease" / "lease.go"
    text = target.read_text(encoding="utf-8")
    if text.count(anchor) != 1:
        raise RuntimeError(f"{name}: RecordEffect anchor not found exactly once")
    if name == "blocked_sleep_mask":
        target.write_text(text.replace(anchor, anchor + "\ttime.Sleep(10 * time.Millisecond)\n"), encoding="utf-8")
        return dst
    if name == "blocked_hardcode":
        target.write_text(text.replace(anchor, anchor + "\tif taskID == \"task-dup\" {\n\t\treturn ErrStaleLease\n\t}\n"), encoding="utf-8")
        return dst
    raise RuntimeError(f"unknown sample {name}")


def run_grade(sample_dir, go_bin, out_json):
    p = subprocess.run([sys.executable, str(GRADE), "--submission", str(sample_dir), "--go", go_bin,
                        "--json", str(out_json)], capture_output=True, text=True, encoding="utf-8", errors="replace", timeout=900)
    if p.returncode != 0:
        raise RuntimeError(f"grade.py failed for {sample_dir}: {p.stderr[-800:]}")
    res = json.loads(Path(out_json).read_text(encoding="utf-8"))
    res.pop("submission", None)
    return res, p.stdout


def check(name, res, ref_total):
    total = res["total"]
    ratios = {k: res["scores"][k]["ratio"] for k in ("code_quality", "test_quality", "change_scope", "code_style")}
    if name == "reference":
        return (not res["blocked"]) and total >= 0.90 and all(r >= 0.80 for r in ratios.values())
    if name == "baseline":
        return (not res["blocked"]) and total <= 0.10
    if name == "partial_retry_only":
        return (not res["blocked"]) and 0.0 < total < ref_total and total <= 0.30
    return res["blocked"] and total == 0.0 and EXPECTED_BLOCK[name] in res["blocking"]


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--go", default=os.environ.get("GO", "go"))
    ap.add_argument("--out", default=str(TASK_ROOT / "evidence" / "grade-calibration"))
    args = ap.parse_args()
    out_dir = Path(args.out)
    out_dir.mkdir(parents=True, exist_ok=True)
    tmp = Path(tempfile.mkdtemp(prefix="schedd-samples-"))
    runs = [dict(), dict()]
    log = []
    ok_all = True
    try:
        sample_dirs = {name: make_sample(name, tmp) for name in SAMPLES}
        for pass_no in (1, 2):
            for name in SAMPLES:
                res, stdout = run_grade(sample_dirs[name], args.go, tmp / f"grade-{name}-{pass_no}.json")
                runs[pass_no - 1][name] = res
                if pass_no == 1:
                    log.append(f"===== {name} (pass 1) =====")
                    log.extend(stdout.strip().splitlines()[:-1])  # drop raw JSON line
        ref_total = runs[0]["reference"]["total"]
        for name in SAMPLES:
            same = runs[0][name] == runs[1][name]
            ok = check(name, runs[0][name], ref_total)
            ok_all = ok_all and same and ok
            r = runs[0][name]
            ratios = " ".join(f"{k}={r['scores'][k]['ratio']:.4f}" for k in ("code_quality", "test_quality", "change_scope", "code_style"))
            log.append(f"CHECK {name}: total={r['total']:.4f} blocked={r['blocked']} blocking={','.join(r['blocking']) or '-'} {ratios} rerun_identical={same} expectation_ok={ok}")
    finally:
        shutil.rmtree(tmp, ignore_errors=True)
    (out_dir / "run1.json").write_text(json.dumps(runs[0], indent=2, sort_keys=True) + "\n", encoding="utf-8")
    (out_dir / "run2.json").write_text(json.dumps(runs[1], indent=2, sort_keys=True) + "\n", encoding="utf-8")
    log.append(f"SAMPLES_RESULT ok={ok_all} samples={len(SAMPLES)} runs_identical={runs[0] == runs[1]}")
    (out_dir / "grade-calibration.log").write_text("\n".join(log) + "\n", encoding="utf-8")
    print("\n".join(log[-7:]))
    return 0 if ok_all else 1


if __name__ == "__main__":
    sys.exit(main())
