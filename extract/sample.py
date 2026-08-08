#!/usr/bin/env python3
"""Pull diverse sample records out of the crawler corpus for prompt testing.

Samples are spread evenly across each dataset rather than taken from the head,
so a prompt gets tested against the messy middle of a file and not just its
first row. Text-heavy datasets are additionally biased toward rows whose free
text is long enough to actually exercise an extraction prompt.
"""
import gzip
import json
import pathlib
import random
import sys

RECORDS = pathlib.Path(__file__).resolve().parent.parent / "crawler" / "content" / "records"
OUT = pathlib.Path(__file__).resolve().parent / "samples"

# dataset -> (n samples, optional key whose text length we bias toward)
DATASETS = {
    "ercot/gis_large_gen": (6, None),
    "ercot/gis_change": (6, None),
    "puct/docket_filing": (10, "filing_description"),
    "puct/interconnection_agreement": (8, None),
    "tceq/permit_search": (8, None),
    "txcomptroller/ch380_agreements": (8, "summary"),
    "txcomptroller/ch312_abatements": (6, None),
    "eia.860m/generators_planned": (6, None),
    "conferences/speaker": (10, "bio"),
    "conferences/session": (8, "title"),
    "conferences/event": (4, None),
    # Gap-closing sources added 2026-08-08. mora_resources is the only MORA
    # dataset sampled: outlook/capacity/prrm are grid-level context, not
    # per-project signals, and have no ProjectSignal projection.
    "ercot/mora_resources": (8, None),
    "rrc/drilling_permits": (8, None),
    "rrc/pipelines": (8, None),
    "counties/agenda_item": (10, "title"),
    "municipal/permits_commercial": (10, "description"),
    "oempress/press_release": (8, "body"),
    "sec.fts/fts_hits": (10, "file_description"),
}


def load(dataset: str) -> list[dict]:
    rows = []
    for part in sorted((RECORDS / dataset).rglob("*.jsonl.gz")):
        with gzip.open(part, "rt") as fh:
            for line in fh:
                line = line.strip()
                if line:
                    rows.append(json.loads(line))
    return rows


def pick(rows: list[dict], n: int, text_key: str | None) -> list[dict]:
    """Evenly spaced selection, with a text-length bias when asked for.

    The bias is deliberately partial: half the slots go to the longest free-text
    rows (the hard cases a prompt must handle), half stay evenly spaced across
    the whole file (so we still see the ordinary and the empty ones).
    """
    if not rows:
        return []
    if len(rows) <= n:
        return rows

    if text_key:
        ranked = sorted(
            rows, key=lambda r: len(str(r["payload"].get(text_key) or "")), reverse=True
        )
        half = n // 2
        chosen = ranked[:half]
        chosen_ids = {r["record_id"] for r in chosen}
        rest = [r for r in rows if r["record_id"] not in chosen_ids]
        step = max(1, len(rest) // (n - half))
        chosen += rest[::step][: n - half]
        return chosen

    step = max(1, len(rows) // n)
    return rows[::step][:n]


def main() -> int:
    random.seed(7)
    summary = []
    for dataset, (n, text_key) in DATASETS.items():
        rows = load(dataset)
        chosen = pick(rows, n, text_key)
        name = dataset.replace("/", ".") + ".json"
        # Keep provenance: an extraction result is worthless if you cannot get
        # back to the record and the URL it came from.
        payload = [
            {
                "record_id": r["record_id"],
                "source": r["source"],
                "dataset": r["dataset"],
                "source_url": r.get("source_url", ""),
                "observed_at": r.get("observed_at", ""),
                "payload": r["payload"],
            }
            for r in chosen
        ]
        (OUT / name).write_text(json.dumps(payload, indent=1))
        summary.append((dataset, len(rows), len(chosen), name))

    print(f"{'dataset':<38} {'total':>7} {'sampled':>8}  file")
    for dataset, total, got, name in summary:
        print(f"{dataset:<38} {total:>7} {got:>8}  {name}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
