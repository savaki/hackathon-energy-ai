#!/opt/homebrew/bin/python3.13
"""Build web/public/data/meet.json from pipeline/out — the /meet page feed.

Shape is the response of web/graphql/meet-query.graphql:
{"data": {"meetPage": {...}}}. See web/src/lib/meet/types.ts.

Every name/company/session/date traces to pipeline/out records. Derived
fields (icpScore, score, whyNow, confidence band) are deterministic
functions of those records, documented inline. Cities are filled only for
events whose venue is unambiguous; otherwise omitted from the label.
"""

import json
import os
import re
from collections import defaultdict
from datetime import date, datetime

HERE = os.path.dirname(os.path.abspath(__file__))
OUT = os.path.join(HERE, "out")
WEB_PUBLIC = os.path.join(HERE, "..", "web", "public")
# Freeze via PIPELINE_TODAY=YYYY-MM-DD for reproducible builds; live runs use today.
TODAY = (
    date.fromisoformat(os.environ["PIPELINE_TODAY"])
    if os.environ.get("PIPELINE_TODAY")
    else date.today()
)

STAGES = {
    "concept": ("Concept", "#d4a057", 2.5),
    "fel-1": ("FEL-1", "#cc9a5f", 2.5),
    "fel-2": ("FEL-2 / pre-FEED", "#c4916a", 2.5),
    "feed": ("FEED", "#a87a58", 2.0),
    "ia-signed": ("IA signed", "#5289a0", 1.5),
    "fid": ("FID", "#47789f", 1.0),
    "construction": ("Construction", "#4a9c6e", 0.5),
    "cod": ("COD", "#35835a", 0.2),
}

# Venues stated only where the event's location is public and unambiguous.
CITIES = {
    "gastech-2025": "Milan",
    "gastech-2026": "Milan",
    "egypes-2026": "Cairo",
    "adipec-2025": "Abu Dhabi",
}

MONTHS = ["JAN", "FEB", "MAR", "APR", "MAY", "JUN", "JUL", "AUG", "SEP", "OCT", "NOV", "DEC"]


def load(name):
    with open(os.path.join(OUT, name)) as f:
        return json.load(f)


def icp_score(title: str, company_key: str, owner_keys: set) -> int:
    """Deterministic 0-100 fit score from title seniority/function + whether
    the company demonstrably owns/develops projects (per FERC/observations)."""
    t = (title or "").lower()
    score = 45
    if re.search(r"\b(chief|cto|ceo|coo|president|evp|svp)\b", t):
        score += 22
    elif re.search(r"\bvp\b|vice president|head of", t):
        score += 20
    elif "director" in t:
        score += 14
    elif re.search(r"\bsenior\b|principal|lead\b", t):
        score += 8
    elif "manager" in t:
        score += 5
    if re.search(r"project|delivery|engineer|construction|development|generation|power|infrastructure|origination", t):
        score += 15
    if re.search(r"marketing|sales|communications|talent|hr\b|advisor|analyst", t):
        score -= 10
    if company_key in owner_keys:
        score += 10
    return max(0, min(100, score))


CO_STOP = {"llc", "inc", "corp", "corporation", "company", "co", "lp", "ltd", "limited", "holdings", "the"}


def _norm_co(s: str) -> str:
    s = re.sub(r"[.,()&/]", " ", (s or "").lower())
    return " ".join(w for w in s.split() if w not in CO_STOP)


def is_noise_row(o) -> bool:
    """Rows that are technically valid joins but carry no origination signal:
    a company matched to itself as a 'project', or a PUCT filing title that
    leaked through as a project name."""
    name = o.get("project_name") or ""
    if _norm_co(name) == (o.get("company_key") or ""):
        return True
    if len(name) > 40 and re.search(r"\b(amendment|agreement)\b", name.lower()):
        return True
    return False


def confidence_band(path: list[str]) -> str:
    joined = " ".join(path).lower()
    if "ferc_ownership" in joined or "ferc" in joined:
        return "HIGH"
    if "speaker.company == project.company" in joined:
        return "MED"
    return "LOW"


def humanize_path(path: list[str], company: str) -> str:
    """Turn the join-path provenance string into a sentence fragment."""
    raw = path[0] if path else ""
    if raw == "speaker.company == project.company":
        return "their company is the named developer"
    m = re.match(r"company alias \((?P<basis>.*)\): .* -> .*$", raw)
    if m:
        return m.group("basis")
    m = re.match(r"ferc_ownership (?P<hops>\d+) hop\(s\): (?P<frm>.*) -> (?P<to>.*)$", raw)
    if m:
        via = "" if m.group("hops") == "1" else f" ({m.group('hops')} hops)"
        return f"FERC ownership links {m.group('frm')} to {m.group('to').title()}{via}"
    return raw or "company match"


def why_now(o, band):
    stage_label = STAGES.get(o["stage"], (o["stage"], "", 0))[0]
    bits = []
    if o.get("capacity_mw") and 0 < o["capacity_mw"] <= 20000:
        bits.append(f"{o['capacity_mw']:g} MW")
    bits.append(f"{stage_label} stage")
    if o.get("county"):
        bits.append(f"{o['county'].title()} Co.")
    facts = " · ".join(bits)
    return f"{facts} — {humanize_path(o.get('path') or [], o.get('company') or '')}"


def main():
    opportunities = load("opportunities.json")
    sessions = load("sessions.json")
    events = {e["slug"]: e for e in load("events.json")}
    companies = load("companies.json")
    with open(os.path.join(WEB_PUBLIC, "page-data.json")) as f:
        radar_ids = {p["id"] for p in json.load(f)["data"]["radarPage"]["projects"]}

    owner_keys = {
        k for k, c in companies.items()
        if c.get("project_obs_count", 0) > 0 or c.get("cids")
    }
    # A company whose adjudicated alias owns projects owns projects itself
    # (e.g. BKV Corporation via founding entity Kalnin Ventures LLC).
    alias_file = os.path.join(OUT, "alias_pairs.json")
    if os.path.exists(alias_file):
        with open(alias_file) as f:
            for a in json.load(f):
                if float(a.get("confidence") or 0) >= 0.8 and a["project_key"] in owner_keys:
                    owner_keys.add(a["speaker_key"])

    # Session title -> (date, time) and event -> sorted session dates.
    by_title = {}
    event_days = defaultdict(list)
    for s in sessions:
        ts = s.get("starts_at") or ""
        if not ts.startswith(("19", "20")):
            continue
        d, t = ts[:10], ts[11:16]
        by_title[s["title"]] = (d, t, s["event_slug"])
        event_days[s["event_slug"]].append(d)
    for slug in event_days:
        event_days[slug].sort()

    def event_next_day(slug):
        days = event_days.get(slug, [])
        future = [d for d in days if d >= TODAY.isoformat()]
        if future:
            return future[0]
        return days[-1] if days else None

    rows_by_event = defaultdict(list)
    for o in opportunities:
        if is_noise_row(o):
            continue
        slug = o["event_slug"]
        sess = o.get("session")
        d = t = None
        if sess and sess in by_title:
            d, t, _ = by_title[sess]
        if d is None or d < TODAY.isoformat():
            # Recurring conference: use the next upcoming day this event has
            # real sessions for; fall back to its most recent past day.
            nxt = event_next_day(slug)
            if nxt:
                d, t = nxt, (t if d == nxt else None)
        if d is None:
            continue

        band = confidence_band(o.get("path", []))
        icp = icp_score(o.get("title", ""), o["company_key"], owner_keys)
        cap = o.get("capacity_mw") or 0
        if cap > 20000:  # bad source parse (units); treat as unknown
            cap = 0
        stage_label, stage_color, stage_bonus = STAGES.get(
            o["stage"], (o["stage"] or "?", "#a39e96", 0)
        )
        days_out = (date.fromisoformat(d) - TODAY).days
        score = (
            icp / 20.0                       # 0..5 from person fit
            + stage_bonus                    # 0..2.5 earlier stage = better
            + min(cap, 1000) / 1000 * 1.5    # 0..1.5 size
            + (1.0 if 0 <= days_out <= 120 else 0.0)
        )
        time_disp = None
        if t:
            hh, mm = int(t[:2]), t[3:5]
            ampm = "AM" if hh < 12 else "PM"
            time_disp = f"{(hh % 12) or 12}:{mm} {ampm}"

        rows_by_event[slug].append({
            "id": f"{o['speaker_id']}--{o['project_id']}",
            "score": round(min(score, 10.0), 1),
            "highlight": False,
            "person": {
                "name": o["speaker_name"],
                "title": o.get("title") or "",
                "company": o["company"],
                "icpScore": icp,
            },
            "project": {
                "id": o["project_id"] if o["project_id"] in radar_ids else None,
                "name": o["project_name"],
                "capacityMW": cap,
                "stageLabel": stage_label,
                "stageColor": stage_color,
                "confidence": band,
                "whyNow": why_now(o, band),
            },
            "moment": {
                "conference": events.get(slug, {}).get("name", slug),
                "city": CITIES.get(slug, ""),
                "date": d,
                "time": time_disp,
                "sessionTitle": sess or "Speaking at this event",
            },
        })

    groups = []
    for slug, rows in rows_by_event.items():
        rows.sort(key=lambda r: -r["score"])
        rows[0]["highlight"] = True
        gdate = min(r["moment"]["date"] for r in rows)
        name = events.get(slug, {}).get("name", slug)
        label = f"{MONTHS[int(gdate[5:7]) - 1]} — {name.upper()}"
        if CITIES.get(slug):
            label += f" · {CITIES[slug].upper()}"
        if gdate < TODAY.isoformat():
            label += " · ARCHIVED"
        groups.append({
            "id": slug,
            "label": label,
            "conference": name,
            "rows": rows,
            "_date": gdate,
        })
    # Upcoming groups first (soonest first), then past (most recent first).
    today = TODAY.isoformat()
    groups.sort(key=lambda g: (g["_date"] < today, g["_date"] if g["_date"] >= today else "9999" ,), )
    groups.sort(key=lambda g: (0, g["_date"]) if g["_date"] >= today else (1, "9999"))
    future = sorted((g for g in groups if g["_date"] >= today), key=lambda g: g["_date"])
    past = sorted((g for g in groups if g["_date"] < today), key=lambda g: g["_date"], reverse=True)
    groups = future + past
    for g in groups:
        del g["_date"]

    payload = {
        "data": {
            "meetPage": {
                "generatedAt": datetime.now().astimezone().isoformat(timespec="seconds"),
                "title": "Who to meet",
                "subtitle": "People on stage soon whose companies have live projects on the radar",
                # Facet chips list upcoming events only; archived groups stay
                # in the payload (sorted last) but aren't offered as filters.
                "conferences": [g["conference"] for g in future],
                "groups": groups,
            }
        }
    }

    os.makedirs(os.path.join(WEB_PUBLIC, "data"), exist_ok=True)
    dest = os.path.join(WEB_PUBLIC, "data", "meet.json")
    tmp = dest + ".tmp"
    with open(tmp, "w") as f:
        json.dump(payload, f, indent=1)
        f.write("\n")
    os.replace(tmp, dest)
    n = sum(len(g["rows"]) for g in groups)
    print(f"wrote {dest}: {len(groups)} groups, {n} rows")


if __name__ == "__main__":
    main()
