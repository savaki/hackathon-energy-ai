#!/usr/bin/env python3
"""Infer the data-centre lens that no source states.

`data_center_linked` and `behind_the_meter` are the two fields the brief cares
most about ("early-stage gas-to-power and behind-the-meter data-center power")
and they are populated by 0 of 7 sources. No extraction fix reaches them,
because the sources genuinely do not say.

What the corpus *does* contain is two separable populations:

  * data-centre ANCHORS — records that name a data centre outright
    (RagingWire, Compass, Equinix, "NEXUS DATA CENTER HUBBARD", Crusoe), with a
    county and a date;
  * generation PROJECTS — ERCOT queue rows, EIA generators, TCEQ permits.

Co-location in county and time is evidence of linkage. It is not proof, and this
module never pretends otherwise: every inference carries the anchor that produced
it, the distance in months, and a confidence that degrades with both.

Two things this deliberately does NOT do:
  * scan metadata. A naive keyword pass over whole payloads matches the
    `coverage` block, where several datasets carry the literal string
    "excludes_data_centers": false. That returned 38 hits from 38 JETI records —
    a 100% false-positive rate that would have poisoned every downstream number.
  * infer `behind_the_meter`. Co-location says a data centre and a generator are
    in the same county; it says nothing about which side of the meter they sit
    on. Asserting it would be fabrication, so that field stays null.
"""
import glob
import gzip
import json
import pathlib
import re
import sys
from datetime import date

RECORDS = pathlib.Path(__file__).resolve().parent.parent / "crawler" / "content" / "records"
OUT = pathlib.Path(__file__).resolve().parent / "harvested"

# Content fields only. `coverage`, `limits` and `raw` are metadata about the
# regime, not about the project, and they are where the false positives live.
NAME_FIELDS = [
    "project_name", "entity_name", "re_name", "ai_permitted_name", "issue_to_name",
    "plant_name", "interconnecting_entity", "filing_description", "summary", "scope",
]
COUNTY_FIELDS = ["county", "counties", "appraisal_district"]
DATE_FIELDS = ["effective_date", "submission_date", "affiliation_begin_date",
               "observed_at", "report_month", "file_stamp"]

DC = re.compile(
    r"data\s*cent(er|re)|hyperscal|colocation|"
    r"\bcrusoe\b|\bequinix\b|ragingwire|compass datacenter|"
    r"digital realty|switch inc|vantage data|aligned data|"
    r"bitcoin min|crypto min|blockchain min",
    re.I,
)
GEN = re.compile(
    r"solar|wind|battery|storage|bess|power|generat|energy center|"
    r"combined cycle|peaker|turbine|nuclear",
    re.I,
)


def text_of(p: dict) -> str:
    out = []
    for f in NAME_FIELDS:
        v = p.get(f)
        if isinstance(v, str):
            out.append(v)
    return " | ".join(out)


def county_of(p: dict):
    for f in COUNTY_FIELDS:
        v = p.get(f)
        if isinstance(v, list) and v:
            v = v[0]
        if isinstance(v, str) and v.strip():
            return re.sub(r"\s+(CAD|COUNTY)$", "", v.strip(), flags=re.I).title()
    return None


def year_of(p: dict):
    for f in DATE_FIELDS:
        v = p.get(f)
        if isinstance(v, str) and len(v) >= 4 and v[:4].isdigit():
            y = int(v[:4])
            if 1990 <= y <= 2035:
                return y
        if isinstance(v, str) and re.match(r"\d{2}/\d{2}/\d{4}", v):
            return int(v[6:10])
    return None


def load_all():
    anchors, projects = [], []
    for f in glob.glob(str(RECORDS / "**" / "*.jsonl.gz"), recursive=True):
        ds = "/".join(pathlib.Path(f).relative_to(RECORDS).parts[:2])
        for line in gzip.open(f, "rt"):
            r = json.loads(line)
            p = r["payload"]
            txt = text_of(p)
            if not txt:
                continue
            county, yr = county_of(p), year_of(p)
            rec = {
                "record_id": r["record_id"], "dataset": ds, "text": txt[:160],
                "county": county, "year": yr, "source_url": r.get("source_url", ""),
            }
            la, lo = p.get("latitude"), p.get("longitude")
            if isinstance(la, (int, float)) and isinstance(lo, (int, float)):
                rec["lat"], rec["lon"] = la, lo
            if DC.search(txt):
                anchors.append(rec)
            elif GEN.search(txt) and county:
                projects.append(rec)
    return anchors, projects


# Dense metropolitan counties. Co-location here means almost nothing: they
# contain hundreds of unrelated facilities, so "same county" is not evidence.
METRO = {"Dallas", "Harris", "Tarrant", "Bexar", "Travis", "Collin", "Denton"}


def km(a, b):
    import math
    r = 6371.0
    p1, p2 = math.radians(a[0]), math.radians(b[0])
    h = (math.sin((p2 - p1) / 2) ** 2
         + math.cos(p1) * math.cos(p2) * math.sin(math.radians(b[1] - a[1]) / 2) ** 2)
    return 2 * r * math.asin(math.sqrt(h))


def main() -> int:
    OUT.mkdir(exist_ok=True)
    anchors, projects = load_all()
    print(f"{len(anchors)} data-centre anchors (content fields only), "
          f"{len(projects)} generation projects with a county")

    located = [a for a in anchors if a["county"]]
    print(f"{len(located)} anchors carry a county — only these can drive an inference\n")

    by_county: dict[str, list] = {}
    for a in located:
        by_county.setdefault(a["county"], []).append(a)

    inferences = []
    for pr in projects:
        for a in by_county.get(pr["county"], []):
            gap = None
            if pr["year"] and a["year"]:
                gap = abs(pr["year"] - a["year"])
                if gap > 3:
                    continue

            # Real distance beats county membership whenever both sides have a
            # point. A county is a 2,000 km² box; 15 km is an actual neighbour.
            dist = None
            if "lat" in pr and "lat" in a:
                dist = round(km((pr["lat"], pr["lon"]), (a["lat"], a["lon"])), 1)

            # Confidence degrades with distance, with temporal gap, and with our
            # inability to measure either.
            if dist is not None and dist <= 25 and (gap is None or gap <= 2):
                conf = "high"
            elif dist is not None and dist <= 80:
                conf = "medium"
            elif pr["county"] in METRO:
                # Same-county in a dense metro is not evidence worth acting on.
                conf = "very_low"
            elif gap is not None and gap <= 1:
                conf = "medium"
            else:
                conf = "low"
            inferences.append({
                "project_record_id": pr["record_id"], "project": pr["text"],
                "project_dataset": pr["dataset"], "county": pr["county"],
                "anchor": a["text"], "anchor_dataset": a["dataset"],
                "years": [pr["year"], a["year"]], "gap_years": gap,
                "distance_km": dist,
                "data_center_linked": True, "confidence": conf,
                "behind_the_meter": None,
                "basis": (
                    f"Co-located in {pr['county']} County with data-centre signal "
                    f"'{a['text'][:70]}' ({a['dataset']})"
                    + (f", {dist} km apart" if dist is not None else "")
                    + (f", {gap} yr apart" if gap is not None else ", dates unknown")
                    + ". Co-location is evidence of linkage, not proof."
                ),
            })

    # One data centre often holds several permits, so the same project-anchor
    # pair arrives many times. Keep the best-evidenced instance of each pair.
    RANK = {"high": 0, "medium": 1, "low": 2, "very_low": 3}
    best: dict[tuple, dict] = {}
    for i in inferences:
        key = (i["project_record_id"], i["county"], i["anchor"][:40])
        cur = best.get(key)
        if cur is None or RANK[i["confidence"]] < RANK[cur["confidence"]]:
            best[key] = i
    deduped = list(best.values())
    print(f"deduped {len(inferences)} -> {len(deduped)} distinct project/anchor pairs")
    inferences = deduped

    (OUT / "datacenter_inferences.json").write_text(json.dumps(inferences, indent=1))
    (OUT / "datacenter_anchors.json").write_text(json.dumps(anchors, indent=1))

    print(f"{len(inferences)} inferred linkages over "
          f"{len({i['project_record_id'] for i in inferences})} distinct projects")
    byconf = {}
    for i in inferences:
        byconf[i["confidence"]] = byconf.get(i["confidence"], 0) + 1
    print("   by confidence:", dict(sorted(byconf.items(), key=lambda kv: -kv[1])))

    strong = [i for i in inferences if i["confidence"] in ("high", "medium")]
    print(f"\n{len(strong)} actionable (high/medium) linkages:")
    for i in sorted(strong, key=lambda x: (x["distance_km"] is None, x["distance_km"] or 999))[:14]:
        d = f"{i['distance_km']} km" if i["distance_km"] is not None else "county"
        print(f"   [{i['confidence']:<6}] {d:>9}  {i['project'][:44]:<44} <- {i['anchor'][:40]}")

    print("\nAnchors found (the useful half):")
    seen = set()
    for a in located:
        k = (a["text"][:40], a["county"])
        if k in seen:
            continue
        seen.add(k)
        print(f"   [{a['dataset']:<28}] {a['county']:<12} {a['text'][:64]}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
