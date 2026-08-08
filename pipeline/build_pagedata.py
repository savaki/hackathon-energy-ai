#!/opt/homebrew/bin/python3.13
"""C1/C2 data emit: pipeline/out/{projects,opportunities}.json ->
web/public/page-data.json (+ origination-data.json). See pipeline/AGENTS.md.

Keeps the 17 hand-curated projects verbatim (they have the best stories) and
adds graph projects around them, deduping by name-token match.
"""
import json, os, re, time, collections, datetime

ROOT = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.dirname(ROOT)
OUT = os.path.join(ROOT, "out")

SOURCE_DEFS = {
    "ercot":        ("ERCOT", "ERCOT", "#5289a0", "https://www.ercot.com"),
    "puct":         ("PUCT", "PUCT", "#a87a58", "https://interchange.puc.texas.gov"),
    "tceq":         ("TCEQ", "TCEQ", "#4a9c6e", "https://www.tceq.texas.gov"),
    "ferc":         ("FERC", "FERC", "#7c6b9a", "https://www.ferc.gov"),
    "counties":     ("COUNTY", "COUNTY", "#c4916a", None),
    "municipal":    ("MUNI", "MUNI", "#b0793d", None),
    "eia.860m":     ("EIA", "EIA 860M", "#47789f", "https://www.eia.gov/electricity/data/eia860m/"),
    "txcomptroller":("TXCPA", "COMPTROLLER", "#9c6e4a", "https://comptroller.texas.gov"),
    "oempress":     ("PRESS", "PRESS", "#c45a4a", None),
    "rrc":          ("RRC", "RRC", "#8a8a5a", "https://www.rrc.texas.gov"),
}

EVENT_TITLES = {  # dataset -> event title template
    "ercot/gis_large_gen": "ERCOT GIS entry — {status}",
    "ercot/gis_small_gen": "ERCOT GIS (small gen) entry",
    "ercot/gis_change": "ERCOT GIS change — {status}",
    "ercot/gis_commissioning": "Approved for commercial operation by ERCOT",
    "ercot/mora_resources": "ERCOT MORA — {status}",
    "puct/interconnection_agreement": "Interconnection agreement filed at PUCT",
    "puct/daily_filing": "PUCT filing ({status})",
    "eia.860m/generators_planned": "EIA 860M — {status}",
    "tceq/permit_search": "TCEQ air permit — new application",
    "txcomptroller/ch312_abatements": "Ch.312 tax abatement ({status})",
    "txcomptroller/ch380_agreements": "Ch.380 economic development agreement",
    "txcomptroller/jeti_agreements": "JETI agreement",
    "counties/agenda_item": "County commissioners' court agenda item",
    "municipal/permits_commercial": "Municipal commercial permit ({status})",
    "oempress/press_release": "OEM/EPC press release",
    "ferc/form556_facility": "FERC Form 556 QF self-certification",
    "rrc/drilling_permits": "RRC drilling permit approved",
}

XLSX = "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"

def build_reference(o, rid, deeplinks):
    """Prefer a scavenged human-viewable document URL; otherwise be honest about
    what the fallback link is (a report spreadsheet, a CSV, an article)."""
    dl = deeplinks.get(rid)
    if dl:
        return {"label": dl["label"], "url": dl["url"], "documentId": rid[:16],
                "mimeType": dl.get("mimeType"), "publishedAt": None}
    ds, url = o["dataset"], o["source_url"] or "#"
    edition = f" ({o['edition']})" if o.get("edition") else ""
    if ds.startswith("ercot/gis"):
        return {"label": f"ERCOT GIS report{edition} — spreadsheet", "url": url,
                "documentId": rid[:16], "mimeType": XLSX, "publishedAt": None}
    if ds == "ercot/mora_resources":
        return {"label": f"ERCOT MORA report{edition} — spreadsheet", "url": url,
                "documentId": rid[:16], "mimeType": XLSX, "publishedAt": None}
    if ds == "eia.860m/generators_planned":
        return {"label": f"EIA 860M{edition} — spreadsheet", "url": url,
                "documentId": rid[:16], "mimeType": XLSX, "publishedAt": None}
    if ds.startswith("txcomptroller/"):
        return {"label": "Comptroller open-data extract (CSV)", "url": url,
                "documentId": rid[:16], "mimeType": "text/csv", "publishedAt": None}
    if ds == "oempress/press_release":
        return {"label": "Press release", "url": url,
                "documentId": rid[:16], "mimeType": None, "publishedAt": None}
    src = ds.split("/")[0].upper()
    return {"label": f"{src} record", "url": url, "documentId": rid[:16],
            "mimeType": None, "publishedAt": None}

def name_tokens(s):
    s = re.sub(r"[^a-z0-9 ]", " ", (s or "").lower())
    stop = {"llc", "inc", "solar", "wind", "storage", "bess", "energy", "power", "the"}
    return frozenset(w for w in s.split() if w not in stop and len(w) > 2)

def main():
    now = datetime.datetime.now(datetime.timezone.utc)
    gen = now.strftime("%Y-%m-%dT%H:%M:%SZ")
    fresh_cut = (now - datetime.timedelta(days=14)).strftime("%Y-%m-%d")

    # Vocab + the 17 hand-curated projects come from a frozen snapshot, NOT the
    # live page-data.json — reading our own output would re-ingest stale copies.
    cur = json.load(open(os.path.join(ROOT, "curated-page-data.json")))["data"]["radarPage"]
    curated = cur["projects"]
    curated_tokens = [name_tokens(p["name"]) for p in curated]

    graph = json.load(open(os.path.join(OUT, "projects.json")))
    obs = {o["record_id"]: o for o in (json.loads(l) for l in open(os.path.join(OUT, "observations.jsonl")))}
    try:
        deeplinks = json.load(open(os.path.join(OUT, "deeplinks.json")))
    except FileNotFoundError:
        deeplinks = {}

    stages = cur["stages"]
    types = cur["projectTypes"] + [{"id": "other", "label": "Other / TBD"}]
    src_by_id = {s[0]: {"id": s[0], "label": s[1], "color": s[2], "homepageUrl": s[3]}
                 for s in SOURCE_DEFS.values()}
    # keep any legacy source ids the curated events use
    for s in cur["sources"]:
        src_by_id.setdefault(s["id"], s)
    sources = list(src_by_id.values())

    def source_for(o):
        return src_by_id.get(SOURCE_DEFS.get(o["source"], ("FERC",))[0], src_by_id["FERC"])

    projects_out = list(curated)
    for p in graph:
        if p["state"] not in ("TX", "") or p["lat"] is None:
            continue
        toks = name_tokens(p["name"])
        if toks and any(toks == ct or (len(toks & ct) >= 2) for ct in curated_tokens):
            continue  # curated version wins
        events = []
        latest = None
        for rid in p["members"]:
            o = obs.get(rid)
            if o is None: continue
            def clean_date(d):
                d = (d or "")[:10]
                if not d or d.startswith("0001"): return None
                if len(d) == 7: return d + "-01"   # YYYY-MM -> first of month
                if len(d) == 4: return d + "-01-01"
                return d
            occurred = clean_date(o["activity_date"]) or clean_date(o["observed_at"]) or "2026-08-08"
            latest = max(latest or occurred, occurred)
            title = EVENT_TITLES.get(o["dataset"], o["dataset"]).format(status=(o["status"] or "update").strip())
            summary_bits = []
            if o["company"]: summary_bits.append(o["company"])
            if o["capacity_mw"]: summary_bits.append(f"{o['capacity_mw']:g} MW")
            if o["technology"]: summary_bits.append(o["technology"])
            if o["county"]: summary_bits.append(o["county"].title() + " County")
            events.append({
                "id": rid[:12], "occurredOn": occurred, "title": title[:140],
                "summary": " · ".join(summary_bits) or (o["status"] or "")[:140],
                "confidence": o["stage_confidence"],
                "source": source_for(o),
                "reference": build_reference(o, rid, deeplinks),
            })
        events.sort(key=lambda e: e["occurredOn"])
        st = next((s for s in stages if s["id"] == p["stage"]), stages[2])
        ty = next((t for t in types if t["id"] == p["project_type"]), types[-1])
        projects_out.append({
            "id": p["id"], "name": p["name"].title() if p["name"].isupper() else p["name"],
            "aliases": (p["aliases"] + p["company_names"])[:8],
            "capacityMW": round(p["capacity_mw"], 1),
            "stageConfidence": min(p["stage_confidence"], 0.95),
            "latestActivityAt": (latest or "2026-08-08") + "T00:00:00Z",
            "isNew": bool(latest and latest >= fresh_cut),
            "projectType": ty, "stage": st,
            "location": {"county": (p["county"] or "tx").title(), "state": "TX",
                         "postalCode": "00000",
                         "coordinate": {"longitude": p["lng"], "latitude": p["lat"]}},
            "events": events,
        })

    # summary + buckets
    def bucket(stage):
        ps = [p for p in projects_out if p["stage"]["id"] == stage["id"]]
        return {"stage": stage, "projectCount": len(ps),
                "newProjectCount": sum(1 for p in ps if p["isNew"]),
                "totalCapacityMW": round(sum(p["capacityMW"] for p in ps), 1),
                "averageConfidence": round(sum(p["stageConfidence"] for p in ps) / len(ps), 2) if ps else None}
    pre_feed = {"concept", "fel-1", "fel-2"}
    radar = {
        "schemaVersion": "1.0", "generatedAt": gen, "freshnessWindowDays": 14,
        "page": {**cur["page"], "subtitle": "PROJECT INTELLIGENCE · LIVE GRAPH"},
        "map": cur["map"], "stages": stages, "sources": sources,
        "projectTypes": types, "lenses": cur["lenses"],
        "summary": {"projectCount": len(projects_out),
                    "totalCapacityMW": round(sum(p["capacityMW"] for p in projects_out), 1),
                    "preFeedCount": sum(1 for p in projects_out if p["stage"]["id"] in pre_feed),
                    "newProjectCount": sum(1 for p in projects_out if p["isNew"]),
                    "lastSuccessfulSyncAt": gen},
        "stageBuckets": [bucket(s) for s in stages],
        "projects": projects_out,
    }
    tmp = os.path.join(REPO, "web/public/page-data.json.tmp")
    with open(tmp, "w") as f:
        json.dump({"data": {"radarPage": radar}}, f, ensure_ascii=False)
    os.replace(tmp, os.path.join(REPO, "web/public/page-data.json"))
    print(f"page-data.json: {len(projects_out)} projects, "
          f"{sum(len(p['events']) for p in projects_out)} events, "
          f"{sum(p['capacityMW'] for p in projects_out)/1000:.1f} GW")

    # ---- origination-data.json
    opps = json.load(open(os.path.join(OUT, "opportunities.json")))
    try:
        reasons = json.load(open(os.path.join(OUT, "reasons.json")))
    except FileNotFoundError:
        reasons = {}
    for o in opps:
        o["reason"] = o.get("reason") or reasons.get(f"{o['speaker_id']}|{o['project_id']}")
    events_meta = {e["slug"]: e for e in json.load(open(os.path.join(OUT, "events.json")))}
    speakers = {s["id"]: s for s in json.load(open(os.path.join(OUT, "speakers.json")))}
    prj_by_id = {p["id"]: p for p in graph}
    STAGE_RANK = {"concept": 0, "fel-1": 1, "fel-2": 2, "feed": 3, "ia-signed": 4,
                  "fid": 5, "construction": 6, "cod": 7}
    for o in opps:
        early = 7 - STAGE_RANK.get(o["stage"], 3)          # earlier = better conversation
        mw = min((o["capacity_mw"] or 0) / 100, 3)
        title_hit = bool(re.search(r"vp|president|director|head|chief|principal|svp|evp",
                                   (o["title"] or "").lower()))
        o["score"] = round(min(40 + early * 7 + mw * 5 + (12 if title_hit else 0), 99))
    opps.sort(key=lambda o: -o["score"])
    per_speaker = collections.Counter()
    capped = []
    for o in opps:
        per_speaker[o["speaker_id"]] += 1
        if per_speaker[o["speaker_id"]] <= 3:
            capped.append(o)
    opps = capped
    grouped = collections.defaultdict(list)
    for o in opps:
        grouped[o["event_slug"]].append(o)
    out = {"generatedAt": gen,
           "census": json.load(open(os.path.join(OUT, "census.json"))),
           "events": [{"slug": slug, "name": (events_meta.get(slug) or {}).get("name") or slug,
                       "starts_at": (events_meta.get(slug) or {}).get("starts_at"),
                       "opportunities": rows}
                      for slug, rows in sorted(grouped.items(),
                                               key=lambda kv: -max(o["score"] for o in kv[1]))]}
    tmp = os.path.join(REPO, "web/public/origination-data.json.tmp")
    with open(tmp, "w") as f:
        json.dump(out, f, ensure_ascii=False)
    os.replace(tmp, os.path.join(REPO, "web/public/origination-data.json"))
    print(f"origination-data.json: {len(opps)} opportunities across {len(grouped)} events")

if __name__ == "__main__":
    main()
