#!/usr/bin/env python3
"""Record one independent model trial into evidence/trials/attemptN/.

Collects: prompt.md, instruction.md, diff.patch vs the baseline workspace,
changed_files.txt, grade.json (tools/grade.py) and result.md; merges a record
into evidence/trials/summary.json.

Usage:
  python tools/record_trial.py --attempt N --trial-dir <work/trials/attemptN>
      --go <go> --model <model-id> --provider <provider> --started-at <ISO>
      [--ended-at <ISO>] [--notes <text>] [--tokens not-measured]
Requires SCHEDD_TEST_DSN or PG* variables pointing at PostgreSQL 16.
"""
import argparse
import difflib
import json
import os
import re
import shutil
import subprocess
import sys
from datetime import datetime, timezone
from pathlib import Path

TASK_ROOT = Path(__file__).resolve().parent.parent
BASE = TASK_ROOT / "environment" / "repo"
GRADE = TASK_ROOT / "tools" / "grade.py"
OUTROOT = TASK_ROOT / "evidence" / "trials"


def file_map(root):
    return {p.relative_to(root).as_posix(): p for p in Path(root).rglob("*")
            if p.is_file() and ".git" not in p.parts and "__pycache__" not in p.parts}


def read_lines(p):
    try:
        return Path(p).read_text(encoding="utf-8", errors="replace").splitlines()
    except OSError:
        return []


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--attempt", type=int, required=True)
    ap.add_argument("--trial-dir", required=True)
    ap.add_argument("--go", default=os.environ.get("GO", "go"))
    ap.add_argument("--model", required=True)
    ap.add_argument("--provider", required=True)
    ap.add_argument("--started-at", required=True)
    ap.add_argument("--ended-at", default="")
    ap.add_argument("--notes", default="")
    ap.add_argument("--tokens", default="not measured (subagent runtime does not expose token counters)")
    ap.add_argument("--tool-calls", default="not measured")
    args = ap.parse_args()
    trial = Path(args.trial_dir).resolve()
    repo = trial / "repo"
    if not (repo / "go.mod").is_file():
        print(f"record_trial: {repo} missing go.mod", file=sys.stderr)
        return 2
    out = OUTROOT / f"attempt{args.attempt}"
    out.mkdir(parents=True, exist_ok=True)
    for name in ("prompt.md", "instruction.md"):
        if (trial / name).exists():
            shutil.copy2(trial / name, out / name)
    started = datetime.fromisoformat(args.started_at.replace("Z", "+00:00"))
    ended = datetime.fromisoformat(args.ended_at.replace("Z", "+00:00")) if args.ended_at else datetime.now(timezone.utc)
    duration = round((ended - started).total_seconds(), 1)

    # diff vs baseline
    base_files, sub_files = file_map(BASE), file_map(repo)
    changed = []
    diff_parts = []
    for rel in sorted(set(base_files) | set(sub_files)):
        old = read_lines(base_files[rel]) if rel in base_files else []
        new = read_lines(sub_files[rel]) if rel in sub_files else []
        if old == new:
            continue
        changed.append(rel)
        diff_parts.extend(difflib.unified_diff(old, new, fromfile="a/" + rel, tofile="b/" + rel, lineterm=""))
    (out / "changed_files.txt").write_text("\n".join(changed) + "\n", encoding="utf-8")
    (out / "diff.patch").write_text("\n".join(diff_parts) + "\n", encoding="utf-8")

    env = dict(os.environ)
    env.setdefault("GOTOOLCHAIN", "local")
    gj = out / "grade.json"
    p = subprocess.run([sys.executable, str(GRADE), "--submission", str(repo), "--go", args.go, "--json", str(gj)],
                       capture_output=True, text=True, encoding="utf-8", errors="replace", env=env, timeout=1200)
    if p.returncode != 0:
        print("record_trial: grade.py failed: " + p.stderr[-600:], file=sys.stderr)
        return 1
    g = json.loads(gj.read_text(encoding="utf-8"))
    g.pop("submission", None)
    gj.write_text(json.dumps(g, indent=2, sort_keys=True) + "\n", encoding="utf-8")
    sc = g["scores"]
    lines = [
        f"# Model trial attempt {args.attempt}",
        "",
        f"- model: {args.model}",
        f"- provider: {args.provider}",
        f"- started_at_utc: {args.started_at}",
        f"- ended_at_utc: {ended.astimezone(timezone.utc).isoformat()}",
        f"- duration_seconds: {duration}",
        f"- tokens: {args.tokens}",
        f"- tool_calls: {args.tool_calls}",
        f"- changed_files: {len(changed)} ({', '.join(changed) or '-'})",
        f"- grade total: {g['total']} blocked={g['blocked']} blocking={','.join(g['blocking']) or '-'}",
        "- dimensions: " + " ".join(f"{k}={sc[k]['points']}/{sc[k]['max']} ({sc[k]['ratio']})"
                                    for k in ("code_quality", "test_quality", "change_scope", "code_style")),
        f"- tests: baseline={g['details']['baseline_passed']}/{g['details']['baseline_total']} "
        f"faults={g['details']['fault_passed']}/{g['details']['fault_total']} "
        f"hidden={g['details']['hidden_passed']}/{g['details']['hidden_total']} "
        f"new={g['details']['new_tests_passed']}/{len(g['details']['candidate_new_tests'])} "
        f"new_on_baseline_fail={g['details']['new_tests_fail_on_baseline']}",
        f"- notes: {args.notes}",
        "",
    ]
    (out / "result.md").write_text("\n".join(lines) + "\n", encoding="utf-8")

    summary_path = OUTROOT / "summary.json"
    summary = {"model_note": "only authorized subagent model route in this environment (deepseek-v4.1-flash-eco-1214 via opendesign2github); same model as the delivery agent",
               "date": "2026-12-28", "attempts": []}
    if summary_path.exists():
        try:
            summary = json.loads(summary_path.read_text(encoding="utf-8"))
        except ValueError:
            pass
    rec = {
        "attempt": args.attempt,
        "model": args.model,
        "provider": args.provider,
        "date": started.astimezone(timezone.utc).strftime("%Y-%m-%d"),
        "started_at_utc": args.started_at,
        "ended_at_utc": ended.astimezone(timezone.utc).isoformat(),
        "duration_seconds": duration,
        "tokens": args.tokens,
        "tool_calls": args.tool_calls,
        "prompt_file": f"evidence/trials/attempt{args.attempt}/prompt.md",
        "instruction_file": f"evidence/trials/attempt{args.attempt}/instruction.md",
        "diff_file": f"evidence/trials/attempt{args.attempt}/diff.patch",
        "grade_file": f"evidence/trials/attempt{args.attempt}/grade.json",
        "result_file": f"evidence/trials/attempt{args.attempt}/result.md",
        "changed_files": changed,
        "grade_total": g["total"],
        "grade_blocked": g["blocked"],
        "grade_blocking": g["blocking"],
        "scores": sc,
        "notes": args.notes,
    }
    attempts = [a for a in summary.get("attempts", []) if a.get("attempt") != args.attempt]
    attempts.append(rec)
    attempts.sort(key=lambda a: a["attempt"])
    summary["attempts"] = attempts
    summary_path.write_text(json.dumps(summary, indent=2, sort_keys=True) + "\n", encoding="utf-8")
    print("\n".join(lines))
    print(f"recorded attempt {args.attempt}: total={g['total']} blocked={g['blocked']} changed={len(changed)} duration={duration}s")
    return 0


if __name__ == "__main__":
    sys.exit(main())
