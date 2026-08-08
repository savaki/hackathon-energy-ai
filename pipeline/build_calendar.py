#!/opt/homebrew/bin/python3.13
"""Build web/public/data/calendar.json from pipeline/out — the /signal feed.

Shape is the response of web/graphql/calendar-query.graphql. Counts come from
the same normalized records the rest of the app uses, so the calendar can
never disagree with /meet. Status is derived, not asserted:
  AGENDA_LIVE   sessions parsed and speakers link to them
  PARTIAL_PARSE sessions parsed but the speaker<->session link is missing
  NOT_PUBLISHED event known, no sessions yet (recrawls on schedule)
  PAST          its last session is behind us
"""

import json
import os
from collections import defaultdict
from datetime import date, datetime

HERE = os.path.dirname(os.path.abspath(__file__))
OUT = os.path.join(HERE, "out")
WEB_PUBLIC = os.path.join(HERE, "..", "web", "public")
TODAY = (
    date.fromisoformat(os.environ["PIPELINE_TODAY"])
    if os.environ.get("PIPELINE_TODAY")
    else date.today()
)

CITIES = {"gastech-2025": "Milan", "gastech-2026": "Milan",
          "egypes-2026": "Cairo", "adipec-2025": "Abu Dhabi"}
# Sites that refuse automated access; surfaced rather than hidden.
BLOCKED = {"dcw-power": "robots.txt disallows this crawler path — no compliant automated route"}
MONTHS = ["JAN", "FEB", "MAR", "APR", "MAY", "JUN", "JUL", "AUG", "SEP", "OCT", "NOV", "DEC"]


def load(name):
    with open(os.path.join(OUT, name)) as f:
        return json.load(f)


def main():
    events = load("events.json")
    sessions = load("sessions.json")
    speakers = load("speakers.json")
    opportunities = load("opportunities.json")

    sess_by_event = defaultdict(list)
    for s in sessions:
        ts = s.get("starts_at") or ""
        if ts.startswith(("19", "20")):
            sess_by_event[s["event_slug"]].append(ts[:10])

    spk_by_event = defaultdict(list)
    for sp in speakers:
        spk_by_event[sp["event_slug"]].append(sp)

    # ICP fits = distinct speakers this event puts in front of a live project.
    fits = defaultdict(set)
    for o in opportunities:
        fits[o["event_slug"]].add(o["speaker_id"])

    rows = []
    for e in events:
        slug = e["slug"]
        days = sorted(sess_by_event.get(slug, []))
        spk = spk_by_event.get(slug, [])
        n_spk, n_sess = len(spk), len(days)
        n_fit = len(fits.get(slug, ()))
        linked = sum(1 for s in spk if s.get("sessions"))
        # A recurring series can carry both a past and a next edition in one
        # record (POWERGEN); anchor to the next edition's days when present.
        future = [d for d in days if d >= TODAY.isoformat()]
        edition = future or days
        starts, ends = (edition[0], edition[-1]) if edition else (None, None)
        past = bool(ends) and ends < TODAY.isoformat()

        if slug in BLOCKED:
            status, note = "CRAWL_BLOCKED", BLOCKED[slug]
        elif n_sess == 0:
            status, note = "NOT_PUBLISHED", "event detected · no agenda yet — recrawls on schedule"
        elif past:
            status, note = "PAST", f"{n_sess} sessions · {n_spk} speakers parsed"
        elif linked == 0:
            status, note = "PARTIAL_PARSE", f"{n_sess} sessions · speaker↔session link missing in source"
        else:
            status, note = "AGENDA_LIVE", f"{n_sess} sessions · {linked} speakers linked to sessions"

        # Heat: ICP fits carry it, speaker volume breaks ties. Projected when
        # the roster is a prior edition's (no session links yet).
        score = min(100, n_fit * 8 + min(n_spk, 300) // 10)
        kind = "none" if past or not n_spk else ("live" if status == "AGENDA_LIVE" else "projected")
        if kind == "none":
            label, score = ("ARCHIVED" if past else "NO SIGNAL YET"), 0
        else:
            label = "HIGH HEAT" if score >= 80 else "MEDIUM" if score >= 50 else "EARLY SIGNAL"
            if kind == "projected":
                label = "PROJECTED"

        rows.append({
            "id": slug, "name": e["name"], "organiser": e.get("organiser") or "",
            "startsOn": starts, "endsOn": ends, "city": CITIES.get(slug, ""),
            "status": status, "statusNote": note,
            "sessionCount": n_sess, "speakerCount": n_spk, "icpFits": n_fit,
            "heat": {"kind": kind, "score": score, "label": label},
            "priorEdition": None, "note": None,
            "meetLink": n_fit > 0,
            "_sort": starts or "9999", "_past": past,
        })

    # Recurring series: label the prior edition that seeds a future one.
    by_name = defaultdict(list)
    for r in rows:
        by_name[r["name"].split(" 20")[0].strip()].append(r)
    for series in by_name.values():
        if len(series) < 2:
            continue
        old = sorted((r for r in series if r["_past"]), key=lambda r: r["_sort"])
        for r in series:
            if not r["_past"] and old:
                p = old[-1]
                r["priorEdition"] = f"{p['name']} — {p['speakerCount']} speakers parsed"

    upcoming = sorted((r for r in rows if not r["_past"] and r["startsOn"]), key=lambda r: r["_sort"])
    watching = [r for r in rows if not r["startsOn"]]
    archived = sorted((r for r in rows if r["_past"]), key=lambda r: r["_sort"], reverse=True)

    groups, cur = [], None
    for r in upcoming:
        key = r["startsOn"][:7]
        if cur is None or cur["id"] != key:
            cur = {"id": key,
                   "label": f"{MONTHS[int(key[5:7]) - 1]} {key[:4]}",
                   "events": []}
            groups.append(cur)
        cur["events"].append(r)
    if watching:
        groups.append({"id": "watching", "label": "WATCHING — AGENDA NOT YET PUBLISHED",
                       "events": watching})
    if archived:
        groups.append({"id": "archived", "label": "PRIOR EDITIONS — SEEDING RECURRENCE",
                       "events": archived})
    for g in groups:
        for r in g["events"]:
            del r["_sort"], r["_past"]

    live = sum(1 for r in rows if r["status"] in ("AGENDA_LIVE", "PARTIAL_PARSE"))
    payload = {"data": {"calendarPage": {
        "generatedAt": datetime.now().astimezone().isoformat(timespec="seconds"),
        "title": "Conferences",
        "subtitle": "Self-maintaining calendar — recurring events re-crawled on schedule, "
                    "agendas parsed and scored as they publish.",
        "watchingLabel": f"watching {len(rows)} events · {live} agendas parsed · "
                         f"last sweep {TODAY.isoformat()}",
        "groups": groups,
    }}}

    os.makedirs(os.path.join(WEB_PUBLIC, "data"), exist_ok=True)
    dest = os.path.join(WEB_PUBLIC, "data", "calendar.json")
    tmp = dest + ".tmp"
    with open(tmp, "w") as f:
        json.dump(payload, f, indent=1)
        f.write("\n")
    os.replace(tmp, dest)
    print(f"wrote {dest}: {len(groups)} groups, {len(rows)} events, {live} parsed")


if __name__ == "__main__":
    main()
