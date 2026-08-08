#!/opt/homebrew/bin/python3.13
"""Emit out/deeplinks.json: record_id -> {url, label, mimeType} pointing at the
human-viewable document for each observation, scavenged from the full crawler
record payloads (the candidate-index CSV only carries the fetch-endpoint URL,
which is a search/API page — useless to click). See pipeline/AGENTS.md.
"""
import json, gzip, glob, os

ROOT = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.dirname(ROOT)
CRAWL = os.path.join(REPO, "tmp/energy-hackathon/crawler")
OUT = os.path.join(ROOT, "out")

ROOTS = [os.path.join(CRAWL, "content/records"),
         os.path.join(CRAWL, "fetch-20260808/data/records")]

def read(ds):
    for root in ROOTS:
        for fn in glob.glob(os.path.join(root, ds, "**/*.jsonl.gz"), recursive=True):
            with gzip.open(fn, "rt") as f:
                for line in f:
                    yield json.loads(line)

links = {}

def put(rid, url, label, mime=None):
    if url and rid not in links:
        links[rid] = {"url": url, "label": label, "mimeType": mime}

for rec in read("tceq/permit_search"):
    p = rec["payload"]
    rn = p.get("re_reg_number")
    if rn:
        put(rec["record_id"],
            f"https://www15.tceq.texas.gov/crpub/index.cfm?fuseaction=regent.validateRE&re_ref_num_txt={rn}",
            f"TCEQ central registry · {p.get('id_number') or rn}")

for rec in read("counties/agenda_item"):
    p = rec["payload"]
    put(rec["record_id"], p.get("agenda_file_url"),
        f"{p.get('body_name') or 'Agenda'} · {(p.get('meeting_date') or '')[:10]}",
        "application/pdf")

for rec in read("municipal/permits_commercial"):
    p = rec["payload"]
    put(rec["record_id"], p.get("link"),
        f"Austin permit {p.get('permit_number') or ''}".strip())

for ds in ("puct/interconnection_agreement", "puct/daily_filing"):
    for rec in read(ds):
        f = rec["payload"].get("filing") or rec["payload"]
        url = f.get("documents_url")
        cn, it = f.get("control_number"), f.get("item_number")
        if not url and cn:
            url = f"https://interchange.puc.texas.gov/search/documents/?controlNumber={cn}" + \
                  (f"&itemNumber={it}" if it else "")
        put(rec["record_id"], url, f"PUCT Interchange · {cn}-{it}" if cn else "PUCT Interchange")

for rec in read("eia.860m/generators_planned"):
    p = rec["payload"]
    pid = p.get("plant_id")
    if pid:
        put(rec["record_id"],
            f"https://www.eia.gov/electricity/data/browser/#/plant/{pid}",
            f"EIA data browser · plant {pid} ({p.get('plant_name') or ''})".rstrip(" ()"))

for ds in ("ercot/gis_large_gen", "ercot/gis_small_gen", "ercot/gis_change",
           "ercot/gis_commissioning"):
    for rec in read(ds):
        put(rec["record_id"],
            "https://www.ercot.com/mp/data-products/data-product-details?id=NP3-233-CD",
            "ERCOT GIS Report — product page")

tmp = os.path.join(OUT, "deeplinks.json.tmp")
with open(tmp, "w") as fh:
    json.dump(links, fh)
os.replace(tmp, os.path.join(OUT, "deeplinks.json"))
print(f"deeplinks.json: {len(links)} records with human-viewable URLs")
