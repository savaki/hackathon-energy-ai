#!/usr/bin/env python3
"""Safety gates for the scheduled pipeline. Nothing is published unless the
inputs arrived complete and the rebuilt payloads still look like the live ones.

    guard.py inputs            — the synced crawler tree is complete enough to build
    guard.py payloads <prev>   — rebuilt payloads are sane vs. the currently-live copies

Both exit non-zero on failure so run.sh (set -e) aborts *before* the publish
step, leaving whatever is already in S3 untouched. A stale site is recoverable;
a site overwritten with the output of a half-finished fetch is not.
"""
import glob
import json
import os
import sys

ROOT = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.dirname(ROOT)
OUT = os.path.join(ROOT, "out")
INPUT = os.path.join(REPO, "tmp/energy-hackathon")
WEB = os.path.join(REPO, "web/public")

# A rebuild may legitimately grow without limit, but a sudden collapse means a
# source went dark or a sync truncated — refuse rather than publish the hole.
MIN_RATIO_OF_LIVE = 0.80

failures: list[str] = []


def fail(msg: str) -> None:
    failures.append(msg)
    print(f"  FAIL  {msg}", flush=True)


def ok(msg: str) -> None:
    print(f"  ok    {msg}", flush=True)


def count_lines(path: str) -> int:
    with open(path, errors="replace") as f:
        return sum(1 for _ in f)


def check_inputs() -> None:
    """The crawler snapshot must be present and substantial before we rebuild.

    Floors are set an order of magnitude below observed volume: they catch an
    empty or truncated sync, not normal week-to-week variation.
    """
    print("input tree:", INPUT, flush=True)

    csv = os.path.join(INPUT, "crawler/fetch-20260808/active-projects/candidate-index.csv")
    if not os.path.exists(csv):
        fail(f"candidate index missing: {csv}")
    else:
        rows = count_lines(csv) - 1
        (ok if rows >= 1000 else fail)(f"candidate index rows = {rows} (floor 1000)")

    for label, pattern, floor in [
        ("conference speaker shards", "crawler/content/records/conferences/speaker/**/*.jsonl.gz", 1),
        ("conference session shards", "crawler/content/records/conferences/session/**/*.jsonl.gz", 1),
        ("FERC ownership shards", "crawler/fetch-20260808/data/records/ferc/ownership_edge/**/*.jsonl.gz", 1),
    ]:
        n = len(glob.glob(os.path.join(INPUT, pattern), recursive=True))
        (ok if n >= floor else fail)(f"{label} = {n} file(s) (floor {floor})")

    # LLM-derived artifacts are replayed, never regenerated here. Their absence
    # silently strips entity-resolution merges and every "why this matters"
    # line, so treat a missing one as a failed fetch rather than a soft warning.
    for name in ("reasons.json", "alias_pairs.json"):
        p = os.path.join(OUT, name)
        (ok if os.path.exists(p) and os.path.getsize(p) > 2 else fail)(f"adjudication {name}")
    n = len(glob.glob(os.path.join(OUT, "verdicts*.jsonl")))
    (ok if n >= 1 else fail)(f"merge verdict slices = {n} (floor 1)")


def projects_in(doc) -> int:
    return len(doc["data"]["radarPage"]["projects"])


def opportunities_in(doc) -> int:
    return sum(len(e["opportunities"]) for e in doc["events"])


def meet_rows_in(doc) -> int:
    return sum(len(g["rows"]) for g in doc["data"]["meetPage"]["groups"])


# payload -> (relative path, counter, absolute floor)
PAYLOADS = [
    ("page-data.json", projects_in, 50),
    ("origination-data.json", opportunities_in, 5),
    ("data/meet.json", meet_rows_in, 5),
]


def check_payloads(prev_dir: str) -> None:
    """Every rebuilt payload must parse, clear an absolute floor, and hold at
    least MIN_RATIO_OF_LIVE of the currently-published record count."""
    print(f"comparing rebuilt payloads against live copies in {prev_dir}", flush=True)

    for rel, counter, floor in PAYLOADS:
        path = os.path.join(WEB, rel)
        if not os.path.exists(path):
            fail(f"{rel} was not produced")
            continue
        try:
            with open(path) as f:
                doc = json.load(f)
            n = counter(doc)
        except (json.JSONDecodeError, KeyError, TypeError) as e:
            fail(f"{rel} is malformed: {type(e).__name__} {e}")
            continue

        if n < floor:
            fail(f"{rel} has {n} records, below the floor of {floor}")
            continue

        prev_path = os.path.join(prev_dir, rel)
        if not os.path.exists(prev_path):
            ok(f"{rel}: {n} records (nothing live yet to compare)")
            continue
        try:
            with open(prev_path) as f:
                prev_n = counter(json.load(f))
        except Exception:
            ok(f"{rel}: {n} records (live copy unreadable, skipping comparison)")
            continue

        if prev_n and n < prev_n * MIN_RATIO_OF_LIVE:
            fail(f"{rel} collapsed: {n} records vs {prev_n} live "
                 f"({n / prev_n:.0%}, floor {MIN_RATIO_OF_LIVE:.0%})")
        else:
            delta = f"+{n - prev_n}" if n >= prev_n else str(n - prev_n)
            ok(f"{rel}: {n} records ({delta} vs live)")

    # Anything else the builders drop into data/ still has to be valid JSON.
    for path in sorted(glob.glob(os.path.join(WEB, "data", "*.json"))):
        rel = os.path.relpath(path, WEB)
        if rel in {p[0] for p in PAYLOADS}:
            continue
        try:
            with open(path) as f:
                json.load(f)
            ok(f"{rel}: valid JSON")
        except json.JSONDecodeError as e:
            fail(f"{rel} is malformed: {e}")


def main() -> int:
    mode = sys.argv[1] if len(sys.argv) > 1 else ""
    if mode == "inputs":
        check_inputs()
    elif mode == "payloads":
        check_payloads(sys.argv[2] if len(sys.argv) > 2 else "/nonexistent")
    else:
        print(__doc__)
        return 2

    if failures:
        print(f"\nGUARD FAILED ({len(failures)}): refusing to continue.", flush=True)
        for f in failures:
            print(f"  - {f}", flush=True)
        return 1
    print("guard passed", flush=True)
    return 0


if __name__ == "__main__":
    sys.exit(main())
