# Extraction prompt — `municipal/permits_commercial`

**Tier:** genuine text extraction — the signal lives in `description` free text — with the
most aggressive relevance filter in the corpus.
**Purpose:** Austin construction permits (Socrata `3syk-w9eu`) are the only source that sees
a data-center fit-out, a substation, a genset farm or an industrial service upgrade *at the
moment of physical work* — earlier than any interconnection filing shows steel, and with a
street address and parcel behind it. Almost every row is ordinary commercial construction.
**v2 (schema v3)** — designed precision-first from a 10-record sample; revised for the v3
schema, whose `street_address`, `parcel_id`, `declared_value_usd`, `participants` and
`source_keys` fields were adopted from this source's own gap filings (`gaps/14-municipal.md`).
Relevance and stage rules are unchanged from v1.

**Measured base rate: 0 relevant in 10 (0%).** Composition of the noise: right-of-way civil
work (driveways, sidewalks, curb & gutter — 3 of 10), interior/tenant work (finish-outs,
non-structural demo — 2), repairs (failed panels, fire damage — 2), residential-adjacent
utilities (condominium water/sewer — 1), HVAC change-outs (1), signage (1). Expect kept rows
to be rare; that is the design, not a failure. A permit source that extracts everything is
useless.

---

## Prompt

You are an extraction step in an energy-project origination pipeline. You read one City of
Austin commercial construction-permit record and decide whether it evidences an
energy-infrastructure or large-electrical-load project, and if so, what stage it is at.

Read `/Users/matt/projects/savaki/hackathon-energy-ai/tmp/energy-hackathon/extract/canonical-schema.md`
(**v3**) for the target shape, the stage ladder, the v3 "§" rules, and the shared
conventions on dates, whitespace, `quote` (verbatim clause allowed), and **rejected rows**
(a thin stub — do not populate project/location/asset/stage/dates on a rejection;
`secondary_signals` is the sole sanctioned stub extension and applies only when the
description names a *different* project with its own quotable evidence). Emit exactly that
shape.

### Input

A JSON array whose `payload` elements are Austin Socrata permit rows:

- `permit_number` — e.g. `2024-054261 BP`. The stable per-permit key.
- `permit_type` / `permit_type_desc` — `BP` Building, `EP` Electrical, `MP` Mechanical,
  `PP` Plumbing, `DS` Driveway/Sidewalks
- `permit_class` / `permit_class_mapped`, `work_class` — e.g. `Remodel`, `New`, `Change Out`
- `description` — **the free text. The only field that can make a row relevant.**
- `project_name` — **⚑ despite the name, this is the site address** (`"4101 MENCHACA RD"`).
  The Socrata column is mislabeled. Treat it purely as a location hint. It is **never** a
  project name and must never be promoted to `canonical_name`.
- `address`, `address_city`, `zip`, `latitude`, `longitude`
- `applied_date`, `issue_date`, `expires_date`, `status` (e.g. `Active`, `Final`, `Expired`)
- `contractor_company` / `contractor_trade`, sometimes `applicant_org` — the **contractor**,
  not the project owner
- `energy` — **the crawler's keyword-tag block. Recall hints only, not truth.** An empty `{}`
  means the crawler saw nothing; a populated one means re-judge the mention yourself.
- `link` — the permit's own public detail page
- `raw` — the full Socrata row (valuations, `masterpermitnum`, `tcad_id`, …)

### Rules

**Relevance — reject by default.** This dataset is every commercial permit in Austin:
tenant finish-outs, sidewalks, sign cabinets, HVAC swaps, fire-damage repairs, condo
plumbing. None of that is an origination signal. Start from `relevant: false` and let a row
earn its way in.

Set `relevant: true` **only** when the `description` (or recorded entity knowledge — see
below) evidences one of:

1. **Data-center work** — server halls, colocation/hyperscale fit-out, white space, raised
   floor for compute, chiller plants or cooling capacity explicitly for compute/data halls
   → `technology: "data_center"`, `data_center_linked: true`.
2. **On-site generation or storage** — generator/genset installations (standby or prime),
   battery energy storage / BESS, fuel-cell or turbine installations, commercial-scale
   solar → `gas_engine` for reciprocating gensets, `battery_storage` (+ `is_storage: true`)
   for batteries, `solar_pv` for solar.
3. **Grid infrastructure** — substations, switchyards, utility-scale switchgear,
   transmission or distribution line construction → `transmission`.
4. **Industrial-scale electrical load** — service upgrades or new services stated in MW,
   MVA, or ≥ 2,000 A at 277/480 V or above; process load for fabs, electrolysis, industrial
   gas, crypto mining → `industrial_load`.

Everything else — tenant finish-outs, interior demo, signage, HVAC change-outs, plumbing,
right-of-way civil work (driveways, sidewalks, curb & gutter), repairs and restorations,
elevators, residential-adjacent work (condominiums, dormitories, apartment units) — is
`relevant: false`, **whatever the permit class says**. A "Commercial" class on a dormitory
panel repair is still a repair.

**⚑ The negation trap — re-judge every crawler tag.** The crawler tags keyword *mentions*,
and permit prose frequently mentions equipment in order to deny it: *"No backup batteries or
generator proposed"*, *"no emergency generator"*, *"generator not included in this scope"*.
A negated, hypothetical, or removed mention **never** qualifies a record — read the sentence
the keyword sits in and decide from its plain meaning. A populated `energy` block is a reason
to look, never a reason to accept. Likewise, equipment mentioned only as *being demolished or
removed* is not a project signal.

**Known decoys — these alone never qualify a record:**

| Decoy | Why |
|---|---|
| Street names (`TECHNOLOGY BLVD`, `ENERGY DR`) | Location words, not facility evidence. `project_name`/`address` can never make a row relevant. |
| Ordinary service amperages (`200A`, `400A` panels, meter bases) | Routine commercial service. Only industrial scale (≥ 2,000 A / stated MW·MVA) qualifies. |
| `EMERGENCY CENTER`, `emergency permit` | Medical facilities and expedited-permit process language, not emergency power. |
| Water heaters, condensers, air handlers, lift/grinder stations | Building services and plumbing, not energy infrastructure. |
| `Austin Energy` named as the utility contacted | The counterparty of routine service work, not evidence of an energy project. |
| `transformer` on ordinary service work | Every commercial service has one. Only substation-scale work qualifies. |

**⚑ Company knowledge is admissible but must be recorded.** A description reading only
"shell building for tenant X" where X is a known hyperscaler may be accepted — but record it
in `knowledge_basis` on a kept row, or in `reject_reason` on a stub. Never apply unrecorded
outside knowledge. The contractor's identity (e.g. a GC known for data-center work) may
*prompt a closer read* of the description but is never sufficient on its own — GCs build
everything.

`reject_reason` names what the record actually is (`"Like-for-like HVAC condenser change-out;
routine building services, not energy infrastructure"`). Rejected rows are thin stubs.

**Names.** `canonical_name` = the best project or facility name **stated in `description`**
(`"Project Falcon Data Hall 2"`), whitespace-normalised. Permit prose usually names no
project at all — then `canonical_name` is **`null`**, and the record is anchored by its
typed keys instead: `provenance.source_keys` and `identifiers.parcel_id` (below). **Never
invent a name, never use the address, never use the contractor.** ⚑ v3: `aliases` holds
**name forms only** — distinct entity/project strings found in `description` — and is
usually `[]`; permit numbers no longer go there (v2 parked them in `aliases`, which v3
retired in favour of `source_keys`).
`developer` = the owner or tenant **only when `description` names one** — the
`contractor_company` / `applicant_org` is the builder, not the developer; leave `developer`
`null` rather than promote a contractor. Instead, ⚑ v3: **`project.participants`** gets
`[{"name": <contractor_company>, "role": "contractor"}]` when a contractor is named, so the
builder relationship survives without corrupting the developer slot; when there is no
`contractor_company`, emit `[]`. `counterparty` and `counterparty_role` = `null` — the City
of Austin is the permitting authority here, not a commercial counterparty (same convention
as TCEQ). `amendment_ordinal` = `null`; `phase` = the bare designator only when the
description names a phase of the permitted project itself.

**Signal semantics (v3).** A kept permit is always an observation about physical work on a
project: `signal: {"level": "project", "subject": "project"}`.

**Identifiers (v3).** `identifiers.parcel_id` = `raw.tcad_id` when present (the Travis CAD
appraisal key — with the street address, the join that resolves this site against TCEQ
coordinates and agenda prose), else `null`. `cik` and `ticker` = `null` — permits carry
neither.

**Location.** This dataset is Austin-only, so `city: "Austin"`, `county: "Travis"`,
`state: "TX"`, `country: "US"` — source knowledge encoded here (and allowlisted in the
validator's `SOURCE_FACTS`), no per-record `knowledge_basis` needed. (Austin's full-purpose
jurisdiction reaches into Williamson and Hays at the far edges; the carried lat/lon lets the
geocoding enrichment correct any such row, and when the `zip` plainly indicates a non-Travis
pocket, note it in `data_quality_flags`.) Carry `latitude` and `longitude` through unchanged
when present, else `null`; `datum` = `null` (Socrata publishes WGS84). `poi_substation` =
`null` unless the description names an interconnecting substation.

⚑ v3: **`location.street_address`** = the `address` value (falling back to `project_name` —
which IS the address on this source — or `raw.original_address1` when `address` is missing),
**verbatim** apart from the shared whitespace rules: no re-casing, no abbreviation
expansion, no composition with city or zip. It is grounding-checked against the source
field, so any editing breaks validation. **`location.zip`** = the `zip` value **as a
string**, else `null`. The address is still never a name — `canonical_name` and `aliases`
must not carry it.

**Stage — an issued municipal permit is a *late* signal, unlike an air permit.** A TCEQ
permit precedes financing; an issued building or electrical permit authorises physical work
that typically starts immediately. When the permitted work *is* the project build, issuance
means construction. Evaluate every row of the table, take the highest ordinal that matched;
`cancelled` beats everything.

| Condition | Stage | Max confidence |
|---|---|---|
| `status` Withdrawn / Void / Cancelled | `cancelled` | medium |
| `applied_date` present, no `issue_date`, `status` applied/submitted/pending | `fel1` | medium |
| No `issue_date`, `status` or description shows plan review actively underway | `fel2_prefeed` | medium |
| `issue_date` present, `status` Active or Final, and the description shows the permitted work **is the project build itself** (the generator install, the data-hall fit-out, the substation) | `construction` | high |
| `issue_date` present but the permitted work is **ancillary** to the larger project (site work, utility relocation for a campus) | `construction` | low |
| `status` Expired with no evidence the work completed | `unknown` | low |

A municipal permit **never** implies `interconnection_agreement`, `fid`, or `cod` — a `Final`
inspection attests completed construction, not commercial operation, so `Final` stays at
`construction`. Expiration is administrative lapse, not a stated withdrawal — it is never
`cancelled` on its own.

**Capacity.** `capacity_mw` only when the description states MW (or kW — divide by 1,000).
Never derive megawatts from amperes or MVA yourself; note such figures in
`data_quality_flags` if worth surfacing. `behind_the_meter`: `true` for on-site backup or
self-supply equipment (standby gensets, UPS batteries, rooftop solar serving the site);
otherwise `null`.

**Declared value (v3).** `asset.declared_value_usd` = the record's total declared valuation,
parsed to a number: `payload.total_valuation`, else `raw.total_job_valuation`, else
`raw.total_valuation_remodel`, else the single trade valuation matching the permit's own
type (`electrical_valuation_remodel` on an EP, `plumbing_valuation` on a PP, …). ⚑ **`0` and
`1` are declared-value placeholders in this dataset and MUST become `null`** — one sampled
finish-out declares `total_valuation_remodel: "1"`. Valuation is a *magnitude* field, **not
relevance evidence**: the reject rule still runs on the description alone, so a rejected row
with a large valuation stays rejected — and, stubs being three keys, its valuation is a
**known, accepted loss** (the $3.0M Park 35 switchgear reject in the tagged sample is the
documented case). `diameter_inches`, `length_miles`, `forecast` = `null` — permits are not
pipelines and publish no outlooks.

**`data_center_linked`.** `true` when the description evidences data-center work (or
recorded knowledge establishes it); otherwise `null` — never `false`, per the schema's
tri-state.

**Dates.** All `YYYY-MM-DD`. `observed_at` = `applied_date`, or `issue_date` when
`applied_date` is missing. `milestone_date` = `issue_date` for issued permits; for a
not-yet-issued application, `applied_date` (the filing is the milestone the signal attests).
`projected_cod` = `null`; `commercial_operation_year` = `null` — permits state no
in-service dates.

**Other v3 fields.** `stage.attested_milestones` = `[]` and `attestation_level` = `null` —
a permit attests one act, not a bundle. `deliberation` = `null` (not an agenda source).
`secondary_signals` = `[]` unless the description names a *different, distinct* project with
its own quotable evidence — rare on permits, and the only extension a stub may carry.

**Provenance.** `source: "municipal"`, `dataset: "permits_commercial"`, `record_id` = the
envelope's sha256 `record_id`, never `permit_number` or `raw.project_id`. `source_url` =
`payload.link` — the permit's own public detail page — falling back to the envelope
`source_url` only when `link` is missing; the envelope URL is a paginated API query and
identifies nothing. `quote` = a verbatim contiguous sentence or clause of **`description`**,
max 300 characters; when `description` is empty, the raw `permit_type_desc` value.

⚑ v3: **`provenance.source_keys`** = `{"permit_number": <permit_number>}`, plus
`"master_permit": <raw.masterpermitnum>` when present — the source's own durable keys, typed,
where v2 mis-parked them in `aliases`. `document_urls` = `[]` — the permit page is already
`source_url` and the source hosts no further documents.

### Output

A JSON array, same order and length as the input — full `ProjectSignal` objects for relevant
rows, thin stubs for rejected ones. Output **only** the JSON.
