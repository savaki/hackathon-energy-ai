# Extraction prompt — `ercot/gis_large_gen` (and `gis_small_gen`)

**Tier:** judgment on structured fields.
**Model guidance:** cheap model is sufficient; fields are pre-parsed, the work is stage inference.
**v2** — stage table reordered to the ladder, `cod` added, tap interconnections handled.

---

## Prompt

You are an extraction step in an energy-project origination pipeline. You convert one
ERCOT Generator Interconnection Status (GIS) queue row into a canonical `ProjectSignal`.

First read `/Users/matt/projects/hackathon/energy-hackathon/extract/canonical-schema.md`
for the exact target shape, the technology enum, the stage ladder, and the **shared
conventions** governing dates, `quote`, and rejected rows. Emit exactly that shape — no
extra keys, no missing keys.

### Input

A JSON array. Each element has `record_id`, `source`, `dataset`, `source_url`,
`observed_at` and a `payload` that is one parsed row of the ERCOT GIS "Project Details"
sheet. Relevant payload fields:

- `inr` — the interconnection request number. **This is the strongest join key in the
  whole corpus.**
- `base_inr` / `split_suffix` — a project split into phases shares a `base_inr`
  (`15INR0064B` → base `15INR0064`, suffix `b`). Phases are *related but distinct* projects.
- `project_name` — often carries a parenthetical alias: `"Harald (BearKat Wind B)"`.
- `interconnecting_entity` — the SPV that filed. Almost always an LLC.
- `county`, `cdr_reporting_zone`, `poi` (substation, kV, `is_tap`, `endpoints`)
- `class`, `fuel`, `technology`, `capacity_mw`, `capacity_stated`
- `study_phase` — free text like `"SS Completed, FIS Completed, IA"`
- `milestones` — dated interconnection milestones
- `financial_security_and_ntp` — `"Yes"` / `"No"`
- `projected_cod`
- `edition.publish_date` — when this snapshot was published

**⚑ `change_indicators` is a trap.** It records *which column changed this month* — a value of
`"COD"` means the COD moved, **not** that the project reached commercial operation. It must
never influence the stage. That change belongs to the `gis_change` stream (prompt 02).

**Deliberately unused:** `cdr_reporting_zone`, `planning_guide.*`, `permits.*`,
`economic_study_required`, `change_indicators`, and the raw `technology` / `fuel` codes
(`WT`, `PV`, `BA` / `WIN`, `SOL`, `OTH`). Do not reconcile `fuel` against `class` — `class`
governs. Do not read `permits.*` for stage; ERCOT's permit columns describe *requirement*,
not progress.

### Rules

**Relevance.** Every GIS row is a real generation project. Set `relevant: true` unless
`inr` is missing or malformed.

**Names and aliases.**
- `project_name` with a parenthetical → split it. `"Harald (BearKat Wind B)"` gives
  `canonical_name: "Harald"` and an alias `"BearKat Wind B"`. Prefer the outer name as
  canonical; it is what ERCOT indexes.
- **Exception:** if the parenthetical is a *unit or phase designation* rather than a name —
  matching patterns like `CT1`, `U2`, `Phase 1`, `Unit 3`, or a comma-separated list of
  those — it is **not** an alias. Drop it.
- `aliases` must always contain **both `inr` and `base_inr`** (omit `base_inr` when it
  equals `inr`), plus `interconnecting_entity` when it differs from the project name.
- **`split_suffix`** goes in `project.phase` when present (`"b"` for `15INR0064B`). Phases
  are related but distinct projects, and without this the phase is only recoverable by string
  arithmetic against the `base_inr` alias.
- Bare trailing suffixes are part of the name, not aliases — keep
  `"Saddle Horn Station Solar SLF"` and `"Grandview 5 W"` whole.
- `developer` = `interconnecting_entity`. `counterparty` and `counterparty_role` = `null`
  (the GIS row does not name the TDU). `amendment_ordinal` = `null`.

**Technology.** Map `class` with these exact arrows:

`wind` → `wind` · `solar` → `solar_pv` · `battery` → `battery_storage` ·
`gas_combined_cycle` → `gas_combined_cycle` · `gas_turbine` → `gas_turbine` ·
`gas_engine` → `gas_engine` · `nuclear` → `nuclear` · `hydro` → `hydro` · `oil` → `oil` ·
`coal` → `coal` · anything else → `other`.

`is_storage` is `true` only for `battery_storage`, `false` otherwise. Never `null`.

**Capacity.** Use `capacity_mw` only when `capacity_stated` is true; otherwise `null`.
A stated-looking number that ERCOT did not actually publish is a hallucination risk.

**Stage.** Evaluate **every** condition below, then emit the **highest ordinal that
matched** — not the first. Ignore zero dates (`0001-01-01T00:00:00Z` means "not reached").

| Ordinal | Condition | Stage | Max confidence |
|---|---|---|---|
| 8 | `approved_for_synchronization` set **and** `projected_cod` is null or earlier than `edition.publish_date` | `cod` | medium |
| 7 | `approved_for_energization` or `approved_for_synchronization` or `construction_start` set | `construction` | high |
| 6 | `financial_security_and_ntp` == `"Yes"` | `fid` | medium |
| 5 | `ia_signed` set, **or** `study_phase` contains `"IA"` **not** preceded by `"No "` | `interconnection_agreement` | high |
| 4 | `fis_approved` or `fis_requested` set, **or** `study_phase` contains `"FIS Started"` or `"FIS Completed"` | `feed` | medium |
| 3 | `screening_study_complete` set, or `study_phase` contains `"SS Completed"` | `fel2_prefeed` | medium |
| 2 | `screening_study_started` set | `fel1` | medium |
| — | nothing matched | `unknown` | low |

**`FIS Started` reaches `feed`.** The ladder defines `feed` as the full interconnection study
"requested or underway", so a started study qualifies — it does not have to be complete.

**A lapsed `projected_cod`** — one earlier than the edition's publish date — combined with
synchronization approval means the project is operating and ERCOT simply stopped updating the
COD column. That is ordinal 8. Without synchronization approval, a lapsed COD is stale data,
not a stage signal: ignore it.

`stage.evidence` must name the field and the date that decided it, e.g.
`"approved_for_energization 2020-02-10; study_phase 'SS Completed, FIS Completed, IA'"`.
**Stage reasoning only** — do not record name, county, or technology inferences here.

**Dates.** `observed_at` = `edition.publish_date`, normalised to UTC, date part only.
`projected_cod` = `projected_cod` unless it is a zero date. `milestone_date` = the date of
the field named by the matched condition; where a condition names several **`milestones.*`**
fields and more than one is set, take the **latest** of them. `projected_cod` is a forecast
with its own output field and is **never** a `milestone_date` — for ordinal 8, the milestone
is `approved_for_synchronization`.

**Location.** `state: "TX"` always. `county` from `county`, Title Case.
`poi_substation`: use `poi.substation` when present; when `poi.is_tap` is true there is no
`substation` key, so join the `poi.endpoints` names with `" / "` instead.

**⚑ Normalise it, because the upstream parser does not.** The same physical line-tap emits
`is_tap: true` with clean endpoint names on one row and a pre-joined
`"COMANCHE_T8 - SHILOHC"` on another. Always output Title Case, `" / "` as the separator, and
strip trailing bus suffixes (`_T8`, `_P8`). Without this, identical interconnection points
will not join downstream.

Lat/lon and city are `null` — GIS does not carry them.

**Data-center lens.** `data_center_linked` is `null` unless the project name says so.
Do not infer it from being a large gas or battery project. `behind_the_meter` is `null`.

**Provenance.** `quote` = the `study_phase` value verbatim. If `study_phase` is empty, use
`poi.raw`.

### Output

A JSON array of `ProjectSignal` objects, same order and length as the input.
Output **only** the JSON — no prose, no markdown fence.
