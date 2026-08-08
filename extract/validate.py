#!/usr/bin/env python3
"""Validate extraction results against their source samples.

Three checks, in increasing order of what they tell you:

1. **Shape** — parses, right length, required keys, no unexpected top-level keys.
2. **Enums** — every enumerated field holds a value the schema actually defines.
3. **Grounding** — the expensive one. Every extracted string that claims to come
   from the source must actually appear in the source. This is what catches a
   hallucinated county or an invented developer name, which are far more
   damaging than a null: downstream entity resolution will happily join on a
   fabrication and silently merge two unrelated projects.

Grounding is checked on *derived* fields only. Fields the prompt explicitly asks
the model to compose (evidence, rationale, reasons, reject_reason, correction)
are prose and are exempt.
"""
import json
import pathlib
import re
import sys

BASE = pathlib.Path(__file__).resolve().parent
SAMPLES, RESULTS = BASE / "samples", BASE / "results"

# result file -> sample file(s)
PAIRS = {
    "01-ercot-gis-large-gen.json": ["ercot.gis_large_gen.json"],
    "02-ercot-gis-change.json": ["ercot.gis_change.json"],
    "03-puct-docket-filing.json": ["puct.docket_filing.json"],
    "04-puct-interconnection-agreement.json": ["puct.interconnection_agreement.json"],
    "05-tceq-permit-search.json": ["tceq.permit_search.json"],
    "06-txcomptroller-agreements.json": [
        "txcomptroller.ch380_agreements.json",
        "txcomptroller.ch312_abatements.json",
    ],
    "07-eia-860m.json": ["eia.860m.generators_planned.json"],
    "08-conferences-speaker.json": ["conferences.speaker.json"],
    "09-conferences-session.json": ["conferences.session.json"],
    "10-conferences-speaker-infocast.json": ["conferences.speaker.infocast.json"],
    # Gap-closing sources added 2026-08-08.
    "11-ercot-mora-resources.json": ["ercot.mora_resources.json"],
    "12-rrc.json": [
        "rrc.drilling_permits.json",
        "rrc.pipelines.json",
    ],
    "13-counties-agenda.json": ["counties.agenda_item.json"],
    # The "b" files are the tagged-positives complements (sample_tagged.py):
    # unbiased samples of ground-level sources are honestly 0-of-10 relevant,
    # so precision is additionally tested on the crawler-tagged subset.
    "13b-counties-agenda-tagged.json": ["counties.agenda_item.tagged.json"],
    "14-municipal-permits.json": ["municipal.permits_commercial.json"],
    "14b-municipal-permits-tagged.json": ["municipal.permits_commercial.tagged.json"],
    "15-sec-fts.json": ["sec.fts.fts_hits.json"],
    "16-oempress.json": ["oempress.press_release.json"],
}

TECH = {
    "solar_pv", "wind", "battery_storage", "gas_combined_cycle", "gas_turbine",
    "gas_engine", "gas_steam", "nuclear", "hydro", "geothermal", "biomass",
    "coal", "oil", "transmission", "gas_pipeline", "data_center",
    "industrial_load", "hybrid", "other", None,
}

# v3 enums.
COUNTERPARTY_ROLE = {"tdu", "utility", "local_government", "offtaker", "regulator",
                     "vendor", "epc", None}
SIGNAL_LEVEL = {"project", "company", None}
SIGNAL_SUBJECT = {"project", "zone", "agreement", "ordinance", "policy", None}
PARTICIPANT_ROLE = {"developer", "owner", "contractor", "epc", "vendor",
                    "offtaker", "utility", "law_firm", "other"}
DISPOSITION = {"approved", "denied", "tabled", "discussed", None}
ATTESTATION = {"row", "cohort"}
STAGE = {
    "concept_select", "fel1", "fel2_prefeed", "feed", "interconnection_agreement",
    "fid", "construction", "cod", "cancelled", "unknown",
}
CONF = {"high", "medium", "low"}
BAND = {"strong", "possible", "weak", "disqualified"}
SENIORITY = {"c_suite", "board", "vp", "director", "manager", "ic", "advisor", "other", None}
HEAT = {"hot", "warm", "cold"}
COMPANY_TYPE = {
    "developer", "ipp", "asset_owner", "regulated_utility", "state_owned",
    "major", "vendor", "epc_services", "advisory", "public_body",
}
# Sell-side or non-buying organisations: always disqualified, regardless of title.
NOT_BUYERS = {"vendor", "epc_services", "advisory", "public_body"}
# Build and own assets, but are not lean: cap at `possible`.
NOT_LEAN = NOT_BUYERS | {"regulated_utility", "state_owned", "major"}

# Values the model is asked to compose rather than copy.
PROSE = {
    "evidence", "rationale", "reject_reason", "reasons", "disqualifiers",
    "correction", "quote", "event_name", "canonical_name", "aliases",
}


# Dataset-level facts a prompt legitimately supplies from source knowledge
# rather than the record text: the Austin permits dataset is Austin-only, so
# city/county are properties of the dataset, not of any row. Grounding must not
# flag these — but the allowlist is per-result and per-value, so a prompt that
# starts emitting a *different* county still fails loudly.
SOURCE_FACTS = {
    "14-municipal-permits.json": {
        (("location", "city"), "Austin"),
        (("location", "county"), "Travis"),
    },
    "14b-municipal-permits-tagged.json": {
        (("location", "city"), "Austin"),
        (("location", "county"), "Travis"),
    },
}


def flatten(obj, out):
    """Collect every scalar in a nested structure as a lowercased string."""
    if isinstance(obj, dict):
        for v in obj.values():
            flatten(v, out)
    elif isinstance(obj, list):
        for v in obj:
            flatten(v, out)
    elif obj is not None:
        out.add(str(obj).lower())
    return out


def norm(s):
    """Loosen a string for grounding comparison: case, punctuation, corp suffixes."""
    s = str(s).lower()
    s = re.sub(r"\b(l\.?l\.?c\.?|l\.?p\.?|inc\.?|corp\.?|ltd\.?|co\.?)\b", " ", s)
    return re.sub(r"[^a-z0-9]+", " ", s).strip()


def grounded(value, haystack_norm):
    """True when value's text can be traced back into the source record."""
    v = norm(value)
    if not v or len(v) < 3:
        return True  # too short to judge; not evidence of a problem
    return any(v in h or h in v for h in haystack_norm)


def check(result_name, sample_names):
    rpath = RESULTS / result_name
    issues, notes = [], []
    if not rpath.exists():
        return None, ["result file missing — agent did not write it"], []

    try:
        results = json.loads(rpath.read_text())
    except json.JSONDecodeError as e:
        return None, [f"invalid JSON: {e}"], []

    sources = []
    for s in sample_names:
        sources += json.loads((SAMPLES / s).read_text())

    if len(results) != len(sources):
        issues.append(f"length mismatch: {len(results)} results vs {len(sources)} inputs")

    n_relevant = 0
    stages, bands, heats = {}, {}, {}
    ground_fail = []

    for i, res in enumerate(results):
        src = sources[i] if i < len(sources) else {}
        raw = flatten(src.get("payload", {}), set())
        hay = {norm(x) for x in raw}
        hay |= {norm(src.get("source_url", ""))}
        where = f"[{i}]"

        rejected = res.get("relevant") is False
        if not rejected:
            n_relevant += 1
        elif not res.get("reject_reason"):
            issues.append(f"{where} relevant=false with no reject_reason")

        # v2 contract: a rejected row is a thin four-key stub. It cannot carry a
        # stage, because the field does not exist on it. Three v1 runs diverged
        # here; one stamped `concept_select` on golf-cart retailers.
        if rejected:
            # v3: secondary_signals is the single sanctioned stub extension —
            # a rejected wrapper article may still evidence OTHER named
            # projects. Everything else stays banned.
            extra = set(res) - {"relevant", "reject_reason", "provenance", "secondary_signals"}
            if extra:
                issues.append(
                    f"{where} rejected row carries {sorted(extra)} — must be a thin stub"
                )
        else:
            stage = (res.get("stage") or {}).get("value")
            if "stage" in res:
                stages[stage] = stages.get(stage, 0) + 1
                if stage is None:
                    issues.append(f"{where} stage.value is null — not a ladder member")
                elif stage not in STAGE:
                    issues.append(f"{where} stage '{stage}' not in ladder")

        # Dates: YYYY-MM-DD or null, and never a sentinel. v3's
        # commercial_operation_year is the one integer in the block.
        for dk, dv in (res.get("dates") or {}).items():
            if dv is None:
                continue
            if dk == "commercial_operation_year":
                if not isinstance(dv, int) or not 1900 <= dv <= 2100:
                    issues.append(f"{where} dates.{dk} = {dv!r} — not a plausible year int")
                continue
            if not isinstance(dv, str) or not re.fullmatch(r"\d{4}-\d{2}-\d{2}", dv):
                issues.append(f"{where} dates.{dk} = {dv!r} — not YYYY-MM-DD")
            elif dv.startswith("0001-") or dv == "2078-12-31":
                issues.append(f"{where} dates.{dk} = {dv!r} — sentinel must be null")

        # Empty strings are never valid; the schema mandates null.
        def empties(node, path=""):
            if isinstance(node, dict):
                for k, v in node.items():
                    empties(v, f"{path}.{k}" if path else k)
            elif isinstance(node, str):
                if node == "":
                    issues.append(f"{where} {path} is an empty string — must be null")
                elif node != node.strip() or "\u00a0" in node or "\u202f" in node:
                    issues.append(
                        f"{where} {path} = {node!r} has untrimmed or non-breaking whitespace"
                    )

        empties(res)
        conf = (res.get("stage") or {}).get("confidence")
        if conf and conf not in CONF:
            issues.append(f"{where} confidence '{conf}' invalid")

        tech = (res.get("asset") or {}).get("technology")
        if "asset" in res and tech not in TECH:
            issues.append(f"{where} technology '{tech}' not in enum")

        # v3 enums and structures.
        if (res.get("project") or {}).get("counterparty_role") not in COUNTERPARTY_ROLE:
            issues.append(f"{where} counterparty_role invalid")
        sig = res.get("signal") or {}
        if sig.get("level") not in SIGNAL_LEVEL or sig.get("subject") not in SIGNAL_SUBJECT:
            issues.append(f"{where} signal block invalid: {sig!r}")
        for p in (res.get("project") or {}).get("participants") or []:
            if not isinstance(p, dict) or not p.get("name") or p.get("role") not in PARTICIPANT_ROLE:
                issues.append(f"{where} participant invalid: {p!r}")
        delib = res.get("deliberation")
        if delib is not None and (
            not isinstance(delib, dict) or delib.get("disposition") not in DISPOSITION
        ):
            issues.append(f"{where} deliberation invalid: {delib!r}")
        st = res.get("stage") or {}
        if st.get("attested_milestones"):
            if st.get("attestation_level") not in ATTESTATION:
                issues.append(
                    f"{where} attested_milestones without a valid attestation_level"
                )
        val = (res.get("asset") or {}).get("declared_value_usd")
        if val is not None and (not isinstance(val, (int, float)) or val in (0, 1)):
            issues.append(f"{where} declared_value_usd = {val!r} — placeholder must be null")
        for j, ss in enumerate(res.get("secondary_signals") or []):
            if not isinstance(ss, dict) or not ss.get("name") or not ss.get("quote"):
                issues.append(f"{where} secondary_signals[{j}] lacks name/quote")
                continue
            if ss.get("stage") is not None and ss["stage"] not in STAGE:
                issues.append(f"{where} secondary_signals[{j}] stage '{ss['stage']}' not in ladder")
            if not grounded(ss["quote"], hay):
                ground_fail.append(f"{where} secondary_signals[{j}].quote")
            if not grounded(ss["name"], hay):
                ground_fail.append(f"{where} secondary_signals[{j}].name = {ss['name']!r}")

        # v3: tags drawn from a shared panel title describe the panel, not the
        # person, so downstream must be able to tell them apart.
        spk = res.get("speaking") or {}
        if spk and spk.get("topic_tags_basis") not in {"bio", "sessions", "none"}:
            issues.append(
                f"{where} speaking.topic_tags_basis '{spk.get('topic_tags_basis')}' invalid"
            )
        if spk and spk.get("role") not in {"speaker", "moderator", None}:
            issues.append(f"{where} speaking.role '{spk.get('role')}' invalid")

        icp = res.get("icp") or {}
        if icp:
            band = icp.get("band")
            bands[band] = bands.get(band, 0) + 1
            if band not in BAND:
                issues.append(f"{where} icp band '{band}' invalid")
            # v2: outside knowledge is admissible only when recorded.
            if icp.get("company_type") not in COMPANY_TYPE:
                issues.append(f"{where} icp.company_type '{icp.get('company_type')}' invalid")
            if icp.get("company_type_basis") not in {"bio", "company_name", "title", "world_knowledge"}:
                issues.append(
                    f"{where} icp.company_type_basis '{icp.get('company_type_basis')}' invalid"
                )
            # The band must follow mechanically from company_type.
            ct = icp.get("company_type")
            conf_ct = icp.get("company_type_confidence")
            # A low-confidence classification is capped at `possible`; where the
            # `possible` row's own conditions do not hold (a vendor is not in its
            # enum), the fallthrough is `weak`. So a low-confidence non-buyer may
            # legitimately be `weak` rather than `disqualified`.
            if ct in NOT_BUYERS and band != "disqualified":
                if not (conf_ct == "low" and band == "weak"):
                    issues.append(
                        f"{where} company_type '{ct}' must band as disqualified, got '{band}'"
                    )
            if ct in NOT_LEAN and band == "strong":
                issues.append(f"{where} company_type '{ct}' is not lean — cannot be strong")
            conf = icp.get("company_type_confidence")
            if conf not in {"high", "medium", "low"}:
                issues.append(f"{where} icp.company_type_confidence '{conf}' invalid")
            # An unhedged memory lookup must not produce a verdict at either extreme.
            elif conf == "low" and band in {"strong", "disqualified"}:
                issues.append(
                    f"{where} company_type_confidence=low caps the band at 'possible', got '{band}'"
                )
        person = res.get("person") or {}
        if person and person.get("seniority") not in SENIORITY:
            issues.append(f"{where} seniority '{person.get('seniority')}' invalid")

        topic = res.get("topic") or {}
        if topic:
            heat = topic.get("heat")
            heats[heat] = heats.get(heat, 0) + 1
            if heat not in HEAT:
                issues.append(f"{where} heat '{heat}' invalid")

        # Grounding on copied fields.
        for path in (
            ("project", "developer"), ("project", "counterparty"),
            ("location", "county"), ("location", "city"),
            ("location", "street_address"),
            ("person", "full_name"), ("person", "job_title"), ("person", "company"),
            ("session", "title"), ("session", "room"),
        ):
            node = res
            for k in path:
                node = (node or {}).get(k) if isinstance(node, dict) else None
            if isinstance(node, str) and node and not grounded(node, hay):
                if (path, node) in SOURCE_FACTS.get(result_name, set()):
                    continue
                ground_fail.append(f"{where} {'.'.join(path)} = {node!r}")

        for numeric in (("asset", "capacity_mw"),):
            node = res
            for k in numeric:
                node = (node or {}).get(k) if isinstance(node, dict) else None
            if node is not None:
                # Compare against the RAW scalars, not the normalised ones:
                # norm() strips the decimal point, so 203.1 would never match.
                # Exact match covers sources where capacity is its own field.
                # The regex covers numbers embedded in prose ("1.7 MW roof top
                # PV..."), still guarded against digit-run substrings so 20
                # never grounds against 2019 or 5.5 against 15.5.
                num, numf = str(node), str(float(node))
                pat = re.compile(rf"(?<![\d.]){re.escape(num)}(?![\d])")
                if not any(num == r or numf == r or pat.search(r) for r in raw):
                    ground_fail.append(f"{where} asset.capacity_mw = {node}")

    stats = {
        "records": len(results),
        "relevant": n_relevant,
        "stages": dict(sorted(stages.items(), key=lambda kv: -kv[1])),
        "bands": dict(sorted(bands.items(), key=lambda kv: -kv[1])),
        "heats": dict(sorted(heats.items(), key=lambda kv: -kv[1])),
    }
    return stats, issues, ground_fail


def main():
    report = {}
    print(f"{'result':<42} {'recs':>5} {'rel':>4} {'issues':>7} {'ungrounded':>11}")
    print("-" * 74)
    for result_name, sample_names in PAIRS.items():
        stats, issues, ground = check(result_name, sample_names)
        report[result_name] = {"stats": stats, "issues": issues, "ungrounded": ground}
        if stats is None:
            print(f"{result_name:<42} {'-':>5} {'-':>4} {'FAIL':>7} {'-':>11}")
            for x in issues:
                print(f"    ! {x}")
            continue
        print(
            f"{result_name:<42} {stats['records']:>5} {stats['relevant']:>4} "
            f"{len(issues):>7} {len(ground):>11}"
        )
        for x in issues[:6]:
            print(f"    ! {x}")
        for x in ground[:6]:
            print(f"    ~ ungrounded: {x}")

    (BASE / "validation.json").write_text(json.dumps(report, indent=1))
    print("\nwrote validation.json")
    return 0


if __name__ == "__main__":
    sys.exit(main())
