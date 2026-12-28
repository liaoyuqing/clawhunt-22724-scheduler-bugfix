#!/usr/bin/env python3
"""Mutation-test the schedd reference solution against the full verifier suite.

Each mutant in mutants/mutants.json is a one-spot weakening of the reference
solution (an incomplete fix). The script builds a fresh reference workspace,
applies the mutation, runs the full suite (52 baseline + 9 pristine faults +
6 edge + 6 hidden regression tests) and records which tests fail. Every mutant
must be killed by at least one test.

Usage: python tools/mutants.py [--go <go-binary>] [--json <out.json>] [--log <out.log>]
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
HIDDEN = TASK_ROOT / "tests" / "regression" / "edge_test.go"
MUTANTS = TASK_ROOT / "mutants" / "mutants.json"


def build_reference(dst):
    shutil.copytree(BASELINE, dst, ignore=shutil.ignore_patterns(".git", "__pycache__"))
    shutil.copy2(SOLUTION / "files" / "lease" / "lease.go", dst / "lease" / "lease.go")
    shutil.copy2(SOLUTION / "files" / "dag" / "dag.go", dst / "dag" / "dag.go")
    shutil.copy2(SOLUTION / "files" / "retry" / "retry.go", dst / "retry" / "retry.go")
    (dst / "tests" / "edge").mkdir(parents=True, exist_ok=True)
    shutil.copy2(SOLUTION / "edge_test.go", dst / "tests" / "edge" / "edge_test.go")
    (dst / "tests" / "regression").mkdir(parents=True, exist_ok=True)
    shutil.copy2(HIDDEN, dst / "tests" / "regression" / "edge_test.go")
    return dst


def run_suite(root, go_bin, env):
    p = subprocess.run([go_bin, "test", "-count=1", "-json", "-p", "4", "./..."], cwd=str(root), env=env,
                       capture_output=True, text=True, encoding="utf-8", errors="replace", timeout=900)
    failed = []
    passed = 0
    skipped = 0
    package_failed = []
    for line in p.stdout.splitlines():
        try:
            ev = json.loads(line)
        except ValueError:
            continue
        action = ev.get("Action")
        if action == "fail" and ev.get("Test"):
            failed.append(ev["Test"])
        if action == "pass" and ev.get("Test"):
            passed += 1
        if action == "skip" and ev.get("Test"):
            skipped += 1
        if action == "fail" and not ev.get("Test"):
            package_failed.append(ev.get("Package", ""))
    return p.returncode, sorted(set(failed)), passed, {"skipped": skipped, "package_failed": package_failed, "stderr_tail": p.stderr[-400:]}


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--go", default=os.environ.get("GO", "go"))
    ap.add_argument("--json", default=str(TASK_ROOT / "evidence" / "mutants" / "mutants.json"))
    ap.add_argument("--log", default=str(TASK_ROOT / "evidence" / "mutants" / "mutants.log"))
    args = ap.parse_args()
    env = dict(os.environ)
    env.setdefault("GOTOOLCHAIN", "local")
    env.setdefault("GOPROXY", "off")
    specs = json.loads(MUTANTS.read_text(encoding="utf-8"))
    tmp = Path(tempfile.mkdtemp(prefix="schedd-mutants-"))
    results = []
    lines = []
    try:
        for spec in specs:
            work = build_reference(tmp / spec["id"])
            target = work / spec["file"]
            text = target.read_text(encoding="utf-8")
            count = text.count(spec["old"])
            if count != 1:
                print(f"{spec['id']}: expected exactly 1 occurrence of mutation anchor, found {count}", file=sys.stderr)
                return 2
            target.write_text(text.replace(spec["old"], spec["new"]), encoding="utf-8")
            code, failed, passed, extra = run_suite(work, args.go, env)
            killed = len(failed) > 0
            rec = {
                "id": spec["id"],
                "name": spec["name"],
                "file": spec["file"],
                "killed": killed,
                "failed_tests": failed,
                "passed_tests": passed,
                "skipped_tests": extra["skipped"],
                "package_failed": extra["package_failed"],
                "exit": code,
            }
            if passed + len(failed) + extra["skipped"] != 73:
                rec["note"] = f"observed {passed}+{len(failed)}+{extra['skipped']} tests instead of 73: {extra['stderr_tail']}"
            if not killed and code != 1:
                rec["note"] = "non-test failure (compile/setup); not a valid kill: " + extra["stderr_tail"]
            results.append(rec)
            lines.append(f"{spec['id']} {spec['name']} killed={killed} exit={code} passed={passed} failed={len(failed)} skipped={extra['skipped']}: {', '.join(failed) or '-'}")
            print(lines[-1])
    finally:
        shutil.rmtree(tmp, ignore_errors=True)
    killed_n = sum(1 for r in results if r["killed"])
    out = {"total": len(results), "killed": killed_n, "mutants": results}
    Path(args.json).parent.mkdir(parents=True, exist_ok=True)
    Path(args.json).write_text(json.dumps(out, indent=2, sort_keys=True) + "\n", encoding="utf-8")
    lines.append(f"MUTANTS_RESULT killed={killed_n}/{len(results)}")
    Path(args.log).parent.mkdir(parents=True, exist_ok=True)
    Path(args.log).write_text("\n".join(lines) + "\n", encoding="utf-8")
    print(lines[-1])
    return 0 if killed_n == len(results) and len(results) == 10 else 1


if __name__ == "__main__":
    sys.exit(main())
