#!/usr/bin/env python3
"""Measure canonical-field fill rates per data source.

"What we capture" is not what the prompt *could* emit — it is what actually came
out over real records. This walks the extracted results and reports, per source,
the share of kept records where each canonical field is populated.

Rejected stubs are excluded: they legitimately carry no fields, so counting them
would understate every source with a hard relevance filter.
"""
import glob
import json
import pathlib

BASE = pathlib.Path(__file__).resolve().parent

PROJECT_FIELDS = [
    ("project", "canonical_name"), ("project", "aliases"), ("project", "developer"),
    ("project", "counterparty"), ("project", "amendment_ordinal"),
    ("location", "state"), ("location", "county"), ("location", "city"),
    ("location", "latitude"), ("location", "poi_substation"),
    ("asset", "technology"), ("asset", "capacity_mw"), ("asset", "is_storage"),
    ("asset", "behind_the_meter"), ("asset", "data_center_linked"),
    ("stage", "value"), ("stage", "confidence"), ("stage", "evidence"),
    ("dates", "observed_at"), ("dates", "projected_cod"), ("dates", "milestone_date"),
    ("provenance", "source_url"), ("provenance", "quote"),
    # v3 fields. Old results legitimately score 0 here — the delta these
    # columns show between rounds IS the v3 adoption measurement.
    ("project", "participants"),
    ("identifiers", "cik"), ("identifiers", "parcel_id"),
    ("location", "street_address"),
    ("asset", "declared_value_usd"), ("asset", "forecast"),
    ("stage", "attested_milestones"),
    ("dates", "commercial_operation_year"),
    ("provenance", "source_keys"),
]

PERSON_FIELDS = [
    ("person", "full_name"), ("person", "job_title"), ("person", "company"),
    ("person", "seniority"), ("person", "function"),
    ("icp", "band"), ("icp", "reasons"), ("icp", "company_type"),
    ("speaking", "event_name"), ("speaking", "session_title"),
    ("speaking", "topic_tags"), ("speaking", "starts_at"), ("speaking", "role"),
    ("provenance", "source_url"), ("provenance", "quote"),
]

SESSION_FIELDS = [
    ("session", "title"), ("session", "event_name"), ("session", "starts_at"),
    ("session", "room"), ("session", "speaker_count"),
    ("topic", "tags"), ("topic", "heat"), ("topic", "rationale"),
    ("provenance", "source_url"), ("provenance", "quote"),
]


def populated(v):
    if v is None:
        return False
    if isinstance(v, (list, dict)):
        return len(v) > 0
    if isinstance(v, str):
        return v.strip() != ""
    return True  # numbers and booleans count as present


def main():
    out = {}
    for f in sorted(glob.glob(str(BASE / "results" / "*.json"))):
        name = pathlib.Path(f).stem
        rows = json.loads(pathlib.Path(f).read_text())
        kept = [r for r in rows if r.get("relevant") is not False]
        if not kept:
            continue
        if "icp" in kept[0]:
            fields = PERSON_FIELDS
        elif "topic" in kept[0]:
            fields = SESSION_FIELDS
        else:
            fields = PROJECT_FIELDS

        fill = {}
        for grp, key in fields:
            n = sum(1 for r in kept if populated((r.get(grp) or {}).get(key)))
            fill[f"{grp}.{key}"] = round(100 * n / len(kept))
        out[name] = {"kept": len(kept), "total": len(rows), "fill": fill}

    (BASE / "coverage.json").write_text(json.dumps(out, indent=1))

    for name, d in out.items():
        print(f"\n=== {name}  ({d['kept']} kept of {d['total']})")
        empty = [k for k, v in d["fill"].items() if v == 0]
        partial = {k: v for k, v in d["fill"].items() if 0 < v < 100}
        print(f"  full : {sum(1 for v in d['fill'].values() if v == 100)}/{len(d['fill'])}")
        if partial:
            print(f"  part : {partial}")
        if empty:
            print(f"  ZERO : {empty}")


if __name__ == "__main__":
    main()
