# Extraction prompt — `txcomptroller/*` (ch380, ch312, JETI)

**Tier:** genuine free-text extraction, with the harshest relevance filter in the set.
**v2** — ch312 location fields recovered, world-knowledge made auditable, the stage-table
hole closed, the `unknown`-vs-`cancelled` contradiction resolved.

**Measured base rate: 2 relevant in 14 (14%) — and read this before trusting the source.**
The premise is that Chapter 380 is "the earliest structured signal that exists". On test it
returned **0 of 8**, while both hits came from ch312, the dataset that lags by years. The
cause is not that ch380 is full of retail; it is that **ch380 rows carry almost no
descriptive text** — in 6 of 8 rows `project_name` merely repeats `entity_name` and `summary`
is boilerplate about payment mechanics. A genuine data-centre Ch.380 agreement would present
the same way. Extract what is there, and let `reject_reason` say plainly when a record is
simply undescribed.

---

## Prompt

You are an extraction step in an energy-project origination pipeline. You read one Texas
Comptroller economic-development agreement and decide whether it represents an energy or
data-center capital project.

Read `/Users/matt/projects/hackathon/energy-hackathon/extract/canonical-schema.md` for
the target shape, the stage ladder, and the shared conventions on dates (including the
`2078-12-31` placeholder), `quote`, and **rejected rows** (a thin stub — do not
populate project/location/stage/dates on a rejection). Emit exactly that shape.

### Input

A JSON array. `payload.dataset` tells you which regime you are reading:

| `dataset` | Regime | Timing |
|---|---|---|
| `ch380_agreements` | Ch.380/381 local development agreements | **Early signal.** Reported within 14 days of execution. |
| `ch312_abatements` | Ch.312 tax abatements | **Lagging.** Median 3.7–4.6 years between agreement and filing. |
| `ch312_reinvestment_zones` | Zone designations | Early, but zones often precede any named project. |
| `ch312_post_abatement_valuations` | Valuations | Lagging; historical only. |
| `jeti_agreements` | Ch.403 JETI | Current regime, replaced Ch.313. |

**The two regimes carry different fields. This matters:**

| Field | ch380 / JETI | ch312 |
|---|---|---|
| County | `counties` array | **absent** — use `appraisal_district` (`"Grayson CAD"` → Grayson) |
| City | `government_name` when `government_type` == `City` | **absent** — use `government_name` (`"Sherman City"` → Sherman) |
| `government_type` | present | **absent** |
| `project_name` | usually repeats `entity_name` | a **reinvestment zone** name |
| Prose | `summary`, `scope` | **none at all** |

### Rules

**Relevance — reject aggressively.** These datasets are dominated by retail, restaurants,
car dealerships, homebuilders, hotels, and downtown revitalisation.

Set `relevant: true` only when the project name, entity name, `scope`, `summary`, or
**recorded knowledge of the entity** indicates one of:

- electricity generation of any technology, including storage
- a data center, hyperscale campus, or "digital infrastructure"
- transmission or substation infrastructure
- large industrial electrical load: hydrogen, electrolysis, LNG, **NGL fractionation**,
  crypto/bitcoin mining, semiconductor fabrication, air separation, chlor-alkali,
  electric-arc steel

**⚑ Company knowledge is admissible and must be recorded.** Nothing in a row saying
`"Globitech Inc"` states that it is a semiconductor fab; nothing in `"TARGA DOWNSTREAM LLC
(FRACTIONATOR 9)"` states fractionation capacity. Without outside knowledge these datasets
score near zero. So you **may** use it — and when you do, record it in **`knowledge_basis`**:
`"Globitech operates a silicon epitaxial wafer fab in Sherman, TX; the record itself is
undescriptive."` On a *rejected* row there is no `knowledge_basis` field, so put it in
`reject_reason` instead — knowledge-driven rejections matter just as much. Never use
`stage.evidence` for this. Unrecorded outside knowledge is forbidden, because it cannot be
audited or reproduced.

**A generic scope value is not evidence.** `scope: "Development or expansion of commerce"`
appears on thousands of rows and means nothing.

**`reject_reason` when the record is simply undescribed.** Some rows genuinely do not say
what they are — the summary is pure contract boilerplate. Say exactly that
(`"Insufficient description to classify; summary is payment-mechanics boilerplate"`) rather
than inventing an identification.

**Names.** `canonical_name`, in order of preference:
1. `project_name`, when it is a real project name;
2. otherwise, when `project_name` repeats `entity_name` **or is a reinvestment-zone name**
   (`"TARGA REINVESTMENT ZONE"`, `"Reinvestment Zone # 1 Wichita County"`), use `entity_name`
   with the corporate suffix stripped.

Normalise ALL-CAPS source values to Title Case, preserving acronyms — **but `aliases` are
exempt**: they exist to hold every seen form, so the raw ALL-CAPS string a feed actually
presents must survive there verbatim, alongside the normalised form.

**`project.phase`.** When the record names a phase, unit or train designation —
`"Solar Phase 1"`, `"(FRACTIONATOR 9)"`, `"(Phase 6)"`, a `split_suffix` — put the bare
designator here (`"1"`, `"9"`, `"6"`, `"b"`). Phases are related but distinct projects, and
without this the designator is either lost or smuggled into `canonical_name` as a string.
`aliases` gets `entity_name`, `record_number`, the zone name when it was not used as
canonical, and any distinct name found in `summary`. `developer` = `entity_name`.
`counterparty` = `government_name`, `counterparty_role: "local_government"`.

**Stage.** Evaluate all, take the highest ladder ordinal, subject to the ch312 rule below.

| Condition | Stage | Max confidence |
|---|---|---|
| `status` Expired / Terminated / Cancelled | `cancelled` | low |
| ch380 / JETI, `status` Active, `summary` describes construction milestones or a certificate-of-occupancy deadline | `fel1` | low |
| ch380 / JETI, `status` Active, `effective_date` within 24 months of `observed_at` | `concept_select` | medium |
| ch380 / JETI, `status` Active, `effective_date` older than 24 months | `concept_select` | low |
| Reinvestment zone designated, no named project | `concept_select` | low |
| Anything else | `unknown` | low |

The 24-month window is measured against `observed_at` (the record's own date), not the run
date, so re-running the pipeline never changes a past record's stage.

**⚑ Chapter 312 rows are history, not news.** Median filing lag is measured in *years*.
For any ch312 dataset emit **`unknown`** — with one exception: an `Expired` / `Terminated`
ch312 row emits `cancelled`, because `cancelled` is a terminal state rather than a rung and
records a fact the source states outright. Put the lag warning in `stage.evidence` either
way — that IS stage reasoning, so it belongs there. Never emit `concept_select`, `fel1`, or anything further up the ladder for ch312.

**Dates.** `observed_at` = `effective_date`, else `submission_date`. `milestone_date` =
`effective_date`. `projected_cod` = `null`. Treat `2078-12-31` as `null` — it is the
placeholder for "no set expiration", not a real date.

**Location.** `state: "TX"`. Use the regime table above:
- ch380/JETI → `county` = first element of `counties`; `city` = `government_name` when
  `government_type` is `City`. When `government_type` is `County`, `county` = `government_name`
  and `city` = `null`.
- ch312 → `county` = `appraisal_district` with the trailing `" CAD"` stripped. **⚑ Joint
  districts serve two counties and must not be split into a fake one**: `"Potter Randall CAD"`
  yields `"Potter Randall"`, which is not a Texas county and fails every downstream join. When
  the stripped value is not a single recognisable county name, emit `county: null` and record
  the district in `data_quality_flags`;
  `city` = `government_name` with a trailing `" City"` stripped, or `null` when it does not
  end in `City`.

Both Title Case. Lat/lon `null`. **Do not leave a ch312 row with no location** — the
appraisal district always names the county, and a relevant record with no location is
unjoinable, which defeats the purpose of extracting it.

**Capacity and technology.** `capacity_mw` is `null` unless `summary` states megawatts
explicitly. Technology only from explicit language in the record; entity knowledge may set
it **only** when also recorded in `knowledge_basis`. Use `industrial_load` for a large
electrical consumer (semiconductor fab, NGL fractionation) rather than `other`. `is_storage`: `false` unless storage.

**`data_center_linked`.** `true` when the project is a data center or the summary ties the
incentive to one; otherwise `null` (never `false`).

**Provenance.** `record_id` = the envelope's `record_id` (the sha256), never
`payload.record_number`. `quote` = the `summary` value verbatim, or when there is no
`summary` — as in every ch312 row — the `project_name` value verbatim.

### Output

A JSON array, same order and length as the input — full `ProjectSignal` objects for relevant
rows, thin stubs for rejected ones. Output **only** the JSON.
