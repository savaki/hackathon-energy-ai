#!/usr/bin/env python3
"""Assert the offline end-to-end run produced what it promised.

Driven by scripts/e2e.sh, which writes each `crawlctl --json` document into the
workspace and then hands the workspace to this script. Keeping the assertions
here rather than inline in shell means a failure prints the document that failed
instead of a bare non-zero exit.

Usage: e2e_verify.py <workspace-dir>
"""

from __future__ import annotations

import json
import re
import sys
from pathlib import Path

# The record key layout from docs/ARCHITECTURE.md. `aws s3 sync ./data s3://…`
# is the whole migration precisely because this layout is identical locally and
# in S3, so a drift here breaks the deploy story rather than a cosmetic one.
#
# The `{disc}-` group is records.BatchConfig.Discriminator, and it is mandatory
# here on purpose: it keeps two parse jobs sharing one dt= partition from both
# writing part-0000 and silently overwriting each other. Every production writer
# sets it, so a key without one means a source forgot the field — which is
# exactly the regression this check exists to catch.
RECORD_KEY = re.compile(
    r"^records/[a-z0-9_.]+/[a-z0-9_]+/dt=\d{4}-\d{2}-\d{2}/part-[0-9a-f]{12}-\d{4}\.jsonl\.gz$"
)

GREEN, RED, RESET = "\033[32m", "\033[31m", "\033[0m"

failures: list[str] = []


def check(condition: bool, message: str, context: object = None) -> None:
    """Record one assertion, printing the offending document when it fails."""
    if condition:
        print(f"   {GREEN}ok{RESET}   {message}")
        return
    failures.append(message)
    print(f"   {RED}FAIL{RESET} {message}", file=sys.stderr)
    if context is not None:
        print(json.dumps(context, indent=2)[:4000], file=sys.stderr)


def load(workspace: Path, name: str) -> dict:
    path = workspace / name
    try:
        return json.loads(path.read_text())
    except (OSError, json.JSONDecodeError) as err:
        print(f"   {RED}FAIL{RESET} could not read {path}: {err}", file=sys.stderr)
        sys.exit(1)


def main(argv: list[str]) -> int:
    if len(argv) != 2:
        print(__doc__, file=sys.stderr)
        return 2
    ws = Path(argv[1])

    run = load(ws, "run.json")
    print("\n-- the run")
    check(run["failed"] == 0, "no job failed", run.get("failures"))
    # One discover fans out to two fetches; each fetch produces a snapshot
    # parse; the newer snapshot produces one diff against its predecessor.
    check(
        run["dispatched"] == 6,
        "6 jobs ran (1 discover + 2 fetch + 2 snapshot parse + 1 diff)",
        run,
    )
    check(run["records"] > 0, "records were emitted", run)
    check(
        not run["interrupted"] and not run["limit_reached"],
        "the queue drained cleanly rather than stopping early",
        run,
    )

    listing = load(ws, "ls.json")
    print("\n-- records on disk")
    keys = listing["keys"]
    check(listing["total"] > 0, "record parts exist", listing)
    bad = [k for k in keys if not RECORD_KEY.match(k)]
    check(
        not bad,
        "every key matches records/{source}/{dataset}/dt=YYYY-MM-DD/part-{disc}-NNNN.jsonl.gz",
        bad,
    )
    check(
        any("/gis_change/" in k for k in keys),
        "the month-over-month diff dataset was produced",
        keys,
    )
    check(
        any("/gis_large_gen/" in k for k in keys),
        "the large-generator snapshot dataset was produced",
        keys,
    )

    diff = load(ws, "diff.json")
    print("\n-- the two-edition diff")
    check(diff["record_count"] > 0, "the diff holds change records", diff)
    meta = diff.get("meta", {})
    check(meta.get("from_period") == "2026-06", "diffed from the June 2026 edition", meta)
    check(meta.get("period") == "2026-07", "diffed to the July 2026 edition", meta)
    record = (diff.get("records") or [{}])[0]
    missing = [
        field
        for field in ("record_id", "source_url", "artifact_key", "content_hash")
        if not record.get(field)
    ]
    check(
        not missing,
        "every provenance field on a change record is populated",
        {"missing": missing, "record": record},
    )

    print("\n-- a replay is idempotent")
    replay = load(ws, "ls2.json")
    check(
        replay["keys"] == keys,
        "re-running seed and run produced the identical key set",
        {"before": keys, "after": replay["keys"]},
    )

    stats = load(ws, "stats.json")
    print("\n-- final state")
    queue = stats["queue"]
    check(queue["available"], "queue statistics are readable on the local backend", queue)
    check(
        queue["pending"] == 0 and queue["leased"] == 0,
        "the queue is empty after a clean drain",
        queue,
    )
    check(queue["dead"] == 0, "nothing was dead-lettered", queue)
    check(stats["artifacts"] == 2, "both dropped editions were captured under raw/", stats)
    check(
        stats["records_by_source"].get("ercot", 0) == run["records"],
        "stats and the run agree on how many records ercot emitted",
        {"stats": stats["records_by_source"], "run": run["records"]},
    )

    if failures:
        print(f"\n{RED}E2E FAILED{RESET}: {len(failures)} assertion(s)", file=sys.stderr)
        for f in failures:
            print(f"  - {f}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
