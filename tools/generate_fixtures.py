#!/usr/bin/env python3
"""Generate the deterministic synthetic fixtures used by cmd/repro and tests.
The seed is fixed; no real customer data, credentials or personal data is used."""
import json
import random
import sys
from pathlib import Path

SEED = 20261228


def main():
    rng = random.Random(SEED)
    out = {
        "seed": SEED,
        "tenant": "tenant-seed",
        "workflow": "wf-seed",
        "tasks": ["task-" + c for c in rng.sample("abc", 3)],
    }
    target = Path(__file__).resolve().parent.parent / "environment" / "repo" / "testdata" / "seed_workflows.json"
    target.parent.mkdir(parents=True, exist_ok=True)
    target.write_text(json.dumps(out, indent=2) + "\n", encoding="utf-8")
    print(f"wrote {target} seed={SEED} tasks={out['tasks']}")


if __name__ == "__main__":
    sys.exit(main())
