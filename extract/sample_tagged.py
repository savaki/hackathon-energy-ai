#!/usr/bin/env python3
"""Draw the crawler-tagged positives out of precision-first sources.

The unbiased sampler (sample.py) answers "what does this source look like" —
and for ground-level sources the honest answer is 0-of-10 relevant, because
real positives run well under 3% of rows. That result validates the reject
rules but exercises nothing else. This sampler draws the complement: rows the
crawler's own keyword tagger flagged, spread across tag families, deduplicated
on near-identical free text. The tagged pool is still noisy on purpose (a
coffee-bar chiller tags `chiller_plant`), so extraction precision is genuinely
tested rather than handed a curated set.

Output files carry a `.tagged.json` suffix so they sit beside the unbiased
sample for the same dataset and validate.py can pair both against one result.
"""
import gzip
import json
import pathlib
from collections import defaultdict

RECORDS = pathlib.Path(__file__).resolve().parent.parent / "crawler" / "content" / "records"
OUT = pathlib.Path(__file__).resolve().parent / "samples"

# dataset -> (tag block field, quota per tag family, total cap, dedupe text field)
TARGETS = {
    "municipal/permits_commercial": ("energy", 2, 10, "description"),
    "counties/agenda_item": ("energy_signals", 2, 10, "title"),
}

# Families worth over-sampling, in priority order; the generator flood comes last.
PRIORITY = [
    "data_center", "substation", "battery_storage", "large_electrical_service",
    "switchgear", "high_power", "transformer", "chiller_plant", "generator",
    "tax_incentive", "grid_infrastructure", "interconnection",
    "generation_storage", "megawatt", "water_agreement", "road_use",
]


def load(dataset: str) -> list[dict]:
    rows = []
    for part in sorted((RECORDS / dataset).rglob("*.jsonl.gz")):
        with gzip.open(part, "rt") as fh:
            for line in fh:
                line = line.strip()
                if line:
                    rows.append(json.loads(line))
    return rows


def tags_of(payload: dict, field: str) -> list[str]:
    # The two sources shape their tag blocks differently: municipal emits
    # {"tags": [...], "matched": [...]}, counties {"signals": [...]} where a
    # signal may be a bare string or an object. Accept both.
    block = payload.get(field) or {}
    out = []
    for s in (block.get("signals") or []) + (block.get("tags") or []):
        if isinstance(s, dict):
            out.append(s.get("tag") or s.get("family") or "")
        else:
            out.append(str(s))
    return [t for t in out if t]


def main():
    for dataset, (field, per_family, cap, text_key) in TARGETS.items():
        rows = load(dataset)
        by_family: dict[str, list[dict]] = defaultdict(list)
        for r in rows:
            for t in tags_of(r.get("payload") or {}, field):
                by_family[t].append(r)

        picked, seen_text, seen_ids = [], set(), set()
        for fam in PRIORITY:
            n = 0
            for r in by_family.get(fam, []):
                if len(picked) >= cap or n >= per_family:
                    break
                text = ((r.get("payload") or {}).get(text_key) or "")[:80].lower()
                rid = r.get("record_id")
                if text in seen_text or rid in seen_ids:
                    continue
                picked.append(r)
                seen_text.add(text)
                seen_ids.add(rid)
                n += 1

        name = dataset.replace("/", ".") + ".tagged.json"
        (OUT / name).write_text(json.dumps(picked, indent=1))
        total_tagged = len({r.get("record_id") for rs in by_family.values() for r in rs})
        print(f"{dataset}: {total_tagged} tagged rows -> {len(picked)} sampled -> {name}")


if __name__ == "__main__":
    main()
