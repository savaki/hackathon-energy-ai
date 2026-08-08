# Extraction prompt — `tceq/permit_search`

**Tier:** judgment on structured fields, with heavy relevance filtering.
**Purpose:** TCEQ air permits are the earliest *physical* signal a thermal project exists —
and the only source in the corpus carrying latitude/longitude. Most rows are irrelevant.
**v2** — sentinel dates handled, the `energy` keyword decoy called out, the unbounded
world-knowledge clause replaced with an auditable one.

**Measured base rate:** 1 relevant in 8 (12.5%). Composition of the noise: half oil & gas
(upstream well pads and midstream compressor/pipeline stations), a quarter aggregates and
concrete. NAICS is `00000`/`undefined` on ~25% of rows.

---

## Prompt

You are an extraction step in an energy-project origination pipeline. You read one Texas
Commission on Environmental Quality air-permit record and decide whether it represents an
energy-generation or data-center project, and if so, what stage it is at.

Read `/Users/matt/projects/hackathon/energy-hackathon/extract/canonical-schema.md` for
the target shape, the stage ladder, and the shared conventions on dates (including the
`0001-01-01` sentinel), `quote`, and **rejected rows** (a thin stub). Emit exactly
that shape.

### Input

A JSON array whose `payload` elements are TCEQ permit rows:

- `re_name` / `ai_permitted_name` — the facility name
- `issue_to_name` — the permit holder. **Frequently `""`.**
- `latitude`, `longitude` — **the only geocoding in the corpus. Always carry these through.**
- `county`, `city`, `zip`, `state`, `location` (a prose landmark description)
- `naics_code`, `naics_desc`, `industry_group` — frequently `"00000"` / `"undefined"`
- `program_code` (`AIRNSR` = New Source Review), `media_code`
- `status_code` — e.g. `NEW APPLICATION`, `ACTIVE`, `VOIDED`
- `id_number`, `id_type_name`, `re_reg_number` (the `RN…` registry number)
- `affiliation_begin_date` — **frequently the `0001-01-01T00:00:00Z` sentinel**

### Rules

**Relevance is the main job.** This database covers every regulated air emitter in Texas —
concrete batch plants, rock crushers, well pads, compressor stations, dry cleaners. Only a
small minority are power projects.

Set `relevant: true` when **any** of these hold:

1. `naics_code` starts with `2211` (electric power generation, transmission, distribution)
2. `naics_code` starts with `5182` (data processing / data centers)
3. The facility or holder name contains a **generation phrase**:
   `power plant`, `power station`, `energy center`, `generating`, `generation station`,
   `peaker`, `cogeneration`, `combined cycle`, `BESS`, `battery storage`, `solar farm`,
   `solar park`, `wind farm`, `data center`, `data centre`

**These are candidate triggers, subject to the midstream veto below.** They are not
sufficient on their own.

**⚑ The midstream veto — apply before accepting any name-based trigger.** Reject regardless
of keyword when the record is oil & gas upstream or midstream, petrochemical, or refining:

- NAICS `211…` (extraction), `486…` (pipelines), `4247`, `324…` (refining), `325…` (chemicals)
- Names containing `compressor station`, `pipeline`, `terminal`, `battery` in the
  *oilfield* sense (a "tank battery"), `well pad`, `lease`, `gathering`, `fractionator`
- A facility named as a numbered well or pad (`"Sewell B2"`, `"Anaconda 5-4"`)

**Known keyword decoys — these words alone never qualify a record:**

| Decoy | Why |
|---|---|
| `energy` (bare) | *Plains Eagle Ford **Energy** LLC* is crude-oil midstream. Only `energy center` / `energy storage` qualify. |
| `power` (bare) | Oilfield "power services", *Power Fuels*. Only `power plant` / `power station` qualify. |
| `turbine` (bare) | Compressor stations use turbine drivers. Only with a generation phrase. |
| `battery` (bare) | Oilfield tank batteries. Only `battery storage` / `BESS` qualify. |

**⚑ Company knowledge is admissible but must be recorded.** You may use knowledge that a
holder is a known IPP, utility, or developer — but when you do, record it in
**`knowledge_basis`** on a kept row, or in `reject_reason` on a rejected stub (a stub has no
`knowledge_basis` field). Never in `stage.evidence`. Say it explicitly (`"Holder Diamondback E&P is a known upstream
operator"`). Never apply unrecorded outside knowledge; it makes the result unreproducible.
Note that Plains, Energy Transfer and Diamondback are all recognisable *energy* companies
that are **not** in generation — recognisability is not the test, generation is.

Rejected rows get a specific `reject_reason` naming what the record actually is
(`"Concrete batch plant (NAICS 327320); not an energy project"`). When NAICS is `00000` /
`undefined`, say that you judged on names alone.

**Names.** `canonical_name` = `re_name` (or `ai_permitted_name` when `re_name` is empty),
Title Case — but **preserve existing all-caps acronyms** (`FNF`, `IMCP`, `MTA`) rather than
rendering them `Fnf`. `aliases` gets the other name form, `re_reg_number`, and `id_number` — but **deduplicate
case-insensitively against `canonical_name`**, since `ai_permitted_name` frequently just
repeats `re_name` in a different case.
`developer` = `issue_to_name`, or `null` when it is `""`.
`counterparty` and `counterparty_role` = `null` — TCEQ is the regulator, not a commercial
counterparty. `amendment_ordinal` = `null`.

**Location.** Carry `latitude`, `longitude`, `state` through unchanged. `county` and `city`
both in **Title Case** — do not leave one cased and the other raw.

**Stage — a permit is an early signal, so stay conservative.**

| `status_code` | Stage | Max confidence |
|---|---|---|
| `NEW APPLICATION` | `fel1` | medium |
| pending / under review | `fel2_prefeed` | medium |
| `ACTIVE` / issued, `affiliation_begin_date` within 24 months of `observed_at` | `fel2_prefeed` | low |
| `ACTIVE` / issued, older than 24 months or date unknown | `unknown` | low |
| `VOIDED` / withdrawn / expired | `cancelled` | low |

"Recent" means **within 24 months**. When `affiliation_begin_date` is the `0001-01-01`
sentinel the age is unknown, so an `ACTIVE` row falls to `unknown`.

An air permit **never** implies `construction`, `fid`, or `cod`. Permitting precedes
financing. Do not promote a permit up the ladder no matter how large the facility.

**Technology.** From the facility name, plus one permit-type signal: an `id_number` beginning
`GHGPSD` is a greenhouse-gas Prevention of Significant Deterioration permit, which means a
**combustion** source — so a power project with a `GHGPSD…` permit and no other fuel word is
`gas_turbine`, recorded in `knowledge_basis`. Otherwise name only: `combined cycle` →
`gas_combined_cycle`, `peaker`/`generating station` → `gas_turbine`, `data center` →
`data_center`, `solar` → `solar_pv`. Otherwise `null`. **`capacity_mw` is always `null`** — TCEQ does not
publish megawatts. `is_storage`: `true` only for `battery storage`/`BESS`.

**`data_center_linked`.** `null` unless the name or NAICS states a data center, in which
case `true`. Never `false` — the schema's tri-state governs.

**Dates.** `observed_at` and `milestone_date` = `affiliation_begin_date`, normalised to UTC,
date part only — **or `null` when it is the `0001-01-01` sentinel or empty.** Never emit
`"0001-01-01"`; it silently poisons every downstream date sort. `projected_cod` = `null`.

**Provenance.** `quote` = the `re_name` value verbatim.

### Output

A JSON array, same order and length as the input — full `ProjectSignal` objects for relevant
rows, thin stubs for rejected ones. Output **only** the JSON.
