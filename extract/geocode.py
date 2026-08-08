#!/usr/bin/env python3
"""Give every located record a coordinate, so name-only joins become proximity joins.

The gap: only 2 of 7 sources publish lat/lon (TCEQ, EIA 860M). The other five
carry a county, so a project seen in ERCOT and the same project seen in a
Comptroller agreement can currently only be matched by name — the fuzzy path.

Rather than pull an external gazetteer, this derives county centroids from the
corpus itself: TCEQ and EIA together supply ~2,769 points across 217 of Texas's
254 counties. Self-contained, and consistent by construction with the sources
we actually join against.

Centroids use the median, not the mean: a single facility mis-geocoded to the
wrong side of the state would drag a mean centroid badly, and several such rows
demonstrably exist (one EIA row names a county ~200 miles from its own
coordinates).

The enrichment NEVER overwrites a source coordinate and always records its own
precision, so downstream can tell a real point from a county centroid. A
centroid is useful for "are these two signals plausibly the same project"; it is
useless for "where exactly is this", and conflating them would be worse than
having no coordinate at all.
"""
import glob
import gzip
import json
import math
import pathlib
import statistics
import sys

BASE = pathlib.Path(__file__).resolve().parent
RECORDS = pathlib.Path(__file__).resolve().parent.parent / "crawler" / "content" / "records"
GAZ = BASE / "tx_county_centroids.json"

# Sources that publish real coordinates alongside a county name.
GEO_SOURCES = ["tceq/permit_search", "eia.860m/generators_planned"]
TX_BBOX = dict(lat=(25.0, 37.0), lon=(-107.0, -93.0))


def collect_points() -> dict[str, list[tuple[float, float]]]:
    """Every (lat, lon) the corpus publishes, grouped by county name."""
    pts: dict[str, list[tuple[float, float]]] = {}
    for ds in GEO_SOURCES:
        for f in glob.glob(str(RECORDS / ds / "**" / "*.jsonl.gz"), recursive=True):
            with gzip.open(f, "rt") as fh:
                for line in fh:
                    p = json.loads(line)["payload"]
                    c, la, lo = p.get("county"), p.get("latitude"), p.get("longitude")
                    if not (c and isinstance(la, (int, float)) and isinstance(lo, (int, float))):
                        continue
                    if not (TX_BBOX["lat"][0] < la < TX_BBOX["lat"][1]):
                        continue
                    if not (TX_BBOX["lon"][0] < lo < TX_BBOX["lon"][1]):
                        continue
                    pts.setdefault(str(c).strip().title(), []).append((la, lo))
    return pts


def centroid(vals: list[tuple[float, float]]) -> dict:
    lats = [v[0] for v in vals]
    lons = [v[1] for v in vals]
    # Spread tells you how much to trust the centroid. A county whose points are
    # scattered over degrees is either large or contaminated by a bad row.
    spread = max(
        statistics.pstdev(lats) if len(lats) > 1 else 0.0,
        statistics.pstdev(lons) if len(lons) > 1 else 0.0,
    )
    return {
        "lat": round(statistics.median(lats), 5),
        "lon": round(statistics.median(lons), 5),
        "n": len(vals),
        "spread_deg": round(spread, 4),
        # A single point is a location, not a centroid; a wide spread means the
        # inputs disagree. Either way, do not present it as authoritative.
        "reliable": len(vals) >= 3 and spread < 0.5,
    }


def clusters(vals: list[tuple[float, float]], split_km: float = 150.0) -> list[list]:
    """Greedy single-link grouping of points more than split_km apart.

    Used to detect a *contested county*: one whose own published coordinates fall
    into two or more far-apart groups. That is a stronger and fairer signal than
    "this record disagrees with the median", because when the wrong points
    outnumber the right ones the median is itself wrong — which is exactly what
    happens in Franklin County, where four rows sharing one bad coordinate
    outvote the single correct one.
    """
    groups: list[list] = []
    for p in vals:
        for g in groups:
            if haversine_km(p, g[0]) <= split_km:
                g.append(p)
                break
        else:
            groups.append([p])
    return sorted(groups, key=len, reverse=True)


def build_gazetteer(pts: dict) -> dict:
    gaz = {}
    for county, vals in pts.items():
        c = centroid(vals)
        cl = clusters(vals)
        c["clusters"] = len(cl)
        if len(cl) > 1:
            # Contested: the source data disagrees with itself about where this
            # county is. Trust nothing derived from it without review.
            c["reliable"] = False
            c["contested"] = [
                {"n": len(g), "lat": round(statistics.median([x[0] for x in g]), 5),
                 "lon": round(statistics.median([x[1] for x in g]), 5)}
                for g in cl
            ]
        gaz[county] = c
    return gaz


def haversine_km(a, b) -> float:
    r = 6371.0
    p1, p2 = math.radians(a[0]), math.radians(b[0])
    dp = p2 - p1
    dl = math.radians(b[1] - a[1])
    h = math.sin(dp / 2) ** 2 + math.cos(p1) * math.cos(p2) * math.sin(dl / 2) ** 2
    return 2 * r * math.asin(math.sqrt(h))


def enrich(rows: list[dict], gaz: dict, pts: dict) -> tuple[int, int, list[str]]:
    """Fill missing coordinates from the county centroid. Returns counts + flags."""
    filled = kept = 0
    flags = []
    for r in rows:
        if r.get("relevant") is False:
            continue
        loc = r.get("location")
        if not isinstance(loc, dict):
            continue
        county = (loc.get("county") or "").strip().title()

        # Idempotence: drop anything a previous run derived before re-deriving,
        # so counts mean the same thing on every run.
        if loc.get("geo_precision") == "county_centroid":
            for k in ("latitude", "longitude", "geo_precision", "geo_basis", "geo_reliable"):
                loc.pop(k, None)
            loc["latitude"] = loc["longitude"] = None
        r["data_quality_flags"] = [
            f for f in r.get("data_quality_flags", []) if "km from the record" not in f
            and "coordinates disagree" not in f
        ] or r.get("data_quality_flags", [])

        g_all = gaz.get(county)
        if g_all and g_all.get("contested"):
            groups = g_all["contested"]
            msg = (
                f"county '{county}' has self-contradictory coordinates in the source "
                f"data: {len(groups)} clusters >150 km apart "
                f"({', '.join(str(x['n']) + ' pts' for x in groups)}). "
                f"Any centroid for it is unsafe."
            )
            r.setdefault("data_quality_flags", []).append(msg)
            flags.append(f"{r['provenance']['dataset']}: {msg}")

        if loc.get("latitude") is not None:
            kept += 1
            loc.setdefault("geo_precision", "point")
            # Cross-check the source's coordinate against its own county claim —
            # LEAVE-ONE-OUT. The gazetteer is derived from these same records, so
            # comparing a record against a centroid that includes it is circular:
            # a bad point becomes the ground truth that conceals it. Rebuild the
            # centroid from every OTHER point in that county first.
            here = (round(loc["latitude"], 5), round(loc["longitude"], 5))
            others = [
                p for p in pts.get(county, [])
                if (round(p[0], 5), round(p[1], 5)) != here
            ]
            if len(others) >= 2:
                g = centroid(others)
                d = haversine_km(here, (g["lat"], g["lon"]))
                if d > 150:
                    msg = (
                        f"county '{county}' is {d:.0f} km from the record's own "
                        f"coordinates (centroid of {g['n']} other points in that "
                        f"county); one of the two is wrong at the source"
                    )
                    r.setdefault("data_quality_flags", []).append(msg)
                    flags.append(f"{r['provenance']['dataset']}: {msg}")
            continue

        g = gaz.get(county)
        if not g:
            continue
        loc["latitude"] = g["lat"]
        loc["longitude"] = g["lon"]
        loc["geo_precision"] = "county_centroid"
        loc["geo_basis"] = (
            f"median of {g['n']} corpus points in {county} County"
            f"{'' if g['reliable'] else ' (LOW CONFIDENCE: few or scattered points)'}"
        )
        loc["geo_reliable"] = g["reliable"]
        filled += 1
    return filled, kept, flags


def main() -> int:
    pts = collect_points()
    gaz = build_gazetteer(pts)
    GAZ.write_text(json.dumps(gaz, indent=1, sort_keys=True))
    reliable = sum(1 for v in gaz.values() if v["reliable"])
    print(f"gazetteer: {len(gaz)} Texas counties from "
          f"{sum(v['n'] for v in gaz.values())} corpus points -> {GAZ.name}")
    print(f"           {reliable} reliable (>=3 points, spread <0.5 deg), "
          f"{len(gaz) - reliable} low-confidence")

    total_filled = total_kept = 0
    all_flags = []
    print(f"\n{'result file':<44} {'source pts':>10} {'centroids':>10}")
    print("-" * 68)
    for f in sorted(glob.glob(str(BASE / "results" / "*.json"))):
        p = pathlib.Path(f)
        rows = json.loads(p.read_text())
        filled, kept, flags = enrich(rows, gaz, pts)
        if filled or kept:
            p.write_text(json.dumps(rows, indent=1))
            print(f"{p.name:<44} {kept:>10} {filled:>10}")
        total_filled += filled
        total_kept += kept
        all_flags += flags

    print("-" * 68)
    print(f"{'TOTAL':<44} {total_kept:>10} {total_filled:>10}")
    if all_flags:
        print(f"\n{len(all_flags)} geo/county contradictions flagged:")
        for x in all_flags:
            print(f"  ! {x}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
