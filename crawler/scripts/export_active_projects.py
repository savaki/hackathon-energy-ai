#!/usr/bin/env python3
"""Build a compact, evidence-preserving export of plausibly active projects.

The crawler stores source observations rather than canonical projects. This
script applies transparent, source-specific activity and relevance rules and
emits candidate signals for downstream entity resolution. It never deletes or
changes the source crawl.
"""

from __future__ import annotations

import argparse
import csv
import gzip
import json
import re
from collections import Counter
from datetime import date, datetime
from pathlib import Path
from typing import Any, Iterable


IN_SCOPE = {
    ("eia.860m", "generators_planned"),
    ("ercot", "gis_large_gen"),
    ("ercot", "gis_small_gen"),
    ("ercot", "gis_commissioning"),
    ("ercot", "gis_change"),
    ("ercot", "mora_resources"),
    ("ferc", "form556_facility"),
    ("municipal", "permits_commercial"),
    ("oempress", "press_release"),
    ("puct", "daily_filing"),
    ("puct", "interconnection_agreement"),
    ("rrc", "drilling_permits"),
    ("tceq", "permit_search"),
    ("txcomptroller", "ch312_abatements"),
    ("txcomptroller", "ch380_agreements"),
    ("txcomptroller", "jeti_agreements"),
    ("counties", "agenda_item"),
}

PROJECT_TERMS = re.compile(
    r"\b(interconnection|generation|generator|power plant|power station|"
    r"energy center|energy storage|battery energy storage|bess|solar farm|"
    r"wind farm|data cent(?:er|re)|large load|substation|transmission service|"
    r"peaking facility|hydrogen|lng)\b",
    re.IGNORECASE,
)
DAILY_NOISE = re.compile(
    r"\b(registration|renewal|broker|retail electric provider|certificate|"
    r"comments?|statement of position|objection|response to|memo|questions?|"
    r"notice of participation)\b",
    re.IGNORECASE,
)
OEM_PROJECT_TERMS = re.compile(
    r"\b(order|ordered|contract|award|selected|selects|deliver|supply|"
    r"construction|build|project|plant|wind farm|solar farm|substation|"
    r"grid hub|deployment|moderniz(?:e|es|ation)|pumped storage)\b",
    re.IGNORECASE,
)
TCEQ_PROJECT_TERMS = re.compile(
    r"\b(energy cent(?:er|re)|power plant|power station|electric plant|"
    r"peaking facility|battery energy storage|bess|data cent(?:er|re)|"
    r"solar farm|wind farm|hydrogen|lng|substation)\b",
    re.IGNORECASE,
)


def parse_args() -> argparse.Namespace:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "records_root",
        type=Path,
        help="Crawler records root, for example fetch-.../data/records",
    )
    parser.add_argument(
        "output_dir",
        type=Path,
        help="Directory to receive candidates.jsonl.gz, CSV, and manifest",
    )
    parser.add_argument(
        "--as-of",
        type=date.fromisoformat,
        default=date.today(),
        help="Activity cutoff date in YYYY-MM-DD form (default: today)",
    )
    return parser.parse_args()


def iter_dataset_files(records_root: Path, source: str, dataset: str) -> list[Path]:
    return sorted((records_root / source / dataset).glob("dt=*/*.jsonl.gz"))


def iter_records(files: Iterable[Path]) -> Iterable[dict[str, Any]]:
    for path in files:
        with gzip.open(path, "rt", encoding="utf-8") as handle:
            for line_number, line in enumerate(handle, 1):
                try:
                    yield json.loads(line)
                except json.JSONDecodeError as exc:
                    raise ValueError(f"invalid JSON in {path}:{line_number}: {exc}") from exc


def text(*values: Any) -> str:
    return " ".join(str(value) for value in values if value not in (None, ""))


def parse_us_date(value: Any) -> date | None:
    if not value:
        return None
    raw = str(value).strip()
    for fmt in ("%Y-%m-%d", "%m/%d/%Y", "%Y-%m-%dT%H:%M:%SZ"):
        try:
            return datetime.strptime(raw[:20], fmt).date()
        except ValueError:
            pass
    return None


def docket_year(docket: Any, century: int = 2000) -> int | None:
    match = re.search(r"QF(\d{2})", str(docket or ""), re.IGNORECASE)
    return century + int(match.group(1)) if match else None


def puct_date(payload: dict[str, Any]) -> date | None:
    filing = payload.get("filing") or {}
    return parse_us_date(
        payload.get("date_filed") or payload.get("file_stamp") or filing.get("file_stamp")
    )


def latest_periods(records_root: Path) -> dict[tuple[str, str], str]:
    keys = {
        ("ercot", "gis_large_gen"),
        ("ercot", "gis_small_gen"),
        ("ercot", "gis_commissioning"),
        ("ercot", "gis_change"),
        ("ercot", "mora_resources"),
    }
    result: dict[tuple[str, str], str] = {}
    for source, dataset in keys:
        periods: list[str] = []
        for record in iter_records(iter_dataset_files(records_root, source, dataset)):
            payload = record.get("payload") or {}
            period = (
                (payload.get("edition") or {}).get("period")
                or payload.get("to_period")
            )
            if period:
                periods.append(str(period))
        if periods:
            result[(source, dataset)] = max(periods)
    return result


def classify(
    record: dict[str, Any],
    as_of: date,
    latest: dict[tuple[str, str], str],
) -> tuple[str, str, str] | None:
    """Return confidence, basis, and activity date, or None to reject."""
    source = str(record.get("source") or "")
    dataset = str(record.get("dataset") or "")
    payload = record.get("payload") or {}
    recent_year = as_of.year - 2

    if (source, dataset) == ("eia.860m", "generators_planned"):
        return "high", "latest EIA planned-generator snapshot", str(payload.get("report_month") or "")

    if source == "ercot" and dataset in {"gis_large_gen", "gis_small_gen"}:
        period = str((payload.get("edition") or {}).get("period") or "")
        if period == latest.get((source, dataset)):
            return "high", "present in latest ERCOT GIS queue snapshot", period
        return None

    if (source, dataset) == ("ercot", "gis_commissioning"):
        period = str((payload.get("edition") or {}).get("period") or "")
        if period == latest.get((source, dataset)):
            return "high", "commissioning or commercial-operation event in latest ERCOT GIS snapshot", str(payload.get("event_date") or period)
        return None

    if (source, dataset) == ("ercot", "gis_change"):
        period = str(payload.get("to_period") or "")
        if period == latest.get((source, dataset)) and payload.get("class") != "vanished":
            return "medium", "non-removal change in latest ERCOT GIS comparison", period
        return None

    if (source, dataset) == ("ercot", "mora_resources"):
        edition = payload.get("edition") or {}
        period = str(edition.get("period") or "")
        section = str(payload.get("section") or "")
        if period != latest.get((source, dataset)):
            return None
        if section.startswith("Planned ") or "Synchronized but not Approved" in section:
            return "high", "latest MORA planned or pre-commercial resource", period
        return None

    if (source, dataset) == ("ferc", "form556_facility"):
        year = docket_year(payload.get("docket_number"))
        if year is not None and recent_year <= year <= as_of.year:
            return "medium", "recent Form 556 filing; lifecycle is not independently confirmed", str(year)
        return None

    if (source, dataset) == ("municipal", "permits_commercial"):
        status = str(payload.get("status") or "").casefold()
        tags = (payload.get("energy") or {}).get("tags") or []
        if tags and status in {"active", "pending", "pending permit", "on hold"}:
            return "medium", "open municipal permit with deterministic energy-equipment tags", str(payload.get("applied_date") or "")
        return None

    if (source, dataset) == ("oempress", "press_release"):
        published = parse_us_date(payload.get("published_at"))
        title = str(payload.get("title") or "")
        if published and published.year >= recent_year and OEM_PROJECT_TERMS.search(title):
            return "medium", "recent OEM release with project/order language", published.isoformat()
        return None

    if (source, dataset) == ("puct", "interconnection_agreement"):
        filed = puct_date(payload)
        if filed and filed.year >= recent_year:
            return "high", "interconnection agreement filed or amended in the last three calendar years", filed.isoformat()
        return None

    if (source, dataset) == ("puct", "daily_filing"):
        filed = puct_date(payload)
        description = text(payload.get("filing_description"), payload.get("filing_party"))
        if (
            filed
            and filed.year >= recent_year
            and PROJECT_TERMS.search(description)
            and not DAILY_NOISE.search(description)
        ):
            return "medium", "recent daily PUCT filing with project-specific language", filed.isoformat()
        return None

    if (source, dataset) == ("rrc", "drilling_permits"):
        expires = parse_us_date(payload.get("expired"))
        if str(payload.get("status") or "").upper() == "A" and (not expires or expires >= as_of):
            return "low", "approved RRC drilling permit that has not expired", str(payload.get("issued") or "")
        return None

    if (source, dataset) == ("tceq", "permit_search"):
        combined = text(
            payload.get("issue_to_name"),
            payload.get("re_name"),
            payload.get("ai_permitted_name"),
            payload.get("naics_desc"),
        )
        naics = str(payload.get("naics_code") or "")
        relevant = naics.startswith("2211") or naics == "518210" or bool(TCEQ_PROJECT_TERMS.search(combined))
        if payload.get("status_code") == "NEW APPLICATION" and relevant:
            return "medium", "new TCEQ application classified as power, storage, LNG, hydrogen, or data-center related", str(payload.get("affiliation_begin_date") or "")
        return None

    if source == "txcomptroller" and dataset in {"ch312_abatements", "ch380_agreements"}:
        status = str(payload.get("status") or "").casefold()
        project_type = str((payload.get("project_type_hint") or {}).get("type") or "")
        expires = parse_us_date(payload.get("expiration_date"))
        if (
            status in {"active", "pending"}
            and project_type in {"generation", "data_center", "manufacturing"}
            and (not expires or expires >= as_of)
        ):
            return "medium", "unexpired economic-development record with relevant project-type hint", str(payload.get("effective_date") or payload.get("submission_date") or "")
        return None

    if (source, dataset) == ("txcomptroller", "jeti_agreements"):
        return "medium", "JETI application or agreement for eligible energy, infrastructure, or advanced-manufacturing project", str(record.get("observed_at") or "")

    if (source, dataset) == ("counties", "agenda_item"):
        signals = (payload.get("energy_signals") or {}).get("signals") or []
        if signals:
            return "low", "recent public-agenda item carrying an economic-development or energy signal", str(payload.get("meeting_date") or "")
        return None

    return None


def project_fields(record: dict[str, Any]) -> dict[str, Any]:
    source = str(record.get("source") or "")
    dataset = str(record.get("dataset") or "")
    payload = record.get("payload") or {}
    filing = payload.get("filing") or {}
    agreement = payload.get("agreement") or {}
    edition = payload.get("edition") or {}
    project_name = (
        payload.get("project_name")
        or payload.get("plant_name")
        or payload.get("facility_name")
        or payload.get("unit_name")
        or payload.get("re_name")
        or payload.get("lease_name")
        or agreement.get("generator")
        or payload.get("applicant_name")
        or payload.get("entity_name")
        or payload.get("filing_description")
        or filing.get("filing_description")
        or payload.get("title")
    )
    company = (
        payload.get("interconnecting_entity")
        or payload.get("entity_name")
        or payload.get("applicant_name")
        or payload.get("issue_to_name")
        or payload.get("operator_name")
        or payload.get("filing_party")
        or filing.get("party")
        or agreement.get("tdu")
        or payload.get("publisher")
    )
    status = (
        payload.get("status_text")
        or payload.get("study_phase")
        or payload.get("category")
        or payload.get("section")
        or payload.get("status")
        or payload.get("status_code")
        or payload.get("class")
        or payload.get("item_type")
        or filing.get("item_type")
    )
    capacity = payload.get("capacity_mw")
    if capacity is None:
        capacity = payload.get("nameplate_capacity_mw")
    if capacity is None:
        capacity = payload.get("max_net_power_capacity_mw")
    if capacity is None:
        capacity = payload.get("installed_mw")
    return {
        "source": source,
        "dataset": dataset,
        "record_id": record.get("record_id"),
        "project_name": project_name,
        "company": company,
        "state": payload.get("plant_state") or payload.get("facility_state") or payload.get("state"),
        "county": payload.get("county") or payload.get("facility_county"),
        "capacity_mw": capacity,
        "technology": payload.get("technology") or payload.get("fuel") or payload.get("naics_desc"),
        "status": status,
        "source_url": record.get("source_url"),
        "observed_at": record.get("observed_at"),
        "edition": edition.get("period"),
    }


def write_readme(
    output_dir: Path,
    as_of: date,
    kept: int,
    counts: Counter[tuple[str, str]],
) -> None:
    table = "\n".join(
        f"| `{source}` | `{dataset}` | {count:,} |"
        for (source, dataset), count in sorted(counts.items())
    )
    body = f"""# Plausibly active project candidate export

Generated as of **{as_of.isoformat()}** from the completed crawl. The export contains
**{kept:,} source observations**. These are candidate signals, not {kept:,} unique
projects: the same project can occur in multiple sources or filings.

| Source | Dataset | Retained observations |
|---|---|---:|
{table}

## Files

- `candidates.jsonl.gz` preserves each complete crawler record and adds an
  `active_candidate` selection block.
- `candidate-index.csv` is a flattened index for quick spreadsheet/database use.
- `manifest.json` records counts, cutoffs, latest ERCOT editions, and exclusions.

## Selection approach

The filter is intentionally permissive: it retains current planning/queue snapshots,
planned or pre-commercial resources, recent federal and state filings, open tagged
permits, recent interconnection agreements, unexpired incentives, and approved
unexpired drilling permits. It excludes explicit cancellations/removals, old source
snapshots, expired/final/withdrawn permits, and non-project inventories.

Recent means the current and prior two calendar years. FERC Form 556 is only a recent
filing signal and does not prove that a facility is currently under development. Low
confidence rows (RRC and public agendas) are leads that need corroboration.

## Deliberately excluded context

RRC pipeline segments, FERC company/ownership records, operational MORA inventory,
MORA aggregate forecasts, ERCOT inactive/cancellation rows, finalized municipal
permits, conferences, and historical Comptroller valuation/zone rows remain in the
full crawl but are omitted here. They can be joined back after a project is identified.
"""
    (output_dir / "README.md").write_text(body, encoding="utf-8")


def main() -> int:
    args = parse_args()
    records_root = args.records_root.resolve()
    output_dir = args.output_dir.resolve()
    if not records_root.is_dir():
        raise SystemExit(f"records root does not exist: {records_root}")
    output_dir.mkdir(parents=True, exist_ok=True)

    latest = latest_periods(records_root)
    scanned: Counter[tuple[str, str]] = Counter()
    retained: Counter[tuple[str, str]] = Counter()
    rejected: Counter[tuple[str, str]] = Counter()
    confidence_counts: Counter[str] = Counter()
    seen: set[str] = set()
    duplicate_count = 0

    json_path = output_dir / "candidates.jsonl.gz"
    csv_path = output_dir / "candidate-index.csv"
    csv_fields = [
        "source", "dataset", "record_id", "project_name", "company", "state",
        "county", "capacity_mw", "technology", "status", "activity_date",
        "activity_confidence", "selection_basis", "source_url", "observed_at", "edition",
    ]

    with gzip.open(json_path, "wt", encoding="utf-8") as json_handle, csv_path.open(
        "w", encoding="utf-8", newline=""
    ) as csv_handle:
        writer = csv.DictWriter(csv_handle, fieldnames=csv_fields)
        writer.writeheader()
        for source, dataset in sorted(IN_SCOPE):
            key = (source, dataset)
            for record in iter_records(iter_dataset_files(records_root, source, dataset)):
                scanned[key] += 1
                classification = classify(record, args.as_of, latest)
                if classification is None:
                    rejected[key] += 1
                    continue
                record_id = str(record.get("record_id") or "")
                unique_key = f"{source}\0{dataset}\0{record_id}"
                if unique_key in seen:
                    duplicate_count += 1
                    continue
                seen.add(unique_key)
                confidence, basis, activity_date = classification
                candidate = project_fields(record)
                selection = {
                    "as_of": args.as_of.isoformat(),
                    "activity_confidence": confidence,
                    "selection_basis": basis,
                    "activity_date": activity_date,
                }
                output_record = dict(record)
                output_record["active_candidate"] = selection
                json_handle.write(json.dumps(output_record, separators=(",", ":"), ensure_ascii=False) + "\n")
                writer.writerow(
                    {
                        **candidate,
                        "activity_date": activity_date,
                        "activity_confidence": confidence,
                        "selection_basis": basis,
                    }
                )
                retained[key] += 1
                confidence_counts[confidence] += 1

    kept = sum(retained.values())
    manifest = {
        "generated_at": datetime.now().astimezone().isoformat(timespec="seconds"),
        "as_of": args.as_of.isoformat(),
        "records_root": str(records_root),
        "record_semantics": "source observations; not deduplicated canonical projects",
        "recent_calendar_year_cutoff": args.as_of.year - 2,
        "latest_ercot_periods": {f"{s}/{d}": p for (s, d), p in sorted(latest.items())},
        "totals": {
            "scanned_in_scope": sum(scanned.values()),
            "retained": kept,
            "rejected": sum(rejected.values()),
            "duplicates_suppressed": duplicate_count,
        },
        "confidence_counts": dict(sorted(confidence_counts.items())),
        "retained_by_dataset": {
            f"{s}/{d}": retained[(s, d)] for s, d in sorted(IN_SCOPE)
        },
        "scanned_by_dataset": {
            f"{s}/{d}": scanned[(s, d)] for s, d in sorted(IN_SCOPE)
        },
        "excluded_dataset_families": [
            "conferences/*",
            "ercot/gis_inactive",
            "ercot/gis_cancellation",
            "ercot/mora_capacity",
            "ercot/mora_outlook",
            "ercot/mora_prrm",
            "ferc/company",
            "ferc/ownership_edge",
            "puct/docket_filing (policy/procedural context; parsed interconnection agreements retained separately)",
            "rrc/pipelines",
            "txcomptroller/ch312_post_abatement_valuations",
            "txcomptroller/ch312_reinvestment_zones",
        ],
    }
    (output_dir / "manifest.json").write_text(
        json.dumps(manifest, indent=2, sort_keys=True) + "\n", encoding="utf-8"
    )
    write_readme(output_dir, args.as_of, kept, retained)
    print(json.dumps(manifest["totals"], sort_keys=True))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
