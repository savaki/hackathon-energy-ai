#!/opt/homebrew/bin/python3.13
"""Provenance emit: measures what the graph was built from ->
web/public/data/corpus.json. See pipeline/AGENTS.md.

Every number here is counted, never asserted: raw volume is measured off the
crawler input tree, record and entity counts off pipeline/out. The raw block is
omitted when the input tree is not mounted (e.g. a rebuild from out/ alone)
rather than reported as zero.
"""
import datetime
import json
import os

from build_pagedata import SOURCE_DEFS

ROOT = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.dirname(ROOT)
OUT = os.path.join(ROOT, "out")
INPUT = os.path.join(REPO, "tmp/energy-hackathon")

# Only the fetched-data roots count as ingested volume; the crawler's own source
# tree lives alongside them and would inflate the number.
RAW_ROOTS = [
    ("Fetched source documents", "crawler/content/raw"),
    ("Normalized record shards", "crawler/content/records"),
    ("FERC + bulk data records", "crawler/fetch-20260808/data"),
    ("Active-project index", "crawler/fetch-20260808/active-projects"),
    ("LLM extraction results", "extract/results"),
]


def measure(path):
    """Total bytes and file count under path, or None when it is not mounted."""
    if not os.path.isdir(path):
        return None
    total_bytes = files = 0
    for dirpath, _, filenames in os.walk(path):
        for name in filenames:
            try:
                total_bytes += os.path.getsize(os.path.join(dirpath, name))
            except OSError:
                continue
            files += 1
    return {"bytes": total_bytes, "fileCount": files}


def count_lines(path):
    try:
        with open(path) as f:
            return sum(1 for _ in f)
    except FileNotFoundError:
        return 0


def load(name, default=None):
    try:
        with open(os.path.join(OUT, name)) as f:
            return json.load(f)
    except FileNotFoundError:
        return default


def main():
    observations = [json.loads(l) for l in open(os.path.join(OUT, "observations.jsonl"))]
    census = load("census.json", {})

    by_source = {}
    datasets = set()
    activity_dates = []
    for o in observations:
        entry = by_source.setdefault(o["source"], {"recordCount": 0, "datasets": set()})
        entry["recordCount"] += 1
        entry["datasets"].add(o["dataset"])
        datasets.add(o["dataset"])
        day = (o.get("activity_date") or "")[:10]
        if len(day) == 10 and not day.startswith("0001"):
            activity_dates.append(day)

    sources = []
    for source_id, count in sorted(by_source.items(), key=lambda kv: -kv[1]["recordCount"]):
        short, label, color, homepage = SOURCE_DEFS.get(
            source_id, (source_id.upper(), source_id.upper(), "#7a7268", None)
        )
        sources.append({
            "id": short,
            "label": label,
            "color": color,
            "homepageUrl": homepage,
            "recordCount": count["recordCount"],
            "datasetCount": len(count["datasets"]),
        })

    raw_roots = [dict(label=label, **m)
                 for label, rel in RAW_ROOTS
                 if (m := measure(os.path.join(INPUT, rel)))]
    raw = None
    if raw_roots:
        raw = {
            "bytes": sum(r["bytes"] for r in raw_roots),
            "fileCount": sum(r["fileCount"] for r in raw_roots),
            "roots": raw_roots,
        }

    corpus = {
        "generatedAt": datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
        "raw": raw,
        "records": {
            "observationCount": len(observations),
            "sourceCount": len(by_source),
            "datasetCount": len(datasets),
            "earliestActivityOn": min(activity_dates) if activity_dates else None,
            "latestActivityOn": max(activity_dates) if activity_dates else None,
        },
        "graph": {
            "edgeCount": census.get("total", 0),
            "ownershipEdgeCount": count_lines(os.path.join(OUT, "company_edges.jsonl")),
            "crossSourceMerges": census.get("cross_source_merges", 0),
            "projectCount": len(load("projects.json", [])),
            "companyCount": len(load("companies.json", [])),
            "speakerCount": len(load("speakers.json", [])),
            "sessionCount": len(load("sessions.json", [])),
            "eventCount": len(load("events.json", [])),
        },
        "sources": sources,
    }

    os.makedirs(os.path.join(REPO, "web/public/data"), exist_ok=True)
    dest = os.path.join(REPO, "web/public/data/corpus.json")
    tmp = dest + ".tmp"
    with open(tmp, "w") as f:
        json.dump({"data": {"corpus": corpus}}, f, indent=1)
        f.write("\n")
    os.replace(tmp, dest)

    gb = f"{raw['bytes'] / 1e9:.1f} GB from {raw['fileCount']:,} files" if raw else "raw inputs not mounted"
    print(f"wrote {dest}: {gb}, {len(observations):,} records, "
          f"{len(by_source)} sources, {corpus['graph']['edgeCount']:,} edges")


if __name__ == "__main__":
    main()
