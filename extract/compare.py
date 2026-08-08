#!/usr/bin/env python3
"""Compare v1 and v2 extraction results over the same samples.

Same inputs, same harness, only the prompts changed — so every difference here
is attributable to a fix rather than to run-to-run variance on different data.
Reports the metrics the fixes were meant to move.
"""
import glob
import json
import pathlib
import re
import sys

BASE = pathlib.Path(__file__).resolve().parent

# Which snapshot to diff against. Defaults to the immediately preceding round so
# a re-run reports what the latest fixes changed, not the cumulative history.
BEFORE = sys.argv[1] if len(sys.argv) > 1 else "results.v2"


def load(d, name):
    p = BASE / d / name
    return json.loads(p.read_text()) if p.exists() else None


def metrics(rows):
    """Facts the v2 fixes were supposed to change."""
    m = {
        "records": len(rows),
        "rejected": 0,
        "fat_rejects": 0,        # rejected rows carrying project/stage/etc
        "no_conf": 0,            # ICP rows missing company_type_confidence
        "no_tag_basis": 0,       # speaker rows missing topic_tags_basis
        "phase_set": 0,          # ERCOT rows carrying project.phase
        "dq_flags": 0,           # rows carrying data_quality_flags
        "null_stage": 0,         # stage.value null on a kept row
        "sentinel_dates": 0,     # 0001-01-01 or 2078-12-31 emitted
        "empty_strings": 0,
        "null_location_kept": 0, # kept rows with no county AND no lat/lon
        "strong": 0,
        "hot": 0,
        "amendment_ordinals": 0,
        "world_knowledge": 0,
    }
    for r in rows:
        if r.get("relevant") is False:
            m["rejected"] += 1
            if set(r) - {"relevant", "reject_reason", "provenance"}:
                m["fat_rejects"] += 1
            continue

        if "stage" in r and (r.get("stage") or {}).get("value") is None:
            m["null_stage"] += 1

        for v in (r.get("dates") or {}).values():
            if isinstance(v, str) and (v.startswith("0001-") or v == "2078-12-31"):
                m["sentinel_dates"] += 1

        loc = r.get("location") or {}
        if loc and not loc.get("county") and loc.get("latitude") is None:
            m["null_location_kept"] += 1

        if (r.get("project") or {}).get("amendment_ordinal") is not None:
            m["amendment_ordinals"] += 1

        icp = r.get("icp") or {}
        if icp.get("band") == "strong":
            m["strong"] += 1
        if icp.get("company_type_basis") == "world_knowledge":
            m["world_knowledge"] += 1

        if (r.get("topic") or {}).get("heat") == "hot":
            m["hot"] += 1
        if icp and not icp.get("company_type_confidence"):
            m["no_conf"] += 1
        spk = r.get("speaking") or {}
        if spk and not spk.get("topic_tags_basis"):
            m["no_tag_basis"] += 1
        if (r.get("project") or {}).get("phase"):
            m["phase_set"] += 1
        if r.get("data_quality_flags"):
            m["dq_flags"] += 1

        blob = json.dumps(r)
        m["empty_strings"] += len(re.findall(r':\s*""', blob))
    return m


def main():
    names = sorted(p.name for p in (BASE / "results").glob("*.json"))
    keys = ["records", "rejected", "fat_rejects", "null_stage", "sentinel_dates",
            "empty_strings", "null_location_kept"]
    tot1 = {k: 0 for k in keys}
    tot2 = {k: 0 for k in keys}

    print(f"{'result':<40} {'recs':>9} {'fat rejects':>13} {'null stage':>12} {'sentinels':>10}")
    print("-" * 88)
    for n in names:
        a, b = load(BEFORE, n), load("results", n)
        if a is None or b is None:
            print(f"{n:<40}  (missing on one side)")
            continue
        ma, mb = metrics(a), metrics(b)
        for k in keys:
            tot1[k] += ma[k]
            tot2[k] += mb[k]
        print(
            f"{n:<40} {ma['records']:>4}→{mb['records']:<4} "
            f"{ma['fat_rejects']:>6}→{mb['fat_rejects']:<6} "
            f"{ma['null_stage']:>5}→{mb['null_stage']:<6} "
            f"{ma['sentinel_dates']:>4}→{mb['sentinel_dates']:<5}"
        )

    print("-" * 88)
    print(f"{'TOTAL':<40} {tot1['records']:>4}→{tot2['records']:<4} "
          f"{tot1['fat_rejects']:>6}→{tot2['fat_rejects']:<6} "
          f"{tot1['null_stage']:>5}→{tot2['null_stage']:<6} "
          f"{tot1['sentinel_dates']:>4}→{tot2['sentinel_dates']:<5}")
    print(f"\ncomparing {BEFORE} → results")
    print(f"empty strings emitted:        {tot1['empty_strings']} → {tot2['empty_strings']}")
    print(f"kept rows with no location:   {tot1['null_location_kept']} → {tot2['null_location_kept']}")

    # Track-specific headline numbers.
    for n, label, key in (
        ("08-conferences-speaker.json", "ICP strong records", "strong"),
        ("09-conferences-session.json", "hot sessions", "hot"),
        ("03-puct-docket-filing.json", "amendment ordinals captured", "amendment_ordinals"),
        ("04-puct-interconnection-agreement.json", "amendment ordinals captured", "amendment_ordinals"),
    ):
        a, b = load(BEFORE, n), load("results", n)
        if a and b:
            print(f"{label:<30} ({n[:2]}): {metrics(a)[key]} → {metrics(b)[key]}")

    a, b = load(BEFORE, "08-conferences-speaker.json"), load("results", "08-conferences-speaker.json")
    if a and b:
        print(f"{'world_knowledge basis recorded':<30} (08): "
              f"{metrics(a)['world_knowledge']} → {metrics(b)['world_knowledge']}")


if __name__ == "__main__":
    main()
