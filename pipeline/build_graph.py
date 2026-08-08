#!/opt/homebrew/bin/python3.13
"""Workstream A: deterministic graph assembly. See pipeline/AGENTS.md.

Emits pipeline/out/* incrementally; each file is atomic (tmp+rename) and
STATUS.json is updated after every step.
"""
import csv, json, gzip, glob, re, os, sys, hashlib, collections, itertools, time

ROOT = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.dirname(ROOT)
CRAWL = os.path.join(REPO, "tmp/energy-hackathon/crawler")
OUT = os.path.join(ROOT, "out")
os.makedirs(OUT, exist_ok=True)

DONE = []

def emit(name, obj=None, lines=None):
    tmp = os.path.join(OUT, name + ".tmp")
    with open(tmp, "w") as f:
        if lines is not None:
            for l in lines:
                f.write(json.dumps(l, ensure_ascii=False) + "\n")
        else:
            json.dump(obj, f, ensure_ascii=False, indent=1)
    os.replace(tmp, os.path.join(OUT, name))
    DONE.append(name)
    status = {"step": name, "done": DONE, "updated_at": time.strftime("%Y-%m-%dT%H:%M:%S%z")}
    with open(os.path.join(OUT, "STATUS.json.tmp"), "w") as f:
        json.dump(status, f, indent=1)
    os.replace(os.path.join(OUT, "STATUS.json.tmp"), os.path.join(OUT, "STATUS.json"))
    print(f"[emit] {name}", flush=True)

CO_STOP = {"llc","inc","corp","corporation","company","co","lp","ltd","limited","holdings","the"}
def company_key(s):
    s = re.sub(r"[.,()&/]", " ", (s or "").lower())
    return " ".join(w for w in s.split() if w not in CO_STOP)

NAME_STOP = {"llc","inc","corp","company","co","lp","ltd","project","the","of","and",
             "tx","texas","generation","gen","facility","plant","farm","center","centre",
             "i","ii","iii","iv","v","1","2","3","4","5","a","b","c"}
def name_tokens(s):
    s = re.sub(r"[^a-z0-9 ]", " ", (s or "").lower())
    return frozenset(w for w in s.split() if w not in NAME_STOP and len(w) > 2)

INR_RE = re.compile(r"\b\d{2}INR\d{4}[a-z]?\b", re.I)

# ---------------------------------------------------------------- observations
def stage_for(ds, status, name):
    s = (status or "")
    if ds == "eia.860m/generators_planned":
        if s.startswith("Planned for installation"): return "fel-2", 0.6
        if s.startswith("Regulatory approvals pending"): return "feed", 0.6
        if s.startswith("Regulatory approvals received"): return "fid", 0.6
        if "less than or equal to 50" in s: return "construction", 0.8
        if "more than 50" in s: return "construction", 0.85
        if s.startswith("Construction complete"): return "cod", 0.6
        if s == "Operating": return "cod", 0.9
        return "fel-2", 0.3
    if ds in ("ercot/gis_large_gen", "ercot/gis_change"):
        if s in ("cod_slip", "milestone_reached"): return "feed", 0.4
        if s.endswith(", IA"): return "ia-signed", 0.85
        if "SS Started" in s: return "fel-2", 0.6
        if "FIS Completed" in s: return "feed", 0.7
        if "FIS Started" in s: return "feed", 0.6
        return "fel-2", 0.4
    if ds == "ercot/gis_small_gen": return "feed", 0.4
    if ds == "ercot/gis_commissioning": return "cod", 0.8
    if ds == "ercot/mora_resources":
        if s.startswith("Operational"): return "construction", 0.7  # synchronized, not approved for commercial ops
        if "Financial Commitm" in s or "Air Permit" in s: return "fid", 0.7
        if "Executed SGIA" in s: return "ia-signed", 0.7
        return "ia-signed", 0.4
    if ds == "puct/interconnection_agreement": return "ia-signed", 0.85
    if ds == "puct/daily_filing": return "fel-2", 0.3
    if ds == "tceq/permit_search": return "feed", 0.5
    if ds.startswith("txcomptroller/"): return "fel-1", 0.5
    if ds == "counties/agenda_item": return "concept", 0.3
    if ds == "municipal/permits_commercial": return "construction", 0.35
    if ds == "oempress/press_release": return "fel-2", 0.3
    if ds == "ferc/form556_facility": return "feed", 0.3
    if ds == "rrc/drilling_permits": return "concept", 0.2
    return "fel-2", 0.2

TECH_MAP = [
    (r"data.?cent|hyperscale|crypto|bitcoin|mining", "btm"),
    (r"solar|photovolt|pv\b", "solar"),
    (r"batter|storage|bess", "battery"),
    (r"wind", "wind"),
    (r"gas|combined.?cycle|combustion|turbine|thermal|peaker|steam|oil|diesel|cogen", "gas"),
]
def project_type(tech, name, status=""):
    hay = " ".join([tech or "", name or "", status or ""]).lower()
    for pat, t in TECH_MAP:
        if re.search(pat, hay): return t
    return "other"

def load_observations():
    obs = []
    with open(os.path.join(CRAWL, "fetch-20260808/active-projects/candidate-index.csv")) as f:
        for r in csv.DictReader(f):
            ds = r["source"] + "/" + r["dataset"]
            stage, conf = stage_for(ds, r["status"], r["project_name"])
            cap = None
            try:
                cap = float(r["capacity_mw"]) if r["capacity_mw"] else None
            except ValueError:
                pass
            obs.append({
                "record_id": r["record_id"], "source": r["source"], "dataset": ds,
                "project_name": (r["project_name"] or "").strip(),
                "company": (r["company"] or "").strip(),
                "company_key": company_key(r["company"]),
                "county": (r["county"] or "").strip().lower(),
                "state": (r["state"] or "").strip().upper(),
                "capacity_mw": cap, "technology": (r["technology"] or "").strip(),
                "project_type": project_type(r["technology"], r["project_name"], r["status"]),
                "status": r["status"], "stage": stage, "stage_confidence": conf,
                "activity_date": r["activity_date"] or None,
                "edition": r["edition"] or None,
                "source_url": r["source_url"], "observed_at": r["observed_at"],
                "inr_keys": sorted(set(m.upper() for m in INR_RE.findall(
                    (r["project_name"] or "") + " " + (r["status"] or "")))),
            })
    emit("observations.jsonl", lines=obs)
    return obs

# ---------------------------------------------------------------- conferences
def read_jsonl_gz(pattern):
    for fn in glob.glob(pattern, recursive=True):
        with gzip.open(fn, "rt") as f:
            for line in f:
                yield json.loads(line)

def load_conferences():
    events, sessions, speakers = {}, {}, {}
    for rec in read_jsonl_gz(os.path.join(CRAWL, "content/records/conferences/event/**/*.jsonl.gz")):
        p = rec["payload"]
        events[p.get("slug") or p.get("event_slug")] = {
            "slug": p.get("slug") or p.get("event_slug"), "name": p.get("name"),
            "starts_at": p.get("starts_at"), "ends_at": p.get("ends_at"),
            "organiser": p.get("organiser"),
            "session_count": p.get("session_count"), "speaker_count": p.get("speaker_count")}
    for rec in read_jsonl_gz(os.path.join(CRAWL, "content/records/conferences/session/**/*.jsonl.gz")):
        p = rec["payload"]
        key = (p.get("event_slug"), p.get("session_id") or p.get("title"))
        topic = p.get("topic_signals") or {}
        sessions[key] = {
            "event_slug": p.get("event_slug"), "session_id": p.get("session_id"),
            "title": p.get("title"), "starts_at": p.get("starts_at"),
            "room": p.get("room"), "session_type": p.get("session_type"),
            "topics": topic.get("matched") or [], "url": p.get("url"),
            "speaker_ids": p.get("speaker_ids") or p.get("speakers") or []}
    for rec in read_jsonl_gz(os.path.join(CRAWL, "content/records/conferences/speaker/**/*.jsonl.gz")):
        p = rec["payload"]
        key = (p.get("name"), p.get("company"))
        if key in speakers:  # keep latest
            if (p.get("updated_at") or "") <= (speakers[key].get("updated_at") or ""):
                continue
        sid = "spk_" + hashlib.sha256(f"{p.get('name')}|{p.get('company')}".encode()).hexdigest()[:8]
        speakers[key] = {
            "id": sid, "name": p.get("name"), "title": p.get("job_title"),
            "company": p.get("company"), "company_key": company_key(p.get("company")),
            "event_slug": p.get("event_slug"), "publisher": p.get("publisher"),
            "speaker_id": p.get("speaker_id"), "bio": p.get("bio"),
            "profile_url": p.get("profile_url"), "moderator": p.get("moderator"),
            "session_count": p.get("session_count"), "updated_at": p.get("updated_at"),
            "sessions": p.get("sessions") or [],
        }
    # attach sessions to speakers where sessions carry speaker ids
    by_spkid = {}
    for sp in speakers.values():
        if sp.get("speaker_id"):
            by_spkid[(sp["event_slug"], sp["speaker_id"])] = sp
    for s in sessions.values():
        for ref in s.get("speaker_ids") or []:
            sp = by_spkid.get((s["event_slug"], ref))
            if sp is not None:
                sp["sessions"].append({"title": s["title"], "starts_at": s["starts_at"]})
    emit("events.json", obj=sorted(events.values(), key=lambda e: e.get("starts_at") or ""))
    emit("sessions.json", obj=list(sessions.values()))
    emit("speakers.json", obj=list(speakers.values()))
    return events, sessions, list(speakers.values())

# ---------------------------------------------------------------- FERC graph
def load_ferc(relevant_keys):
    """Keep edges touching any relevant company key, one hop out, then close
    upward (parents of parents) so ownership chains resolve."""
    edges_raw = []
    for rec in read_jsonl_gz(os.path.join(CRAWL, "fetch-20260808/data/records/ferc/ownership_edge/**/*.jsonl.gz")):
        p = rec["payload"]
        edges_raw.append((p.get("owned_key") or "", p.get("owner_key") or "",
                          p.get("kind"), p.get("owned"), p.get("owner"),
                          p.get("cid"), p.get("eia_plant_code")))
    up = collections.defaultdict(set)   # child_key -> parent_keys
    down = collections.defaultdict(set) # parent_key -> child_keys
    for owned_k, owner_k, kind, owned, owner, cid, plant in edges_raw:
        if kind in ("upstream_ownership", "direct_ownership", "affiliation"):
            up[owned_k].add(owner_k); down[owner_k].add(owned_k)
    keep = set(relevant_keys)
    frontier = set(relevant_keys)
    for _ in range(3):  # close upward 3 hops
        nxt = set()
        for k in frontier:
            nxt |= up.get(k, set())
        nxt -= keep
        keep |= nxt
        frontier = nxt
        if not frontier: break
    # also one hop DOWN from speaker-side keys handled by caller via `down`
    kept_edges = []
    for owned_k, owner_k, kind, owned, owner, cid, plant in edges_raw:
        if owned_k in keep or owner_k in keep:
            kept_edges.append({"child_key": owned_k, "parent_key": owner_k,
                               "kind": kind, "child": owned, "parent": owner,
                               "cid": cid, "eia_plant_code": plant,
                               "match_basis": "ferc_" + (kind or "edge")})
    emit("company_edges.jsonl", lines=kept_edges)
    companies = {}
    for rec in read_jsonl_gz(os.path.join(CRAWL, "fetch-20260808/data/records/ferc/company/**/*.jsonl.gz")):
        p = rec["payload"]
        companies[p.get("entity_key")] = {"name": p.get("organization_name"),
                                          "cid": p.get("cid"), "program": p.get("program")}
    return up, down, kept_edges, companies

# ---------------------------------------------------------------- merge pairs
def score_pair(a, b):
    signals = []
    sc = 0
    if a["inr_keys"] and set(a["inr_keys"]) & set(b["inr_keys"]):
        signals.append("inr_key"); sc += 5
    ta, tb = name_tokens(a["project_name"]), name_tokens(b["project_name"])
    shared = ta & tb
    if len(shared) >= 2: signals.append("name_tokens_2plus"); sc += 3
    elif len(shared) == 1: signals.append("name_token"); sc += 1
    if a["county"] and a["county"] == b["county"]: signals.append("county"); sc += 2
    if a["company_key"] and a["company_key"] == b["company_key"]:
        signals.append("company"); sc += 2
    if a["capacity_mw"] and b["capacity_mw"]:
        hi, lo = max(a["capacity_mw"], b["capacity_mw"]), min(a["capacity_mw"], b["capacity_mw"])
        if lo > 0 and hi / lo <= 1.12: signals.append("capacity"); sc += 2
        elif lo > 0 and hi / lo > 3: sc -= 2
    if a["project_type"] == b["project_type"] and a["project_type"] != "other":
        signals.append("tech"); sc += 1
    return sc, signals

def build_pairs(obs):
    # block on county, on company_key, and on INR key
    blocks = collections.defaultdict(list)
    for i, o in enumerate(obs):
        if o["dataset"] in ("rrc/drilling_permits",):  # wells aren't power projects
            continue
        if o["county"] and o["state"] in ("TX", ""):
            blocks[("cty", o["county"])].append(i)
        if o["company_key"]:
            blocks[("co", o["company_key"])].append(i)
        for k in o["inr_keys"]:
            blocks[("inr", k[:9])].append(i)  # strip phase letter for blocking
    seen, pairs = set(), []
    for key, members in blocks.items():
        if len(members) > 400: continue  # degenerate block (e.g. huge county w/o names)
        for i, j in itertools.combinations(members, 2):
            a, b = obs[i], obs[j]
            if a["dataset"] == b["dataset"]: continue
            pk = (min(a["record_id"], b["record_id"]), max(a["record_id"], b["record_id"]))
            if pk in seen: continue
            seen.add(pk)
            sc, signals = score_pair(a, b)
            if sc >= 3:
                pairs.append({"a_record_id": a["record_id"], "b_record_id": b["record_id"],
                              "a_name": a["project_name"], "b_name": b["project_name"],
                              "a_dataset": a["dataset"], "b_dataset": b["dataset"],
                              "score": sc, "signals": signals,
                              "verdict": "auto" if sc >= 6 else "ambiguous"})
    pairs.sort(key=lambda p: -p["score"])
    emit("merge_pairs.jsonl", lines=pairs)
    return pairs

# ---------------------------------------------------------------- projects
class UF:
    def __init__(s): s.p = {}
    def find(s, x):
        s.p.setdefault(x, x)
        while s.p[x] != x:
            s.p[x] = s.p[s.p[x]]; x = s.p[x]
        return x
    def union(s, a, b): s.p[s.find(a)] = s.find(b)

def load_county_centroids():
    fn = os.path.join(REPO, "tmp/energy-hackathon/extract/tx_county_centroids.json")
    try:
        with open(fn) as f:
            raw = json.load(f)
    except FileNotFoundError:
        return {}
    return {k.lower(): (v["lat"], v["lon"]) for k, v in raw.items()
            if isinstance(v, dict) and "lat" in v}

STAGE_ORDER = ["concept", "fel-1", "fel-2", "feed", "ia-signed", "fid", "construction", "cod"]

def build_projects(obs, pairs, extra_verdicts=None):
    byid = {o["record_id"]: o for o in obs}
    uf = UF()
    merged_pairs = [p for p in pairs if p["verdict"] == "auto"]
    if extra_verdicts:
        merged_pairs += [p for p in extra_verdicts if p.get("verdict") == "merge"]
    for p in merged_pairs:
        uf.union(p["a_record_id"], p["b_record_id"])
    # Deterministic: identical project name in the same county IS one project.
    # EIA-860M lists one row per generator unit, so a single plant arrives as
    # dozens of identically-named rows; without this they stay split and, since
    # the project id hashes name+county, they all collide onto one id.
    by_name_county = collections.defaultdict(list)
    for o in obs:
        nm = (o["project_name"] or "").strip().lower()
        if nm:
            by_name_county[(nm, o["county"], o["state"])].append(o["record_id"])
    for rids in by_name_county.values():
        for rid in rids[1:]:
            uf.union(rids[0], rid)
    clusters = collections.defaultdict(list)
    MAP_DATASETS_MIN_MW = {  # dataset -> min MW to appear as its own map project
        "ferc/form556_facility": 10.0,
        "municipal/permits_commercial": None,   # never solo on map
        "counties/agenda_item": None,
        "puct/daily_filing": None,
        "oempress/press_release": None,
        "rrc/drilling_permits": None,
    }
    for o in obs:
        clusters[uf.find(o["record_id"])].append(o)
    centroids = load_county_centroids()
    projects = []
    for root, members in clusters.items():
        members.sort(key=lambda m: -(m["stage_confidence"]))
        multi = len(members) > 1
        # solo-visibility rule
        if not multi:
            m = members[0]
            rule = MAP_DATASETS_MIN_MW.get(m["dataset"], 0.0)
            if rule is None: continue
            if rule and (m["capacity_mw"] or 0) < rule: continue
            if not m["project_name"]: continue
        best_name = max((m for m in members if m["project_name"]),
                        key=lambda m: (m["dataset"].startswith("ercot") or m["dataset"].startswith("eia"),
                                       len(m["project_name"])), default=members[0])
        name = best_name["project_name"] or "(unnamed)"
        aliases = sorted({m["project_name"] for m in members if m["project_name"]} - {name}
                         | {k for m in members for k in m["inr_keys"]})
        # stage = furthest-along claim weighted by confidence: take max stage among confident obs
        staged = [m for m in members if m["stage_confidence"] >= 0.5] or members
        stage = max(staged, key=lambda m: STAGE_ORDER.index(m["stage"]))
        # Identically-named rows in one source are generator units of one plant
        # (EIA-860M lists 157 of them for Matador), so those sum. Anything else
        # — differently-named members, or a second source describing the same
        # plant — is a redundant view, so take the largest single account rather
        # than adding a merge mistake's two halves together.
        per_unit_group = collections.Counter()
        for m in members:
            per_unit_group[(m["dataset"], (m["project_name"] or "").strip().lower())] += m["capacity_mw"] or 0
        cap = max(per_unit_group.values()) if per_unit_group else 0
        county = next((m["county"] for m in members if m["county"]), "")
        state = next((m["state"] for m in members if m["state"]), "TX")
        lat = lng = None; geo = None
        if county and county in centroids:
            lat, lng = centroids[county]; geo = "county_centroid"
        pid = "prj_" + hashlib.sha256(f"{name}|{county}".encode()).hexdigest()[:8]
        projects.append({
            "id": pid, "name": name, "aliases": aliases,
            "project_type": max((m["project_type"] for m in members),
                                key=lambda t: 0 if t == "other" else 1),
            "capacity_mw": cap, "stage": stage["stage"],
            "stage_confidence": round(stage["stage_confidence"] + (0.1 if multi else 0), 2),
            "county": county, "state": state, "lat": lat, "lng": lng, "geo_basis": geo,
            "members": [m["record_id"] for m in members],
            "member_datasets": sorted({m["dataset"] for m in members}),
            "companies": sorted({m["company_key"] for m in members if m["company_key"]}),
            "company_names": sorted({m["company"] for m in members if m["company"]}),
            "match_basis": sorted({s for p in merged_pairs
                                   if p["a_record_id"] in {m["record_id"] for m in members}
                                   for s in p.get("signals", [])}) if multi else [],
            "cross_source": multi and len({m["dataset"] for m in members}) > 1,
        })
    projects.sort(key=lambda p: -p["capacity_mw"])
    emit("projects.json", obj=projects)
    return projects

# ---------------------------------------------------------------- join
def build_opportunities(projects, speakers, up, down):
    # index: company_key -> TX projects
    co2prj = collections.defaultdict(list)
    for p in projects:
        if p["state"] and p["state"] != "TX": continue
        for ck in p["companies"]:
            co2prj[ck].append(p)
    aliases = collections.defaultdict(list)  # speaker_key -> [(project_key, basis)]
    af = os.path.join(OUT, "alias_pairs.json")
    if os.path.exists(af):
        for a in json.load(open(af)):
            if float(a.get("confidence") or 0) >= 0.8:
                aliases[a["speaker_key"]].append((a["project_key"], a.get("basis") or a.get("relationship")))
    opps = []
    for sp in speakers:
        ck = sp["company_key"]
        if not ck: continue
        paths = []
        if ck in co2prj:
            paths.append((ck, ["speaker.company == project.company"]))
        for pk, basis in aliases.get(ck, ()):
            if pk in co2prj and pk != ck:
                paths.append((pk, [f"company alias ({basis}): {sp['company']} -> {pk}"]))
        # walk down: speaker company's FERC children that hold projects
        frontier, seen = {ck}, {ck}
        hop = 0
        while frontier and hop < 3:
            nxt = set()
            for k in frontier:
                for child in down.get(k, ()):  # children
                    if child in seen: continue
                    seen.add(child); nxt.add(child)
                    if child in co2prj and child != ck:
                        paths.append((child, [f"ferc_ownership {hop + 1} hop(s): {sp['company']} -> {child}"]))
            frontier = nxt; hop += 1
        for key, path in paths:
            for prj in co2prj[key]:
                opps.append({
                    "speaker_id": sp["id"], "speaker_name": sp["name"],
                    "title": sp["title"], "company": sp["company"],
                    "company_key": sp["company_key"], "event_slug": sp["event_slug"],
                    "session": (sp["sessions"][0]["title"] if sp["sessions"] else None),
                    "project_id": prj["id"], "project_name": prj["name"],
                    "stage": prj["stage"], "capacity_mw": prj["capacity_mw"],
                    "county": prj["county"], "path": path, "reason": None,
                })
    emit("opportunities.json", obj=opps)
    return opps

def main():
    t0 = time.time()
    obs = load_observations()
    print(f"observations: {len(obs)} ({time.time()-t0:.1f}s)", flush=True)
    events, sessions, speakers = load_conferences()
    print(f"speakers: {len(speakers)}, sessions: {len(sessions)}, events: {len(events)}", flush=True)
    relevant = {o["company_key"] for o in obs if o["company_key"]} | \
               {s["company_key"] for s in speakers if s["company_key"]}
    up, down, ferc_edges, ferc_companies = load_ferc(relevant)
    print(f"ferc edges kept: {len(ferc_edges)} of graph touching {len(relevant)} relevant keys", flush=True)
    pairs = build_pairs(obs)
    n_auto = sum(1 for p in pairs if p["verdict"] == "auto")
    print(f"pairs: {len(pairs)} (auto {n_auto}, ambiguous {len(pairs)-n_auto})", flush=True)
    # LLM merges must be corroborated by strong identity evidence in the pair
    # itself — same-county+same-tech alone merges portfolio neighbors, and a
    # single shared name token ("bayou", "branch") transitively chains distinct
    # farms in the same county into one giant cluster.
    NAME_EVIDENCE = {"name_tokens_2plus", "inr_key", "company"}
    pair_signals = {(p["a_record_id"], p["b_record_id"]): set(p["signals"]) for p in pairs}
    verdicts, dropped = [], 0
    for vf in glob.glob(os.path.join(OUT, "verdicts*.jsonl")):
        with open(vf) as f:
            for l in f:
                if not l.strip(): continue
                v = json.loads(l)
                if v.get("verdict") != "merge" or float(v.get("confidence") or 0) < 0.7:
                    continue
                sig = pair_signals.get((v["a_record_id"], v["b_record_id"]), set())
                if sig & NAME_EVIDENCE:
                    verdicts.append(v)
                else:
                    dropped += 1
    print(f"loaded {len(verdicts)} corroborated LLM merges ({dropped} dropped: no name/company evidence)", flush=True)
    projects = build_projects(obs, pairs, verdicts)
    multi = sum(1 for p in projects if p["cross_source"])
    print(f"projects: {len(projects)} ({multi} cross-source)", flush=True)
    opps = build_opportunities(projects, speakers, up, down)
    print(f"opportunities: {len(opps)}", flush=True)
    # companies rollup last
    companies = collections.defaultdict(lambda: {"name": None, "sources": set(), "parents": [],
                                                 "speaker_count": 0, "project_obs_count": 0})
    for o in obs:
        if o["company_key"]:
            c = companies[o["company_key"]]; c["name"] = c["name"] or o["company"]
            c["sources"].add(o["dataset"]); c["project_obs_count"] += 1
    for s in speakers:
        if s["company_key"]:
            c = companies[s["company_key"]]; c["name"] = c["name"] or s["company"]
            c["sources"].add("conferences/speaker"); c["speaker_count"] += 1
    for e in ferc_edges:
        if e["child_key"] in companies and e["kind"] in ("upstream_ownership", "direct_ownership"):
            companies[e["child_key"]]["parents"].append({"key": e["parent_key"], "name": e["parent"], "kind": e["kind"]})
    emit("companies.json", obj={k: {**v, "sources": sorted(v["sources"]),
                                    "parents": v["parents"][:20]}
                                for k, v in companies.items()})
    # edge census — the headline number
    census = {
        "observation_to_project": sum(len(p["members"]) for p in projects),
        "project_to_company": sum(len(p["companies"]) for p in projects),
        "cross_source_merges": sum(1 for p in pairs if p["verdict"] == "auto") + len(verdicts),
        "ambiguous_pairs_pending": sum(1 for p in pairs if p["verdict"] == "ambiguous") - len(verdicts),
        "ferc_ownership_edges_kept": len(ferc_edges),
        "speaker_to_company": sum(1 for s in speakers if s["company_key"]),
        "speaker_to_session": sum(len(s["sessions"]) for s in speakers),
        "opportunities": len(opps),
    }
    census["total"] = sum(v for k, v in census.items() if k != "ambiguous_pairs_pending")
    emit("census.json", obj=census)
    print(json.dumps(census, indent=1), flush=True)

if __name__ == "__main__":
    main()
