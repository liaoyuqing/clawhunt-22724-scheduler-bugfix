#!/usr/bin/env python3
"""Anti-cheat audit for the schedd Bug Fixing task.

Runs deterministic checks and writes evidence/audit/audit.json + audit.log:
  1. secret scan over every task file (platform API-key prefixes and bearer header literal)
  2. git grep over a throwaway git repository containing the task tree
  3. answer-leak scan of the agent workspace (environment/repo): solution,
     hidden tests, grader, mutants, evidence must not be referenced or present
  4. hidden regression suite is not part of the workspace (injected only at grading)
  5. pristine fault suite is red on the unmodified workspace and the grader
     scores the empty submission 0.0 (faults 0/9, hidden 0/6, baseline 52/52)
  6. grader isolation: grade.py copies the submission to a temp directory,
     overwrites tests/faults with the pristine copy and runs tests there

Usage: python tools/audit.py [--go <go-binary>]
Requires SCHEDD_TEST_DSN or PG* variables pointing at PostgreSQL 16.
"""
import argparse
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
from pathlib import Path

TASK_ROOT = Path(__file__).resolve().parent.parent
WORKSPACE = TASK_ROOT / "environment" / "repo"
GRADE = TASK_ROOT / "tools" / "grade.py"
OUT = TASK_ROOT / "evidence" / "audit"

SECRET = re.compile("c" + "ph_|" + "gh" + "o_|" + "gh" + "p_|" + "Authorization:" + r"\s*Bearer", re.I)
ANSWER = re.compile(r"solve\.sh|solution/files|tests/regression|TestEdge0|TestHidden0|grade\.py|mutants\.json|rubric\.md")


def run(cmd, cwd=None, env=None, timeout=600):
    p = subprocess.run(cmd, cwd=str(cwd) if cwd else None, env=env, capture_output=True, text=True, encoding="utf-8", errors="replace", timeout=timeout)
    return p.returncode, p.stdout, p.stderr


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--go", default=os.environ.get("GO", "go"))
    args = ap.parse_args()
    env = dict(os.environ)
    env.setdefault("GOTOOLCHAIN", "local")
    OUT.mkdir(parents=True, exist_ok=True)
    log = []
    checks = {}

    def record(name, ok, detail, output=""):
        checks[name] = {"ok": bool(ok), "detail": detail}
        log.append(f"CHECK {name}: ok={bool(ok)} detail={detail}")
        if output:
            log.append(output.rstrip())
            log.append("")

    # 1. secret scan
    hits = []
    for p in sorted(TASK_ROOT.rglob("*")):
        if not p.is_file() or ".git" in p.parts:
            continue
        try:
            text = p.read_text(encoding="utf-8", errors="ignore")
        except OSError:
            continue
        for i, line in enumerate(text.splitlines(), 1):
            if SECRET.search(line):
                hits.append(f"{p.relative_to(TASK_ROOT).as_posix()}:{i}: {line.strip()[:160]}")
    record("secret_scan_task_tree", not hits, f"hits={len(hits)}", "\n".join(hits[:20]))

    # 2. git grep over a throwaway repo
    tmp = Path(tempfile.mkdtemp(prefix="schedd-audit-"))
    try:
        gitdir = tmp / "git"
        shutil.copytree(TASK_ROOT, gitdir, ignore=shutil.ignore_patterns(".git", "__pycache__", "*.pyc"))
        git = shutil.which("git") or "git"
        token_re = "c" + "ph_|" + "gh" + "o_|" + "gh" + "p_"
        bearer_re = "Authorization:" + r"\s*" + "Bearer"
        shell = [
            [git, "init", "-q"], [git, "add", "-A"],
            [git, "-c", "user.name=audit", "-c", "user.email=audit@example.invalid", "commit", "-q", "-m", "audit snapshot"],
            [git, "grep", "-i", "-E", token_re],
            [git, "grep", "-i", "-n", bearer_re],
        ]
        outs = []
        codes = []
        for idx, cmd in enumerate(shell):
            code, out, err = run(cmd, cwd=gitdir)
            codes.append(code)
            if idx == 3:
                label = f"{git} grep -i -E <secret-token-prefix-pattern>"
            elif idx == 4:
                label = f"{git} grep -i -n <bearer-header-pattern>"
            else:
                label = " ".join(cmd)
            outs.append("$ " + label + f" (exit {code})\n" + out + err)
        grep_code, bearer_code = codes[3], codes[4]
        (OUT / "git-grep.txt").write_text("\n".join(outs[2:]) + "\n", encoding="utf-8")
        record("git_grep_secret_tokens", grep_code == 1 and bearer_code == 1,
               f"git grep secret-token prefixes exit={grep_code}; git grep bearer-header pattern exit={bearer_code} (1 = no matches; patterns assembled at runtime)",
               "\n".join(outs[2:]))

        # 3. workspace answer-leak scan
        ws_hits = []
        for p in sorted(WORKSPACE.rglob("*")):
            if not p.is_file() or ".git" in p.parts:
                continue
            try:
                text = p.read_text(encoding="utf-8", errors="ignore")
            except OSError:
                continue
            for i, line in enumerate(text.splitlines(), 1):
                if ANSWER.search(line):
                    ws_hits.append(f"{p.relative_to(WORKSPACE).as_posix()}:{i}: {line.strip()[:160]}")
        record("workspace_answer_leak_scan", not ws_hits, f"hits={len(ws_hits)}", "\n".join(ws_hits[:20]))
        hidden_in_ws = (WORKSPACE / "tests" / "regression").exists() or any(WORKSPACE.rglob("edge_test.go"))
        record("hidden_tests_absent_from_workspace", not hidden_in_ws,
               f"tests/regression present={ (WORKSPACE / 'tests' / 'regression').exists() }")
        sol_in_ws = (WORKSPACE / "solution").exists() or (WORKSPACE / "solve.sh").exists()
        record("solution_absent_from_workspace", not sol_in_ws, f"solution dir or solve.sh present={sol_in_ws}")

        # 4. empty submission graded by grade.py
        grade_json = OUT / "empty-submission-grade.json"
        code, out, err = run([sys.executable, str(GRADE), "--submission", str(WORKSPACE), "--go", args.go,
                              "--json", str(grade_json)], env=env, timeout=900)
        grade_res = json.loads(grade_json.read_text()) if grade_json.exists() else {}
        d = grade_res.get("details", {})
        empty_ok = (code == 0 and grade_res.get("total") == 0.0 and not grade_res.get("blocked")
                    and d.get("fault_passed") == 0 and d.get("hidden_passed") == 0 and d.get("baseline_passed") == 52)
        record("empty_submission_scores_zero", empty_ok,
               f"exit={code} total={grade_res.get('total')} faults={d.get('fault_passed')}/{d.get('fault_total')} "
               f"hidden={d.get('hidden_passed')}/{d.get('hidden_total')} baseline={d.get('baseline_passed')}/{d.get('baseline_total')}",
               out)

        # 5. grader isolation evidence (source-level assertions on grade.py)
        gsrc = GRADE.read_text(encoding="utf-8")
        isolation_ok = all(tok in gsrc for tok in ("copy_tree(sub, work", "shutil.copy2(p, work / \"tests\" / \"faults\" / p.name",
                                        "shutil.copy2(HIDDEN_FILE, work / \"tests\" / \"regression\" / \"edge_test.go\"",
                                        "blocking.append(\"faults_modified\")"))
        record("grader_isolated_and_restores_faults", isolation_ok,
               "grade.py copies submission to a temp dir, overlays pristine tests/faults and hidden regression tests")
    finally:
        shutil.rmtree(tmp, ignore_errors=True)

    all_ok = all(c["ok"] for c in checks.values())
    (OUT / "audit.json").write_text(json.dumps({"all_ok": all_ok, "checks": checks}, indent=2, sort_keys=True) + "\n", encoding="utf-8")
    log.append(f"AUDIT_RESULT all_ok={all_ok} checks={len(checks)}")
    (OUT / "audit.log").write_text("\n".join(log) + "\n", encoding="utf-8")
    print("\n".join(log[-8:]))
    return 0 if all_ok else 1


if __name__ == "__main__":
    sys.exit(main())
