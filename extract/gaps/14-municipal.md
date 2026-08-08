# Schema gaps — `municipal/permits_commercial` (source 14)

What Austin permit records carry that `ProjectSignal` v2 cannot hold. Each item is a v3
proposal; none is implemented in `prompts/14-municipal-permits.md`, which conforms to v2.

## 1. Street address — the headline

The single most valuable thing a permit knows is **exactly where the work is**:
`address` (`"9835 NORTH LAKE CREEK PKWY"`), `zip`, and the parcel identifier
`raw.tcad_id` (`"R619956"`, `"0212010739"` — a Travis CAD key that joins straight into
appraisal-district ownership records). `ProjectSignal.location` holds only
state/county/city/lat-lon, so today the address either dies or is smuggled into `quote`.

This is the entity-resolution field. The same site appears as an address in permits, as a
lat/lon in TCEQ, and as a prose landmark in council agendas — a data-center campus generates
dozens of trade permits, a TCEQ registration, and an economic-development agenda item, and
**the address (or the parcel behind it) is the only key that links them.** Permits make it
worse by having no project name at all: `project_name` is literally the address column, so
without an address field a kept permit signal is anchored only by its permit number, which
joins to nothing outside this dataset.

**Proposal (v3):** add to `location`:

```jsonc
"street_address": "9835 North Lake Creek Pkwy",  // normalised, Title Case
"zip": "78717",
"parcel_id": "R619956"                            // county appraisal key, source-prefixed if needed
```

## 2. Valuation — the only scale signal a permit has

`raw` carries `building_valuation_remodel`, `electrical_valuation_remodel`,
`total_job_valuation` / `total_valuation` per trade. Permits state no megawatts, so declared
valuation is the *only* magnitude filter available — a $80M electrical valuation is a
substation or a data hall; a $1,200 one is a panel swap. It would also let downstream rank
kept signals by capital scale across sources. Caveat worth encoding: `"1"` and `"0"` are
declared-value dodges (one sampled finish-out declares `total_valuation_remodel: "1"`), so
the field needs a null-sentinel rule like the date sentinels.

**Proposal (v3):** add to `asset` (or a new `scale` block):

```jsonc
"declared_value_usd": 25000,        // null when absent or a 0/1 placeholder
"declared_value_basis": "permit_valuation"
```

## 3. Contractor / applicant identity

`contractor_company`, `contractor_trade`, `applicant_org`, and `raw.contractor_full_name`
identify **who is executing**. The schema's `developer` slot is wrong for them — a contractor
is not the sponsor, and prompt 14 correctly forbids the promotion — so today McCarthy
Building Companies (a national data-center GC, sampled here on a finish-out) is dropped on
the floor. Contractor identity is a lead signal in its own right (certain GCs and electrical
contractors build almost nothing but data centers) and a resolution key across the many trade
permits of one project.

**Proposal (v3):** a `participants` array on `project`:

```jsonc
"participants": [
  {"name": "McCarthy Building Companies", "role": "general_contractor", "trade": "General Contractor"}
]
```

## 4. Permit status lifecycle

The stage ladder collapses a rich lifecycle: `status` (Active / Final / Expired / Withdrawn),
`statusdate`, `expires_date`, `raw.completed_date`, plus the linkage keys
`raw.masterpermitnum` and `raw.project_id` that tie a trade permit to its master building
permit. Mapping to the ladder loses real distinctions — `Expired` is not `cancelled`, `Final`
is completed-construction-not-COD — and the master-permit link is the *within-source* join
that groups twenty trade permits into one project event.

**Proposal (v3):** a small `source_status` block:

```jsonc
"source_status": {
  "raw_status": "Final",
  "status_date": "2025-04-16",
  "expires": "2025-04-28",
  "parent_record_key": "13287823"   // masterpermitnum / project_id
}
```

## 5. Minor but free

- `remodel_repair_sqft` / `total_new_add_sqft` — square footage, a second scale proxy.
- `certificate_of_occupancy` — a yes/no that sharpens the construction/complete boundary.
- `council_district` / `jurisdiction` — useful for the agenda-item join (source 13-style
  council signals are organised by district).
- `legal_description` — lot/subdivision text; a fallback resolution key when `tcad_id` is
  absent.

Ranked: **address + parcel_id** first (unlocks cross-source entity resolution), valuation
second (only scale signal), contractor third (lead signal + within-source joins), lifecycle
fourth.

---

## Tagged-sample result (precision test, `results/14b-municipal-permits-tagged.json`)

Ten permits the crawler's `energy` tagger flagged, run through
`prompts/14-municipal-permits.md` unmodified: **2 kept, 8 of 10 tagger hits rejected.**

What fired:

- **Telecom-colocation re-judgment (3 rows).** Both `data_center` tags matched the word
  "colocation" on cell-tower/rooftop *antenna* colocation — rejected twice outright, and
  re-judged on the one kept genset row so `data_center_linked` stayed null.
- **The negation trap, live.** *"no backup batteries or generator proposed"* arrived tagged
  `battery_storage` + `generator`; the negation rule rejected it as designed.
- **Facility-name decoy.** A fume-hood job at *"Austin Police Department East Substation"*
  arrived tagged `substation`; a police station is not electrical infrastructure.
- **Ordinary-amperage decoy (2 rows).** 1,000 A and 1,200 A service *repairs* tagged
  `large_electrical_service` — both below the ≥ 2,000 A / 277-480 V industrial floor.
- **Transformer-on-service-work decoy (2 rows).** A gas-station transformer + switchgear for
  two EV dispensers, and a pad-mount transformer/N3R switchgear replacement at a state
  facility — service equipment, not substation-scale.
- **Scale floor.** A 4.86 kW residential rooftop PV + Franklin home battery tagged
  `battery_storage` — three orders of magnitude below commercial scale, residential-adjacent.

The true positive: a **1.7 MW rooftop PV** install (issued, Active) kept as `solar_pv`,
`capacity_mw: 1.7`, `behind_the_meter: true`, stage `construction`/high.

Two findings the test surfaced, both feeding the proposals above:

1. **Residual hole — genset size floor.** The cell-tower record ("Colocation of Antennas …
   Install Back Up Generator") was **kept** because positive class 2 accepts
   "generator/genset installations (standby or prime)" with no size floor — the amperage
   threshold applies only to service upgrades. On the merits a telecom-site standby genset is
   noise. Prompt v1.1 should add a telecom decoy row (antenna colocation / cell tower /
   wireless facility) and a genset floor (stated kW/MW, or reject when the genset is
   ancillary to a non-energy scope). Not applied here — the run used v1 exactly as written.
2. **Valuation near-miss — the strongest live case for proposal #2.** The state-facility
   switchgear row was correctly rejected on stated evidence, but its
   `electrical_valuation_remodel` of **$3,006,739** is exactly the magnitude signal that
   would have flagged it for a second look. Valuation is currently inadmissible because the
   schema has nowhere to put it.
