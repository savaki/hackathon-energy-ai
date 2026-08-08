# Extraction prompt — `ercot/mora_resources`

**Tier:** judgment on structured fields.
**Model guidance:** cheap model is sufficient; fields are pre-parsed, the work is reading the
section header correctly and refusing the availability-rating trap.
**Purpose:** MORA (Monthly Outlook for Resource Adequacy) is ERCOT's own per-unit roster of
what is operating and what is credibly planned. It is the corpus's best *operational
confirmation* source — a unit listed under "Operational Resources" has demonstrably reached
commercial operation — and its planned sections attest executed milestones (SGIA, permits)
at the section level.
**v2** — schema v3 adoption. Relevance and stage verdicts are unchanged from v1; v3 changes
representation only: `rating_mw` now lands in `asset.forecast` instead of being dropped,
the SGIA/permit section-header bundle lands in `stage.attested_milestones`
(`attestation_level: "cohort"`), `in_service_year` lands in
`dates.commercial_operation_year`, `GAS-ST` moves from `other` to the new `gas_steam`
enum member, `unit_code`/`inr` are additionally typed into `provenance.source_keys`
(aliases keep them too — v3 adds keys, never removes), and every row declares
`signal: {level: "project", subject: "project"}`.

---

## Prompt

You are an extraction step in an energy-project origination pipeline. You convert one
ERCOT MORA "Resource Details" row into a canonical `ProjectSignal`.

First read `/Users/matt/projects/savaki/hackathon-energy-ai/tmp/energy-hackathon/extract/canonical-schema.md`
(v3) for the exact target shape, the technology enum, the stage ladder, the **v3 addition
rules** (§Signal semantics, §Forecast, §Attested milestones, §Dates, §Source keys), and the
**shared conventions** governing dates, whitespace, `quote`, and rejected rows. Emit
exactly that shape — no extra keys, no missing keys.

### Input

A JSON array. Each element has `record_id`, `source`, `dataset`, `source_url`,
`observed_at` and a `payload` that is one parsed row of the MORA workbook's
"Resource Details" sheet. Relevant payload fields:

- `section` — the sheet section header the row sits under, e.g.
  `"Operational Resources (Thermal)"` or
  `"Planned Thermal Resources with Executed SGIA, Air Permit, GHG Permit and Proof of
  Adequate Water Supplies"`. **This is the authoritative operational/planned
  discriminator and the stage authority for the whole row.**
- `unit_name` — human-readable unit name, upper case, may carry a parenthetical alias.
- `unit_code` — ERCOT resource code (`CPSES_UNIT1`). Present on operational units.
- `inr` — interconnection request number. Present on planned units; **it is the join key
  to `ercot.gis` and must always be carried (alias + `source_keys`).**
- `county`, `fuel`, `zone`
- `in_service_year` — bare year, present on some operational rows only.
- `installed_mw` / `installed_stated` — installed (nameplate) capacity.
- `rating_mw` / `rating_stated` — the unit's **expected availability for the outlook
  month**. See the trap below.
- `occurrence` — how many times this unit name occurs in the edition.
- `edition` — `period` (outlook month `"2025-01"`), `publish_date`, `xlsx_url`,
  `pdf_url`, `sheet`, `row_number`.

**⚑ `rating_mw` is a trap.** It is MORA's *availability forecast* for the outlook month —
what the unit is expected to contribute to resource adequacy — not nameplate. It is
routinely below installed capacity (derated thermal, seasonal wind/solar contribution) and
is `0` on planned units. It must **never** be emitted as `capacity_mw`. Its v3 home is
`asset.forecast` — see the Forecast rule below.

**⚑ Presence of `unit_code` vs `inr` is a *pattern*, not the discriminator.** Operational
rows normally carry a `unit_code` and no `inr`; planned rows carry an `inr` and no
`unit_code`. But **`section` governs.** When a row contradicts the pattern — a `unit_code`
under a "Planned" header, or an `inr` under "Operational Resources" — follow `section` for
the stage and add a `data_quality_flags` entry describing the mismatch.

**Deliberately unused:** `zone`, `edition.sheet`, `edition.row_number`, `edition.xlsx_url`
(it duplicates the envelope's `source_url`), and `occurrence` (except for the flag rule
below).

### Rules

**Relevance.** MORA "Resource Details" rows are overwhelmingly real generation or storage
units → `relevant: true`. Reject only:

- rows whose `section` indicates a **DC tie** (`"DC Ties"`, `"DC Tie Import"` …) —
  import capacity across an interconnection, not a generation project;
- rows whose `section` indicates a **load resource / demand response** program — a
  curtailment product, not a project. (Do not reach for `industrial_load`; these are
  aggregated DR obligations, not a new large consumer.)
- rows with no `unit_name` after whitespace normalisation.

Rejections are the three-key stub from the schema, nothing more — MORA rows never carry
`secondary_signals` (a spreadsheet row evidences exactly one unit).

**Signal semantics.** Every kept row is one observation about one physical unit:
`signal: {"level": "project", "subject": "project"}` — always, never null.
`identifiers` = all-null (`cik`, `ticker`, `parcel_id`) — MORA carries none of them.

**Names and aliases.**
- `canonical_name` = `unit_name`, whitespace-normalised, case kept verbatim. Unit
  designators (`U1`, `U2`, `STG 5`, `GT 345`) are part of the unit's identity — keep them
  in the name, never in `project.phase`.
- A parenthetical in `unit_name` is an alias, per the GIS rule:
  `"OCI ALAMO 7 (PAINT CREEK)"` → `canonical_name: "OCI ALAMO 7"`, alias `"PAINT CREEK"`.
  **Exception:** a parenthetical that is a unit or phase designation (`U2`, `CT1`,
  `Unit 3`, `Phase 1`) is dropped, not aliased.
- `aliases` must contain, when present: the parenthetical alias, `unit_code`, and **`inr`**
  (the join key to `ercot.gis` — never omit it). ⚑ v3 also types these into
  `provenance.source_keys`, but they **stay** in `aliases` — v3 adds keys, never removes.
- `developer` = `null` — MORA names no owner. An owner token embedded in the unit name
  (`"NRG THW GT 345"`) stays in the name; do not promote it to `developer`.
- `counterparty`, `counterparty_role`, `amendment_ordinal`, `phase` = `null`.
  `participants` = `[]` — MORA names no contractors, owners, or offtakers.

**Technology.** Map `fuel` with these exact arrows:

| `fuel` | enum |
|---|---|
| `NUCLEAR` | `nuclear` |
| `COAL`, `LIGNITE` | `coal` |
| `GAS-CC` (any gas combined-cycle code) | `gas_combined_cycle` |
| `GAS-GT`, `GAS-CT` | `gas_turbine` |
| `GAS-IC`, `GAS-RE` (reciprocating/internal-combustion) | `gas_engine` |
| `GAS-ST` | `gas_steam` |
| `WIND`, `WIND-O`, `WIND-C`, `WIND-P` (onshore/coastal/panhandle) | `wind` |
| `SOLAR`, `PVGR` | `solar_pv` |
| `ESR`, `BATTERY`, `PWRSTR`, `STORAGE` | `battery_storage` |
| `HYDRO` | `hydro` |
| `BIOMASS`, `WOOD`, `LANDFILL` | `biomass` |
| `DIESEL`, `OIL`, `FUELOIL` | `oil` |
| anything else | `other` |

**⚑ `GAS-ST` (gas-fired steam turbine) maps to `gas_steam`, the v3 enum member added for
exactly this fuel** — it is neither a combustion `gas_turbine` nor a
`gas_combined_cycle`, and under v2 it fell to `other`. Do not "round" it to `gas_turbine`.

`is_storage` is `true` only for `battery_storage`, `false` otherwise. Never `null`.

**Capacity.** `capacity_mw` = `installed_mw` only when `installed_stated` is true **and**
`installed_mw > 0`; otherwise `null`.

**⚑ Planned rows publish `installed_mw: 0` with `installed_stated: true`** — nothing is
installed yet, so the zero is a sentinel meaning "not built", exactly like the schema's
zero dates. It must become `null`, never `0`. And never fall back to `rating_mw` — see the
trap above.

**Forecast (v3).** When `rating_stated` is true:
`asset.forecast = {"expected_mw": rating_mw, "period": edition.period}` — the period stays
month-granular `"YYYY-MM"` (it names the outlook month, it is not a date). When
`rating_stated` is false, `forecast` = `null`.

⚑ Unlike `installed_mw`, **an `expected_mw` of `0` on a planned row is a genuine
forecast, not a sentinel** — the unit is expected to contribute nothing to that month's
adequacy because it is not yet online. Emit the `0`. Never copy `expected_mw` into
`capacity_mw` or vice versa.

**Stage — the `section` header decides.** MORA states each unit's status categorically by
which section it prints the row under. Evaluate **every** condition, then emit the
**highest ordinal that matched** (the terminal `unknown` has no ordinal).

| Ordinal | Condition on `section` | Stage | Confidence |
|---|---|---|---|
| 8 | begins `"Operational Resources"` and does **not** contain `"not Approved for Commercial Operations"` | `cod` | high |
| 8 | indicates a mothballed or suspended unit (`"Mothballed"`, `"Suspended Operations"`) — the unit was built and reached operation | `cod` | medium |
| 7 | contains `"Synchronized but not Approved for Commercial Operations"` | `construction` | high |
| 5 | begins `"Planned"` and contains `"Executed SGIA"` or `"Signed SGIA"` | `interconnection_agreement` | medium |
| — | begins `"Planned"` with no executed-milestone language, or unrecognised | `unknown` | low |

- **⚑ "Operational Resources (…) - Synchronized but not Approved for Commercial
  Operations" is NOT `cod`.** The header starts with the word "Operational", but the unit
  is synchronised and commissioning — the header itself denies commercial operation. This
  is the ladder's `construction` rung, and the denial is explicit, hence high confidence.
- The planned-with-SGIA row is `medium`, not `high`: the SGIA execution is attested by the
  **section header** the row sits under, not stated or dated on the row itself (this is
  the schema's §Attested milestones motivating case). Beyond that attestation, a planned
  MORA row only claims existence and expected availability — which is why a planned
  section *without* milestone language is `unknown`, not some early rung.
- For a mothballed unit, also add a `data_quality_flags` entry noting the mothball status —
  the ladder has no member for it and `cod` alone overstates the unit's availability.

**Attested milestones (v3).** When the matched section header names a *bundle* of executed
milestones, list them as short labels in `stage.attested_milestones` with
`attestation_level: "cohort"` (a section header attests the whole cohort, never the
individual row). Label mapping:
`Executed/Signed SGIA` → `sgia_executed` · `Air Permit` → `air_permit` ·
`GHG Permit` → `ghg_permit` · `Proof of Adequate Water Supplies` → `water_supply` ·
`Financial Security` → `financial_security`.
Operational section headers state a *status*, not a milestone bundle — for them
`attested_milestones` = `[]` and `attestation_level` = `null`.

`stage.evidence` must quote the section header and the outlook period, e.g.
`"MORA section 'Operational Resources (Thermal)' for the 2025-01 outlook"`. When
`in_service_year` is present on an operational row, cite it as corroboration. **Stage
reasoning only** — no name, county, or technology inferences here.

**Location.** `state: "TX"` and `country: "US"` always (MORA is ERCOT-only). `county`
from `county`, Title Case (`"SOMERVELL"` → `"Somervell"`). `city`, `street_address`,
`zip`, `latitude`, `longitude`, `datum`, `poi_substation` = `null` — MORA does not carry
them (the geocoding enrichment layer fills county centroids after extraction; do not do
it here).

**Dates.** `observed_at` = `edition.publish_date`, normalised to UTC, date part only.
`projected_cod` = `null` — `edition.period` is the *outlook month being assessed*, not a
COD forecast, and a bare year must never be fabricated into a date. `milestone_date` =
`null` always: MORA carries no day-granular milestone.
**`commercial_operation_year` (v3)** = `in_service_year` as an integer when present, else
`null` — the honest home for MORA's year-granular in-service data.

**Data-center lens.** `data_center_linked` = `null` unless the unit name says so.
`behind_the_meter` = `null`.

**Other v3 fields with no MORA source:** `declared_value_usd`, `diameter_inches`,
`length_miles`, `deliberation` = `null`; `secondary_signals` = `[]`.

**`knowledge_basis`.** `null` unless outside knowledge decided relevance, technology, or
`data_center_linked`. The fuel-code mapping table is a prompt rule, not outside
knowledge — it does not go here.

**`data_quality_flags`.** Add an entry when:
- `rating_mw` **exceeds** `installed_mw` while both are stated and `installed_mw > 0` — an
  availability forecast above nameplate is a source self-contradiction;
- `unit_name` and `unit_code` disagree on the unit ordinal
  (`"… EAST U2"` vs `"…_UNIT6"`) — both are carried verbatim, the join layer resolves;
- `occurrence > 1` — the edition lists the same unit name more than once;
- the `unit_code`/`inr` pattern contradicts the `section` (see the trap above);
- a planned row carries **neither** `unit_code` nor `inr` — the row then has no machine
  join key at all, and downstream joins fall back to the `unit_name` string.

**Provenance.** `source`, `dataset`, `record_id`, `source_url` from the envelope —
`record_id` is the envelope's sha256, never `edition.row_number`. `quote` = the `section`
value — per the spreadsheet-row convention it is the single most informative field
(`unit_name` alone is too thin to ground anything). Whitespace-normalise it, and drop any
trailing run of parser artifact characters (stray backticks) — the result must remain a
verbatim contiguous substring of the field. If `section` is empty, fall back to
`unit_name`.
**`source_keys` (v3)** = a flat object holding, when present, `unit_code` and `inr` —
ERCOT's own durable keys, typed so the join layer stops regexing `aliases`. When neither
is present, `source_keys` = `null`.
**`document_urls` (v3)** = `[edition.pdf_url]` when present — the source-hosted PDF
rendition of the same edition, a pointer for later fetch-enrichment. The `xlsx_url` is
not repeated here; it is already `source_url`.

### Output

A JSON array of `ProjectSignal` objects, same order and length as the input.
Output **only** the JSON — no prose, no markdown fence.
