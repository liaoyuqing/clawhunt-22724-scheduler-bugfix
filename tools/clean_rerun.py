#!/usr/bin/env python3
"""Two clean reruns of the schedd task from a fresh clone.

For each run the script takes the clone's pristine environment/repo, applies the
clone's solution/solve.sh, overlays the clone's hidden regression suite (as the
verifier does), then records deterministic artifacts:
  - tests.txt: sorted "PASS/FAIL name" for every test (no timings)
  - repro.txt: tools/repro.sh fixed output (fixed seed 20261228)
  - grade.json: tools/grade.py result (submission path removed)
The two runs must be byte-identical. Baseline counts are also recorded.

Usage: python tools/clean_rerun.py --clone <clean-clone-dir> [--go <go>] [--out <dir>]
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

HERE = Path(__file__).resolve().parent
TASK_ROOT = HERE.parent


def run(cmd, cwd, env, timeout=900):
    p = subprocess.run(cmd, cwd=str(cwd), env=env, capture_output=True, text=True, encoding="utf-8", errors="replace", timeout=timeout)
    return p.returncode, p.stdout, p.stderr


def bash_bin():
    """Return a POSIX-capable bash (on Windows, Git for Windows bash)."""
    if os.environ.get("BASH"):
        return os.environ["BASH"]
    if os.name == "nt":
        git = shutil.which("git")
        if git:
            root = Path(git).resolve().parent.parent
            for cand in (root / "bin" / "bash.exe", root / "usr" / "bin" / "bash.exe",
                         Path("C:/Program Files/Git/bin/bash.exe")):
                if cand.exists():
                    return str(cand)
        return "bash"
    return "bash"


def test_outcomes(out):
    res = {}
    for line in out.splitlines():
        try:
            ev = json.loads(line)
        except ValueError:
            continue
        if ev.get("Test") and ev.get("Action") in ("pass", "fail", "skip"):
            res.setdefault(ev["Test"], set()).add(ev["Action"])
    lines = []
    for name in sorted(res):
        acts = res[name]
        state = "FAIL" if "fail" in acts else ("SKIP" if "skip" in acts else ("PASS" if acts == {"pass"} else "PARTIAL"))
        lines.append(f"{state} {name}")
    return "\n".join(lines) + "\n"


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--clone", required=True)
    ap.add_argument("--go", default=os.environ.get("GO", "go"))
    ap.add_argument("--out", default=str(TASK_ROOT / "evidence" / "clean-rerun"))
    args = ap.parse_args()
    clone = Path(args.clone).resolve()
    out_dir = Path(args.out)
    out_dir.mkdir(parents=True, exist_ok=True)
    env = dict(os.environ)
    env.setdefault("GOTOOLCHAIN", "local")
    env.setdefault("GOPROXY", "off")
    tmp = Path(tempfile.mkdtemp(prefix="schedd-clean-"))
    artifacts = []
    log = []
    try:
        # baseline on the clone
        base = tmp / "baseline"
        shutil.copytree(clone / "environment" / "repo", base, ignore=shutil.ignore_patterns(".git"))
        code, so, se = run([args.go, "test", "-count=1", "-json", "-p", "4", "./..."], base, env)
        outcomes = test_outcomes(so)
        npass = outcomes.count("PASS ")
        nfail = outcomes.count("FAIL ")
        log.append(f"baseline exit={code} pass={npass} fail={nfail}")
        if not (code == 1 and npass == 52 and nfail == 9):
            log.append("CLEAN_RERUN_FAILED baseline counts unexpected")
            (out_dir / "summary.json").write_text(json.dumps({"ok": False, "log": log}, indent=2) + "\n")
            print("\n".join(log))
            return 1
        (out_dir / "baseline.txt").write_text(outcomes, encoding="utf-8")

        for n in (1, 2):
            work = tmp / f"run{n}"
            shutil.copytree(clone / "environment" / "repo", work, ignore=shutil.ignore_patterns(".git"))
            senv = dict(env)
            senv["SCHEDD_WORKSPACE"] = work.as_posix()
            code, so, se = run([bash_bin(), (clone / "solution" / "solve.sh").as_posix()], clone, senv)
            log.append(f"run{n} solve exit={code} out={so.strip()}")
            # Grade the solved workspace first: grade.py injects the hidden
            # regression suite itself and must see a candidate workspace (no
            # tests/regression directory present yet).
            gjson = work / "grade.json"
            code, so, se = run([sys.executable, str(clone / "tools" / "grade.py"), "--submission", str(work),
                                "--go", args.go, "--json", str(gjson)], work, env)
            g = json.loads(gjson.read_text(encoding="utf-8"))
            g.pop("submission", None)
            (work / "grade.json").write_text(json.dumps(g, indent=2, sort_keys=True) + "\n", encoding="utf-8")
            log.append(f"run{n} grade exit={code} total={g['total']:.4f} blocked={g['blocked']}")
            (work / "tests" / "regression").mkdir(parents=True, exist_ok=True)
            shutil.copy2(clone / "tests" / "regression" / "edge_test.go", work / "tests" / "regression" / "edge_test.go")
            code, so, se = run([args.go, "test", "-count=1", "-json", "-p", "4", "./..."], work, env)
            outcomes = test_outcomes(so)
            (work / "tests.txt").write_text(outcomes, encoding="utf-8")
            log.append(f"run{n} suite exit={code} pass={outcomes.count('PASS ')} fail={outcomes.count('FAIL ')}")
            code, so, se = run([args.go, "run", "./cmd/repro", "-expect", "fixed", "-fixtures", "testdata/seed_workflows.json"],
                               work, env)
            (work / "repro.txt").write_text(so, encoding="utf-8")
            log.append(f"run{n} repro exit={code} tail={so.strip().splitlines()[-1] if so.strip() else ''}")
            artifacts.append(work)
        same = {}
        for fname in ("tests.txt", "repro.txt", "grade.json"):
            a = (artifacts[0] / fname).read_bytes()
            b = (artifacts[1] / fname).read_bytes()
            same[fname] = a == b
            (out_dir / f"run1-{fname}").write_bytes(a)
            (out_dir / f"run2-{fname}").write_bytes(b)
        g0 = json.loads((artifacts[0] / "grade.json").read_text(encoding="utf-8"))
        ok = (all(same.values()) and artifacts[0].joinpath("tests.txt").read_text().count("FAIL ") == 0
              and not g0["blocked"] and g0["total"] >= 0.90)
        (out_dir / "diff.log").write_text("".join(f"{k}: identical={v}\n" for k, v in same.items()), encoding="utf-8")
        (out_dir / "summary.json").write_text(json.dumps({"ok": ok, "identical": same, "log": log}, indent=2) + "\n", encoding="utf-8")
        (out_dir / "rerun.log").write_text("\n".join(log) + f"\nCLEAN_RERUN_RESULT ok={ok} identical={same}\n", encoding="utf-8")
        print("\n".join(log[-8:]))
        print(f"CLEAN_RERUN_RESULT ok={ok} identical={same}")
        return 0 if ok else 1
    finally:
        shutil.rmtree(tmp, ignore_errors=True)


if __name__ == "__main__":
    sys.exit(main())
