#!/usr/bin/env python3
"""Harvest Infocast conference sessions and speakers.

Infocast is one of the brief's named Track 2 venues. The crawler discovered it
via sitemap and produced an event record with zero sessions and zero speakers —
the sitemap was walked but the pages were never parsed.

They carry schema.org `EducationEvent` JSON-LD with a populated `performer`
array (name, jobTitle, worksFor) — structurally the same shape the crawler
already parses for Clarion sites, so this is a missing wiring job rather than a
new source type.

Compliance: infocastinc.com/robots.txt disallows only /themes/ and /sites/;
agenda pages are permitted. Requests are serialised with a delay.
"""
import json
import pathlib
import re
import sys
import time
import urllib.request

ROOT = "https://www.infocastinc.com"
SITEMAP = f"{ROOT}/sitemap.xml"
OUT = pathlib.Path(__file__).resolve().parent / "harvested"
UA = "energy-hackathon-crawler/0.1 (+contact: matt.ho@gmail.com)"
DELAY = 1.0  # be a good citizen; this is a small site

LD = re.compile(r'<script type="application/ld\+json">(.*?)</script>', re.S)
LOC = re.compile(r"<loc>([^<]*)</loc>")


def get(url: str) -> str:
    req = urllib.request.Request(url, headers={"User-Agent": UA})
    with urllib.request.urlopen(req, timeout=30) as r:
        return r.read().decode("utf8", "replace")


def sitemap_urls() -> list[str]:
    """Walk the sitemap index, returning every event-page URL."""
    children = LOC.findall(get(SITEMAP))
    urls: list[str] = []
    for child in children:
        if "sitemap_pages" in child:
            continue  # marketing pages, not agenda
        time.sleep(DELAY)
        urls += LOC.findall(get(child))
    return sorted(set(urls))


def parse_session(html: str, url: str) -> dict | None:
    """Pull the EducationEvent JSON-LD out of one agenda page."""
    for blob in LD.findall(html):
        try:
            d = json.loads(blob)
        except json.JSONDecodeError:
            continue
        if d.get("@type") != "EducationEvent":
            continue

        speakers = []
        for p in d.get("performer") or []:
            if p.get("@type") != "Person":
                continue
            speakers.append(
                {
                    "name": p.get("name"),
                    "job_title": p.get("jobTitle"),
                    "company": (p.get("worksFor") or {}).get("name"),
                    "avatar_url": p.get("image"),
                }
            )
        return {
            "title": d.get("name"),
            "starts_at": d.get("startDate"),
            "ends_at": d.get("endDate"),
            "room": (d.get("location") or {}).get("name"),
            "session_type": d.get("@type"),
            "url": url,
            "speakers": speakers,
        }
    return None


def main() -> int:
    OUT.mkdir(exist_ok=True)
    urls = sitemap_urls()
    # The event landing page itself is not a session.
    session_urls = [u for u in urls if u.rstrip("/").count("/") > 3]
    print(f"{len(urls)} sitemap URLs, {len(session_urls)} look like sessions")

    sessions, failures = [], []
    for i, u in enumerate(session_urls, 1):
        try:
            s = parse_session(get(u), u)
        except Exception as e:  # noqa: BLE001 - one bad page must not kill the run
            failures.append((u, str(e)))
            continue
        finally:
            time.sleep(DELAY)
        if s:
            slug = u.rstrip("/").split("/")[-2] if u.endswith("/") else u.split("/")[-2]
            s["event_slug"] = slug
            sessions.append(s)
        print(f"  [{i}/{len(session_urls)}] {'ok ' if s else '-- '}{u.split('/')[-1][:60]}")

    speakers: dict[tuple, dict] = {}
    for s in sessions:
        for sp in s["speakers"]:
            if not sp.get("name"):
                continue
            key = (sp["name"], sp.get("company"))
            rec = speakers.setdefault(key, {**sp, "sessions": []})
            rec["sessions"].append({"title": s["title"], "starts_at": s["starts_at"]})

    (OUT / "infocast_sessions.json").write_text(json.dumps(sessions, indent=1))
    (OUT / "infocast_speakers.json").write_text(
        json.dumps(list(speakers.values()), indent=1)
    )

    with_people = [s for s in sessions if s["speakers"]]
    print(
        f"\n{len(sessions)} sessions parsed "
        f"({len(with_people)} with named speakers), "
        f"{len(speakers)} distinct speakers, {len(failures)} failures"
    )
    for u, e in failures[:5]:
        print(f"  ! {u}: {e}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
