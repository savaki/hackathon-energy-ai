# Schema gaps — `ercot/mora_resources` (MORA)

What the MORA workbook carries that `ProjectSignal` v2 cannot hold. Each item names the
data being dropped today and a concrete field proposal for a schema v3. Ordered by how much
signal is lost.

## 1. Expected-availability MW per outlook month (`rating_mw` + `edition.period`)

**Dropped today.** MORA's entire reason to exist: for every unit, ERCOT publishes the MW it
expects the unit to contribute to resource adequacy in a specific future month
(`rating_mw` for `edition.period`). The extraction rightly refuses to launder it into
`capacity_mw` (it is a forecast, routinely below nameplate, `0` for planned units), and the
schema then has nowhere else to put it — so the highest-value number in the source is
discarded.

This is not a niche loss. A unit whose expected availability trends down edition over
edition is a derating/retirement signal; a planned unit whose availability first goes
nonzero is a commissioning signal — both invisible today.

**Proposal (v3).**

```jsonc
"forecast": {
  "as_of": "2024-11-01",          // edition publish date
  "period": "2025-01",            // the month the forecast is FOR (month-granular, not a date)
  "expected_available_mw": 1235,  // rating_mw
  "basis": "ercot_mora"
}
```

One block per signal (a signal is one observation, so one edition = one row = one block).
Trend detection stays downstream, where successive editions of the same unit join.

## 2. Section-level milestone attestations collapse to a single stage rung

**Dropped today.** A planned MORA section header attests a *bundle* of milestones:
`"Planned Thermal Resources with Executed SGIA, Air Permit, GHG Permit and Proof of
Adequate Water Supplies"`. The ladder forces this to one value
(`interconnection_agreement`), losing the air permit, GHG permit and water-supply
attestations — exactly the facts the TCEQ prompt (05) hunts for one document at a time.
There is also no way to say "attested at section level, not stated on the row", which is
why the stage confidence had to drop to `medium`.

**Proposal (v3).**

```jsonc
"stage": {
  "value": "interconnection_agreement",
  "confidence": "medium",
  "evidence": "…",
  "attested_milestones": ["sgia_executed", "air_permit", "ghg_permit", "water_supply"],
  "attestation_level": "cohort"   // "row" | "cohort" — section/category headers are cohort-level
}
```

Small closed enum for `attested_milestones`; cross-source corroboration (MORA says air
permit exists → go find the TCEQ record) becomes a join instead of a re-crawl.

## 3. Year-granular in-service date (`in_service_year`)

**Dropped today.** `dates.*` demands `YYYY-MM-DD`; a bare `1977` cannot comply without
fabricating a month and day, so the actual COD year of operating units is discarded (it
survives only as prose inside `stage.evidence`). For long-operating fleet this is the only
COD information anywhere in the corpus, and repowering/retirement-age analysis needs it.

**Proposal (v3).** `dates.commercial_operation_year: 1977` (integer, nullable) — parallel
to, never a substitute for, a day-granular `dates.cod` when a source states one. The
month-granular precedent already exists (860M's `"2026-10"` → first-of-month); a
year-granular value should be stored honestly as a year rather than rounded to `-01-01`.

## 4. ERCOT weather/reporting zone (`zone`)

**Dropped today.** Every MORA row carries the ERCOT zone (`NORTH`, `HOUSTON`, `COASTAL`,
`WEST`…), and GIS rows carry the equivalent `cdr_reporting_zone` — both deliberately
unused. Zone is coarser than county but *more* reliable (it is ERCOT's own operational
geography), and congestion/adequacy context is zonal, not county-level.

**Proposal (v3).** `location.reporting_zone` (small enum per ISO) + `location.zone_system:
"ercot_weather_zone"`. Cheap, and it gives the two ERCOT sources a shared geographic key
that survives county typos.

## 5. The grid-level MORA sheets have no ProjectSignal projection at all

**Dropped today.** The `mora_resources` dataset is only the "Resource Details" sheet. The
same workbook's outlook/capacity/PRRM sheets — total expected capacity vs. forecast peak
load, planning reserve margin, risk scenarios per outlook month — are *grid-level*
observations with no project to attach to, so nothing in the current two-type canon
(`ProjectSignal`/`PersonSignal`) can represent them. Yet they are the demand-side context
that makes an origination signal actionable ("reserve margin tightens in 2027" is why a
planned peaker matters).

**Proposal (v3).** A third canonical type, `GridSignal`:

```jsonc
{ "region": "ercot", "zone": null, "period": "2025-01",
  "metric": "planning_reserve_margin_pct", "value": 13.8,
  "scenario": "base", "dates": { "observed_at": "2024-11-01" }, "provenance": { … } }
```

One row per (metric, period, scenario). Deliberately narrow — a metrics table, not a
document model.

## 6. Minor: unit-level identity is squeezed into `aliases`

`unit_code` (operational) and `inr` (planned) are typed join keys with known semantics, but
both land in the untyped `aliases` array alongside human names, so the join layer must
pattern-match to recover them. Proposal: `project.source_keys: {"ercot_resource_code":
"CPSES_UNIT1", "ercot_inr": null}` — keep `aliases` for names only. (This gap is shared
with GIS and 860M, where `plant_id` has the same problem.)
