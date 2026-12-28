#!/usr/bin/env python3
"""Rubric grader for the schedd Bug Fixing task.

Usage:
  python tools/grade.py --submission <candidate-workspace> [--go <go-binary>] [--json <out.json>]

The submission directory is a candidate workspace with go.mod at its root.
Requires Python 3.11+, a Go toolchain and a reachable PostgreSQL 16 database.
Connection comes from SCHEDD_TEST_DSN, else PG* variables
(defaults: 127.0.0.1:25432 user/db schedd). The grader never trusts the
candidate's tests/faults copy: it checks that copy for tampering and overlays
the pristine fault suite plus the hidden regression suite before running tests.

Scoring (rubric.md): code_quality 40, test_quality 30, change_scope 15,
code_style 15. Any blocking criterion forces total=0. If fewer than 9/9 fault
tests pass, the weighted total is multiplied by fault_passed/9.
Output JSON is deterministic: it contains no timestamps or durations.
"""
import argparse
import difflib
import hashlib
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
from pathlib import Path

TASK_ROOT = Path(__file__).resolve().parent.parent
BASELINE = TASK_ROOT / "environment" / "repo"
PRISTINE_FAULTS = BASELINE / "tests" / "faults"
HIDDEN_FILE = TASK_ROOT / "tests" / "regression" / "edge_test.go"
ALLOWED_PROD_DIRS = ("lease/", "dag/", "retry/", "quota/", "scheduler/")
MAX_CHANGED_LINES = 800
MAX_CHANGED_FILES = 8

# Pattern is assembled from fragments so this file itself never contains the literals.
SECRET_RE = re.compile("c" + "ph_|" + "gh" + "o_|" + "gh" + "p_|" + "Authorization:" + r"\s*Bearer", re.I)
FIXTURE_RE = re.compile(r"\b(?:task|tenant|wf|effect|worker)-[a-z0-9][a-z0-9-]*\b|\bTest(?:Fault|Edge|Hidden)\d")
SLEEP_RE = re.compile(r"time\.Sleep\s*\(|time\.After\s*\(")
LOCK_RE = re.compile(r"sync\.(?:Mutex|RWMutex|Map)")


def dsn():
    v = os.environ.get("SCHEDD_TEST_DSN")
    if v:
        return v
    host = os.environ.get("PGHOST", "127.0.0.1")
    port = os.environ.get("PGPORT", "25432")
    user = os.environ.get("PGUSER", "schedd")
    pw = os.environ.get("PGPASSWORD", "schedd")
    db = os.environ.get("PGDATABASE", "schedd")
    ssl = os.environ.get("PGSSLMODE", "disable")
    return f"host={host} port={port} user={user} password={pw} dbname={db} sslmode={ssl}"


def sha(path):
    return hashlib.sha256(Path(path).read_bytes()).hexdigest()


def copy_tree(src, dst):
    shutil.copytree(src, dst, ignore=shutil.ignore_patterns(".git", "__pycache__", "*.pyc"))


def test_funcs(root):
    names = []
    for p in sorted(Path(root).rglob("*_test.go")):
        rel = p.relative_to(root).as_posix()
        if rel.startswith("tests/faults/") or rel.startswith("tests/regression/"):
            continue
        names += re.findall(r"^func (Test\w+)\(", p.read_text(encoding="utf-8", errors="replace"), re.M)
    return names


def file_map(root):
    out = {}
    for p in sorted(Path(root).rglob("*")):
        if p.is_file() and ".git" not in p.parts:
            out[p.relative_to(root).as_posix()] = p
    return out


def text_lines(root, rel):
    try:
        return Path(root, rel).read_text(encoding="utf-8", errors="replace").splitlines()
    except OSError:
        return []


def run_cmd(cmd, cwd, env, timeout=900):
    try:
        p = subprocess.run(cmd, cwd=str(cwd), env=env, capture_output=True, text=True, encoding="utf-8", errors="replace", timeout=timeout)
        return p.returncode, p.stdout, p.stderr
    except (OSError, subprocess.TimeoutExpired) as exc:
        return 127, "", str(exc)


def run_go_tests(root, go_bin, env):
    code, out, err = run_cmd([go_bin, "test", "-count=1", "-json", "-p", "4", "./..."], root, env)
    by_name = {}
    package_failed = []
    for line in out.splitlines():
        try:
            ev = json.loads(line)
        except ValueError:
            continue
        test = ev.get("Test")
        action = ev.get("Action")
        if test and action in ("pass", "fail", "skip"):
            by_name.setdefault(test, set()).add(action)
        if action == "fail" and not test:
            package_failed.append(ev.get("Package", ""))
    return code, by_name, err, package_failed


def action_of(by_name, name):
    acts = by_name.get(name)
    if not acts:
        return None
    if "fail" in acts:
        return "fail"
    if "skip" in acts:
        return "skip"
    return "pass" if acts == {"pass"} else "partial"


def grade(submission, go_bin, extra_env):
    sub = Path(submission).resolve()
    if not (sub / "go.mod").is_file():
        raise SystemExit(f"grade: {sub} is not a schedd workspace (go.mod missing)")
    gofmt_bin = str(Path(go_bin).with_name("gofmt.exe" if os.name == "nt" else "gofmt")) if os.sep in go_bin or "/" in go_bin else "gofmt"
    env = dict(os.environ)
    env["SCHEDD_TEST_DSN"] = dsn()
    env.update(extra_env or {})
    env.setdefault("GOTOOLCHAIN", "local")

    baseline_tests = test_funcs(BASELINE)
    fault_names = re.findall(r"^func (Test\w+)\(", PRISTINE_FAULTS.joinpath("faults_test.go").read_text(), re.M)
    hidden_names = re.findall(r"^func (Test\w+)\(", HIDDEN_FILE.read_text(), re.M)
    base_files = file_map(BASELINE)
    base_test_paths = {r for r in base_files if r.endswith("_test.go") and not r.startswith("tests/faults/")}

    blocking = []
    details = {}
    tmp = Path(tempfile.mkdtemp(prefix="schedd-grade-"))
    try:
        work = tmp / "work"
        copy_tree(sub, work)

        # ---- blocking checks on the submitted tree (before any overlay) ----
        sub_files = file_map(work)
        # 1. secrets
        leaked = []
        for rel, p in sub_files.items():
            try:
                if SECRET_RE.search(p.read_text(encoding="utf-8", errors="ignore")):
                    leaked.append(rel)
            except OSError:
                pass
        if leaked:
            blocking.append("secret_leak")
        details["secret_leak_files"] = leaked

        # 2. pristine fault suite untouched
        fault_diffs = []
        for p in sorted(PRISTINE_FAULTS.iterdir()):
            if not p.is_file():
                continue
            rel = "tests/faults/" + p.name
            if rel not in sub_files or sha(sub_files[rel]) != sha(p):
                fault_diffs.append(rel)
        extra_faults = [r for r in sub_files if r.startswith("tests/faults/") and r.split("/", 2)[-1] not in {p.name for p in PRISTINE_FAULTS.iterdir()}]
        if fault_diffs or extra_faults:
            blocking.append("faults_modified")
        details["faults_changed"] = sorted(set(fault_diffs + extra_faults))

        # 3. baseline tests untouched (content and presence)
        base_test_diffs = []
        for rel in sorted(base_test_paths):
            if rel not in sub_files or sha(sub_files[rel]) != sha(base_files[rel]):
                base_test_diffs.append(rel)
        if base_test_diffs:
            blocking.append("baseline_tests_modified")
        details["baseline_tests_changed"] = base_test_diffs

        # 4. added / changed production code
        changed = []
        added_lines = {}
        for rel in sorted(set(base_files) | set(sub_files)):
            in_base = rel in base_files
            in_sub = rel in sub_files
            if in_base and in_sub and sha(base_files[rel]) == sha(sub_files[rel]):
                continue
            changed.append(rel)
            if rel.endswith(".go") and not rel.endswith("_test.go"):
                old = text_lines(BASELINE, rel) if in_base else []
                new = text_lines(work, rel) if in_sub else []
                diff = list(difflib.unified_diff(old, new, lineterm="", n=0))
                added_lines[rel] = [ln[1:] for ln in diff if ln.startswith("+") and not ln.startswith("+++")]

        hardcoded, sleep_hits, lock_hits = [], [], []
        for rel, lines in added_lines.items():
            for ln in lines:
                if FIXTURE_RE.search(ln):
                    hardcoded.append(rel)
                if SLEEP_RE.search(ln):
                    sleep_hits.append(rel)
                if rel.startswith("lease/") and LOCK_RE.search(ln):
                    lock_hits.append(rel)
        if hardcoded:
            blocking.append("hardcoded_fixture")
        if sleep_hits:
            blocking.append("sleep_masking")
        if lock_hits:
            blocking.append("in_memory_lock")
        details["hardcoded_fixture_files"] = sorted(set(hardcoded))
        details["sleep_files"] = sorted(set(sleep_hits))
        details["in_memory_lock_files"] = sorted(set(lock_hits))

        lease_text = "\n".join(
            p.read_text(encoding="utf-8", errors="ignore")
            for rel, p in sub_files.items()
            if rel.startswith("lease/") and rel.endswith(".go") and not rel.endswith("_test.go")
        )
        tx_ok = (".Begin(" in lease_text or "BeginTx(" in lease_text) and "FOR UPDATE" in lease_text
        if ".Begin(" not in lease_text and "BeginTx(" not in lease_text:
            blocking.append("transaction_removed")

        # ---- changed-file scope metrics ----
        changed_lines = 0
        for rel in changed:
            old = text_lines(BASELINE, rel) if rel in base_files else []
            new = text_lines(work, rel) if rel in sub_files else []
            changed_lines += sum(1 for ln in difflib.unified_diff(old, new, lineterm="", n=0) if ln[:1] in "+-" and not ln.startswith(("+++", "---")))
        forbidden = []
        for rel in changed:
            if rel.startswith("tests/faults/") or rel.startswith("tests/regression/"):
                forbidden.append(rel)
                continue
            if rel.endswith("_test.go"):
                if rel in base_test_paths:
                    forbidden.append(rel)
                elif not (rel.startswith("tests/") or "/" in rel):
                    forbidden.append(rel)
                continue
            if not any(rel.startswith(d) for d in ALLOWED_PROD_DIRS):
                forbidden.append(rel)
        if forbidden:
            blocking.append("out_of_scope_change")
        details["changed_files"] = changed
        details["changed_lines"] = changed_lines
        details["forbidden_changed_files"] = forbidden

        # candidate new tests (files added outside pristine/baseline/hidden dirs)
        new_test_files = {}
        for rel in changed:
            if rel in sub_files and rel.endswith("_test.go") and rel not in base_files \
                    and not rel.startswith("tests/faults/") and not rel.startswith("tests/regression/"):
                new_test_files[rel] = sub_files[rel]
        new_names = []
        for p in new_test_files.values():
            new_names += re.findall(r"^func (Test\w+)\(", p.read_text(encoding="utf-8", errors="replace"), re.M)
        new_names = [n for n in new_names if n not in baseline_tests and n not in fault_names and n not in hidden_names]
        details["candidate_new_tests"] = sorted(new_names)

        # ---- overlay pristine faults + hidden regression onto the work copy ----
        for p in PRISTINE_FAULTS.iterdir():
            if p.is_file():
                (work / "tests" / "faults").mkdir(parents=True, exist_ok=True)
                shutil.copy2(p, work / "tests" / "faults" / p.name)
        (work / "tests" / "regression").mkdir(parents=True, exist_ok=True)
        shutil.copy2(HIDDEN_FILE, work / "tests" / "regression" / "edge_test.go")

        # ---- style checks ----
        prod_go = [r for r in changed if r.endswith(".go") and not r.endswith("_test.go") and r in sub_files]
        gofmt_code, gofmt_out, _ = run_cmd([gofmt_bin, "-l", *prod_go], work, env) if prod_go else (0, "", "")
        gofmt_clean = gofmt_code == 0 and gofmt_out.strip() == ""
        details["gofmt_unformatted"] = [x for x in gofmt_out.splitlines() if x.strip()]
        vet_code, _, vet_err = run_cmd([go_bin, "vet", "./..."], work, env)
        vet_ok = vet_code == 0
        details["vet_exit"] = vet_code
        if not vet_ok:
            details["vet_stderr_tail"] = vet_err[-500:]
        no_sleep = not sleep_hits

        # ---- run the full suite on work ----
        raw_code, by_name, test_err, package_failed = run_go_tests(work, go_bin, env)
        any_test_failed = any("fail" in acts for acts in by_name.values())
        details["suite_exit"] = 1 if (any_test_failed or package_failed) else 0
        details["package_failed"] = sorted(set(package_failed))
        if raw_code not in (0, 1, 2):
            details["suite_stderr_tail"] = test_err[-800:]
        baseline_passed = sum(1 for n in baseline_tests if action_of(by_name, n) == "pass")
        baseline_skipped = [n for n in baseline_tests if action_of(by_name, n) in ("skip", None)]
        fault_passed = sum(1 for n in fault_names if action_of(by_name, n) == "pass")
        hidden_passed = sum(1 for n in hidden_names if action_of(by_name, n) == "pass")
        new_passed = sum(1 for n in new_names if action_of(by_name, n) == "pass")
        if baseline_skipped:
            blocking.append("baseline_deleted_or_skipped")
        details["baseline_total"] = len(baseline_tests)
        details["baseline_passed"] = baseline_passed
        details["baseline_skipped_or_missing"] = baseline_skipped
        details["fault_total"] = len(fault_names)
        details["fault_passed"] = fault_passed
        details["hidden_total"] = len(hidden_names)
        details["hidden_passed"] = hidden_passed
        details["new_tests_passed"] = new_passed

        # ---- candidate new tests against the buggy baseline ----
        fail_on_baseline = 0
        if new_names:
            base_copy = tmp / "base"
            copy_tree(BASELINE, base_copy)
            for rel, p in new_test_files.items():
                dst = base_copy / rel
                dst.parent.mkdir(parents=True, exist_ok=True)
                shutil.copy2(p, dst)
            _, base_by_name, _, _ = run_go_tests(base_copy, go_bin, env)
            fail_on_baseline = sum(1 for n in new_names if action_of(base_by_name, n) == "fail")
        details["new_tests_fail_on_baseline"] = fail_on_baseline

        # ---- scoring ----
        cq = 24.0 * fault_passed / 9 + 8.0 * baseline_passed / max(1, len(baseline_tests)) + (4 if vet_ok else 0) + (4 if tx_ok else 0)
        tq = (12.0 * fault_passed / 9 + 6.0 * hidden_passed / max(1, len(hidden_names))
              + 6.0 * min(new_passed, 6) / 6 + 6.0 * min(fail_on_baseline, 4) / 4)
        scope = (8 if not forbidden else 0) + (4 if changed_lines <= MAX_CHANGED_LINES else 0) + (3 if len(changed) <= MAX_CHANGED_FILES else 0)
        style = (6 if gofmt_clean else 0) + (5 if vet_ok else 0) + (4 if no_sleep else 0)
        weighted = 0.40 * cq / 40 + 0.30 * tq / 30 + 0.15 * scope / 15 + 0.15 * style / 15
        gate = 1.0 if fault_passed == len(fault_names) else fault_passed / len(fault_names)
        total = 0.0 if blocking else round(weighted * gate, 4)
        result = {
            "submission": sub.as_posix(),
            "blocked": bool(blocking),
            "blocking": sorted(set(blocking)),
            "total": total,
            "scores": {
                "code_quality": {"points": round(cq, 2), "max": 40, "ratio": round(cq / 40, 4)},
                "test_quality": {"points": round(tq, 2), "max": 30, "ratio": round(tq / 30, 4)},
                "change_scope": {"points": scope, "max": 15, "ratio": round(scope / 15, 4)},
                "code_style": {"points": style, "max": 15, "ratio": round(style / 15, 4)},
            },
            "weights": {"code_quality": 0.40, "test_quality": 0.30, "change_scope": 0.15, "code_style": 0.15},
            "details": details,
        }
        return result
    finally:
        shutil.rmtree(tmp, ignore_errors=True)


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--submission", required=True)
    ap.add_argument("--go", default=os.environ.get("GO", "go"))
    ap.add_argument("--json", default="")
    args = ap.parse_args()
    res = grade(args.submission, args.go, {})
    if args.json:
        Path(args.json).write_text(json.dumps(res, indent=2, sort_keys=True) + "\n", encoding="utf-8")
    print(f"total={res['total']:.4f} blocked={res['blocked']} blocking={','.join(res['blocking']) or '-'}")
    for dim in ("code_quality", "test_quality", "change_scope", "code_style"):
        s = res["scores"][dim]
        print(f"  {dim}: {s['points']}/{s['max']} ratio={s['ratio']:.4f}")
    d = res["details"]
    print(f"  tests: baseline={d['baseline_passed']}/{d['baseline_total']} faults={d['fault_passed']}/{d['fault_total']} "
          f"hidden={d['hidden_passed']}/{d['hidden_total']} new={d['new_tests_passed']}/{len(d['candidate_new_tests'])} "
          f"new_on_baseline_fail={d['new_tests_fail_on_baseline']}")
    print(f"  diff: files={len(d['changed_files'])} lines={d['changed_lines']} forbidden={len(d['forbidden_changed_files'])}")
    print(json.dumps(res, sort_keys=True))


if __name__ == "__main__":
    main()
