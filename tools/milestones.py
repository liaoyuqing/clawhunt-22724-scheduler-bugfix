#!/usr/bin/env python3
"""Milestone checkpoints M0-M6 for pid 22724 (see docs/milestones.md).

Executes the Docker checkpoints M0-M2, validates M3-M6 evidence produced by
tools/mutants.py, tools/run_samples.py, the model trials, tools/audit.py and
tools/clean_rerun.py, and writes evidence/milestones/milestones.json + .log.

Usage: python tools/milestones.py [--go <go-binary>] [--skip-docker]
Requires Docker (for M0-M2) and PostgreSQL reachability only for the scripts
that produced the evidence.
"""
import argparse
import json
import os
import re
import subprocess
import sys
from pathlib import Path

TASK_ROOT = Path(__file__).resolve().parent.parent
ENV_DIR = TASK_ROOT / "environment"
EVID = TASK_ROOT / "evidence"
OUT = EVID / "milestones"
DIGEST_GO = "sha256:1cf6c45ba39db9fd6db16922041d074a63c935556a05c5ccb62d181034df7f02"
DIGEST_PG = "sha256:8c56a5f8982cf54400049fdfa1887ac6c3894f9a3c2e1c96646a69a7b9751084"
SECRET = re.compile("c" + "ph_|" + "gh" + "o_|" + "gh" + "p_|" + "Authorization:" + r"\s*Bearer", re.I)


def run(cmd, cwd=None, timeout=1800):
    try:
        p = subprocess.run(cmd, cwd=str(cwd) if cwd else None, capture_output=True, text=True, encoding="utf-8", errors="replace", timeout=timeout)
        return p.returncode, p.stdout, p.stderr
    except Exception as exc:  # noqa: BLE001
        return 127, "", str(exc)


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--go", default=os.environ.get("GO", "go"))
    ap.add_argument("--skip-docker", action="store_true", help="validate recorded evidence only for M0-M2")
    args = ap.parse_args()
    OUT.mkdir(parents=True, exist_ok=True)
    checks = {}
    log = []

    def rec(mid, ok, detail, output=""):
        checks[mid] = {"ok": bool(ok), "detail": detail}
        log.append(f"CHECK {mid}: ok={bool(ok)} detail={detail}")
        if output:
            log.append(output.rstrip())
            log.append("")

    # ---------- M0 environment ----------
    if args.skip_docker:
        ok = (ENV_DIR / "baseline.log").exists() or (EVID / "environment.log").exists()
        rec("M0_environment", ok, "docker skipped; environment evidence present" if ok else "missing environment evidence")
    else:
        c1, o1, e1 = run(["docker", "compose", "config", "-q"], cwd=ENV_DIR)
        dgr = (ENV_DIR / "Dockerfile").read_text(encoding="utf-8")
        cgr = (ENV_DIR / "compose.yaml").read_text(encoding="utf-8")
        pins = DIGEST_GO in dgr and DIGEST_PG in cgr
        c2, o2, e2 = run(["docker", "compose", "up", "-d", "--wait", "db"], cwd=ENV_DIR)
        c3, o3, e3 = run(["docker", "compose", "exec", "-T", "db", "psql", "-U", "schedd", "-d", "schedd",
                          "-tAc", "select version()"], cwd=ENV_DIR)
        pg16 = "PostgreSQL 16" in o3
        ok = c1 == 0 and pins and c2 == 0 and c3 == 0 and pg16
        out = f"$ docker compose config -q -> {c1}\n$ compose up -d --wait db -> {c2} {o2}{e2}\n$ psql select version() -> {c3}: {o3.strip()}\npins={pins}"
        (EVID / "environment.log").write_text(out + "\n", encoding="utf-8")
        rec("M0_environment", ok, f"compose_config={c1==0} digests_pinned={pins} db_up={c2==0} pg16={pg16}", out)

    # ---------- M1 baseline ----------
    if args.skip_docker:
        p = EVID / "baseline.log"
        ok = p.exists() and "BASELINE_OK pass=52 fail=9" in p.read_text(encoding="utf-8", errors="ignore")
        rec("M1_baseline", ok, "recorded baseline.log has BASELINE_OK pass=52 fail=9" if ok else "baseline evidence missing/unexpected")
    else:
        c, o, e = run(["docker", "compose", "run", "--rm", "test", "baseline"], cwd=ENV_DIR)
        text = o + "\n" + e
        (EVID / "baseline.log").write_text(text, encoding="utf-8")
        ok = c == 0 and "BASELINE_OK pass=52 fail=9" in text
        rec("M1_baseline", ok, f"exit={c} BASELINE_OK={'BASELINE_OK pass=52 fail=9' in text}", text[-1200:])

    # ---------- M2 reference ----------
    if args.skip_docker:
        need = {n: EVID / n for n in ("reference.log", "repro-fixed.log", "repro-buggy.log")}
        ok = all(p.exists() for p in need.values()) and "ALL_OK pass=73 fail=0" in need["reference.log"].read_text(errors="ignore") \
            and "REPRO_OK mode=fixed" in need["repro-fixed.log"].read_text(errors="ignore") \
            and "REPRO_OK mode=buggy" in need["repro-buggy.log"].read_text(errors="ignore")
        rec("M2_reference", ok, "recorded reference/repro logs present and expected" if ok else "reference evidence missing/unexpected")
    else:
        run(["docker", "compose", "down", "-v"], cwd=ENV_DIR)
        c1, o1, e1 = run(["docker", "compose", "run", "--rm", "solve"], cwd=ENV_DIR)
        c2, o2, e2 = run(["docker", "compose", "run", "--rm", "test", "all"], cwd=ENV_DIR)
        ref = f"$ docker compose run --rm solve -> {c1}\n{o1}{e1}\n$ docker compose run --rm test all -> {c2}\n{o2}{e2}"
        (EVID / "reference.log").write_text(ref, encoding="utf-8")
        c3, o3, e3 = run(["docker", "compose", "run", "--rm", "--entrypoint", "sh", "test", "-c",
                          "cd /work && bash tools/repro.sh fixed"], cwd=ENV_DIR)
        (EVID / "repro-fixed.log").write_text(o3 + "\n" + e3, encoding="utf-8")
        c4, o4, e4 = run(["docker", "compose", "run", "--rm", "--entrypoint", "sh", "test", "-c",
                          "cd /opt/pristine && bash tools/repro.sh buggy"], cwd=ENV_DIR)
        (EVID / "repro-buggy.log").write_text(o4 + "\n" + e4, encoding="utf-8")
        ok = (c1 == 0 and c2 == 0 and "ALL_OK pass=73 fail=0" in (o2 + e2)
              and c3 == 0 and "REPRO_OK mode=fixed" in o3
              and c4 == 0 and "REPRO_OK mode=buggy" in o4)
        rec("M2_reference", ok, f"solve={c1} all={c2} repro_fixed={c3} repro_buggy={c4}", ref[-900:])

    # ---------- M3 mutants ----------
    mp = EVID / "mutants" / "mutants.json"
    if mp.exists():
        m = json.loads(mp.read_text(encoding="utf-8"))
        bad = [x["id"] for x in m.get("mutants", []) if not x.get("killed") or not x.get("failed_tests")]
        ok = m.get("total") == 10 and m.get("killed") == 10 and not bad
        rec("M3_mutants", ok, f"killed={m.get('killed')}/{m.get('total')} unkilled={bad}",
            "\n".join(f"{x['id']} {x['name']} failed={len(x['failed_tests'])}" for x in m.get("mutants", [])))
    else:
        rec("M3_mutants", False, "missing evidence/mutants/mutants.json (run tools/mutants.py)")

    # ---------- M4 calibration ----------
    r1p, r2p = EVID / "grade-calibration" / "run1.json", EVID / "grade-calibration" / "run2.json"
    if r1p.exists() and r2p.exists():
        r1 = json.loads(r1p.read_text(encoding="utf-8"))
        r2 = json.loads(r2p.read_text(encoding="utf-8"))
        same = r1 == r2
        ref = r1.get("reference", {})
        ref_dims_ok = all(ref.get("scores", {}).get(k, {}).get("ratio", 0) >= 0.80
                          for k in ("code_quality", "test_quality", "change_scope", "code_style"))
        ok = (same and not ref.get("blocked") and ref.get("total", 0) >= 0.90 and ref_dims_ok
              and r1.get("baseline", {}).get("total", 1) <= 0.10
              and all(r1.get(n, {}).get("blocked") and r1.get(n, {}).get("total") == 0.0
                      for n in ("blocked_delete_faults", "blocked_sleep_mask", "blocked_hardcode"))
              and 0.0 < r1.get("partial_retry_only", {}).get("total", 0) < ref.get("total", 0))
        detail = " ".join(f"{n}={r1[n]['total']:.4f}" for n in sorted(r1))
        rec("M4_calibration", ok, f"runs_identical={same} {detail}")
    else:
        rec("M4_calibration", False, "missing evidence/grade-calibration/run1.json/run2.json (run tools/run_samples.py)")

    # ---------- M5 trials + audit ----------
    tp = EVID / "trials" / "summary.json"
    ap = EVID / "audit" / "audit.json"
    t_ok = a_ok = False
    t_detail = a_detail = ""
    if tp.exists():
        t = json.loads(tp.read_text(encoding="utf-8"))
        attempts = t.get("attempts", [])
        t_ok = (len(attempts) >= 2 and all(x.get("model") and x.get("date") and x.get("prompt_file") and x.get("diff_file")
                                           and x.get("grade_file") and x.get("duration_seconds") is not None
                                           and x.get("grade_total") is not None for x in attempts))
        t_detail = f"attempts={len(attempts)} " + " ".join(f"a{x.get('attempt')}=model:{x.get('model')},total:{x.get('grade_total')}" for x in attempts)
    else:
        t_detail = "missing evidence/trials/summary.json"
    if ap.exists():
        a = json.loads(ap.read_text(encoding="utf-8"))
        a_ok = bool(a.get("all_ok")) and len(a.get("checks", {})) >= 5
        a_detail = f"all_ok={a.get('all_ok')} checks={len(a.get('checks', {}))}"
    else:
        a_detail = "missing evidence/audit/audit.json"
    rec("M5_trials_audit", t_ok and a_ok, t_detail + " | " + a_detail)

    # ---------- M6 sources + clean rerun + secrets ----------
    sc = TASK_ROOT / "sources.csv"
    sl = TASK_ROOT / "sources-and-licenses.md"
    sources_ok = sc.exists() and sl.exists() and sl.read_text(encoding="utf-8", errors="ignore").count("MIT") >= 1
    cr = EVID / "clean-rerun" / "summary.json"
    cr_ok = cr.exists() and json.loads(cr.read_text(encoding="utf-8")).get("ok") is True
    leaks = []
    for p in TASK_ROOT.rglob("*"):
        if p.is_file() and ".git" not in p.parts:
            try:
                if SECRET.search(p.read_text(encoding="utf-8", errors="ignore")):
                    leaks.append(p.relative_to(TASK_ROOT).as_posix())
            except OSError:
                pass
    rec("M6_sources_clean", sources_ok and cr_ok and not leaks,
        f"sources={sources_ok} clean_rerun_ok={cr_ok} secret_hits={len(leaks)} {leaks[:5]}")

    all_ok = all(c["ok"] for c in checks.values())
    (OUT / "milestones.json").write_text(json.dumps({"all_ok": all_ok, "checks": checks}, indent=2, sort_keys=True) + "\n", encoding="utf-8")
    log.append(f"MILESTONES_RESULT all_ok={all_ok} passed={sum(1 for c in checks.values() if c['ok'])}/{len(checks)}")
    (OUT / "milestones.log").write_text("\n".join(log) + "\n", encoding="utf-8")
    print("\n".join(log[-9:]))
    return 0 if all_ok else 1


if __name__ == "__main__":
    sys.exit(main())
