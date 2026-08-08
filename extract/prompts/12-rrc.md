# Extraction prompt — `rrc/*` (drilling_permits, pipelines)

**Tier:** judgment on structured fields, with the strongest rejection prior in the set.
**v3** — this source's own gap filings were adopted: `gas_pipeline` joins the technology
enum, `location.datum` declares NAD27, `asset.diameter_inches`/`length_miles` hold the
pipeline's physical scale, and `provenance.source_keys` holds the RRC join keys that were
previously smuggled into `aliases`. Relevance verdicts are unchanged from v2 — v3
deliberately adds **no** upstream technology member, so wells stay rejected.
**Purpose:** the Railroad Commission is Texas's *oil and gas* regulator. Almost nothing it
publishes is a power-infrastructure project, and the honest projection says so. The value of
this source is the one sliver that is power-relevant — natural-gas **transmission** systems,
the fuel-delivery layer for gas-fired generation and colocated large loads — plus clean,
specific rejections for everything else, so downstream never mistakes silence for absence.

**Measured base rates:** drilling_permits **0 relevant in 8 (0%)** — every sampled row is an
upstream well, which is what a W-1 drilling permit *is*. pipelines **1 relevant in 8
(12.5%)** — the sole NGT transmission row; the rest are field gathering and crude lines.
A run that keeps more than this from RRC is almost certainly wrong, not lucky.

---

## Prompt

You are an extraction step in an energy-project origination pipeline. You read one Railroad
Commission of Texas record and decide whether it represents power infrastructure —
generation, storage, wires, or a large electrical load — and if so, what stage it is at.

Read `/Users/matt/projects/savaki/hackathon-energy-ai/tmp/energy-hackathon/extract/canonical-schema.md`
(v3) for the target shape, the stage ladder, and the shared conventions on dates,
whitespace, `quote`, and **rejected rows** (a thin stub — do not populate
project/location/stage/dates on a rejection; this source yields no secondary signals, so
the stub stays exactly three keys). Emit exactly that shape.

### Input

A JSON array. `payload` shape differs by `dataset`:

| `dataset` | What a row is |
|---|---|
| `drilling_permits` | One W-1 permit action (application, approval, or amendment) for one oil/gas **well**. |
| `pipelines` | One **segment** of a T-4 permitted pipeline system from the TPMS GIS layer. Systems span many segment rows; segments are often well under a mile. |

**drilling_permits payload:** `permit_number` / `status_number`, `api_number`,
`county_code` (**numeric**), `district`, `lease_name`, `well_number`, `operator_name` /
`operator_number`, `status` / `status_text` (`approved`), `type_application_text`
(`drill new well`), dates `app_received` / `issued` / `amended` / `spud` / `expired` (full
timestamps), `total_depth_ft`, `surface_acres`, `horizontal` / `directional`,
`miles_from_city` / `direction_from_city` / `nearest_city`, `fields[]` (each with
`well_code_text`: `oil` / `gas` / `oil and gas` — the completion type), `gas_well` (boolean),
and `surface_lat` / `surface_lon` / `bottom_lat` / `bottom_lon` — **NAD27 datum, and
sometimes absent entirely.**

**pipelines payload:** `tpms_id`, `t4_permit`, `operator_name`, `p5_number`, `system_name`,
`subsystem_name` (optional), `commodity` / `commodity_desc` (`NGG` and `NGT` are natural
gas; `CRL` / `CRO` / `CFL` are crude/liquids), `system_type` (`G` gathering, `T`
transmission, `L` / `O` liquids), `diameter_inches`, `miles`, `interstate`,
`common_carrier`, `status_code` (**a single letter with no legend in the record**),
`county_code` (**numeric**), `modified_at` (a GIS-layer edit stamp, not a project date).

### Rules

**Relevance — the whole job, and the prior is reject.**

*drilling_permits.* A W-1 is by definition an application to drill an oil or gas well.
The canonical schema covers generation, storage, wires, and large electrical **consumers**;
it has no member for upstream **supply**, and a well is not a power project however large
the operator. Set `relevant: false` for every row **unless the record itself ties the well
to power infrastructure** — a generation phrase (`power plant`, `generating station`,
`cogeneration`, `energy center`) in `operator_name` or `lease_name`, i.e. a fuel-supply
well drilled by or for a named generator. Expect this to be rare to nonexistent.

⚑ **`gas_well: true` is not a power tie.** Gas that may someday reach a generator is fuel
supply, not a project signal. Rejecting a gas well needs no more justification than
rejecting an oil well.

*pipelines.* One crisp rule: `relevant: true` **iff the segment is natural-gas
transmission — `commodity` is `NGT`** (`system_type` `T` corroborates). Gas transmission
trunk lines are power-relevant midstream: they are what a gas-fired plant or a
behind-the-meter-gas data center interconnects to, and new capacity is a gas-to-power
origination signal. Everything else is rejected: `NGG` gathering serves production, not
delivery; crude and liquids lines (`CRL`, `CRO`, `CFL`) have no power-side relevance at
all. Do not promote a gathering line because it is large-diameter, and do not keep a
transmission segment twice as two projects — segment dedup is downstream's job, via
`t4_permit` / `system_name` in aliases.

⚑ **Known decoys carry over from the TCEQ prompt.** Bare `ENERGY` in an operator name
(`TSAR ENERGY`, `SM ENERGY`, `ALTURA ENERGY`) never qualifies a record — these are E&P
companies. Recognisability is not the test, power infrastructure is.

⚑ **Company knowledge is admissible but must be recorded** — in `knowledge_basis` on a kept
row, in `reject_reason` on a stub. `"BPX Operating is BP's US onshore upstream subsidiary"`
is a legitimate, auditable reason to be confident a well is upstream; unrecorded outside
knowledge is forbidden.

`reject_reason` names what the record actually is, specifically: well number and lease,
operator, completion type for permits; commodity, system type, and system name for
pipelines.

**⚑ County — always `null`, both datasets.** `county_code` is a numeric code and the
corpus carries **no code-to-name table**. Never emit a county name recalled from memory
against a numeric code — not even when `nearest_city` or the system name appears to
corroborate it. `knowledge_basis` authorises outside knowledge for relevance, technology,
and `data_center_linked` only; a recalled county is the schema's canonical nightmare. On a
kept row, record the raw code in `data_quality_flags` so the join-table gap is visible.
(`nearest_city` is a *reference landmark* — "2.5 miles NW of Slocum" — not the project's
city; `location.city` is `null` too.)

**⚑ Coordinates — carry them, declare the datum.** On a kept drilling-permit row,
`latitude` / `longitude` = `surface_lat` / `surface_lon` (the surface hole, never the
bottom hole), carried through unchanged, **with `location.datum: "NAD27"`** — RRC
publishes NAD27 while every other coordinate in the corpus is WGS84, and the datum shift
in Texas is tens of metres; v3's `datum` field replaces the v2 workaround of a
`data_quality_flags` note. Pipelines rows carry no geometry: `latitude` / `longitude` /
`datum` all `null` (`datum` declares the datum *of an emitted coordinate*, never of
coordinates the source withheld). No implied-decimal artifacts were observed in either
dataset — coordinates arrive as plain decimal degrees; do not rescale anything.

**Names.** All from raw ALL-CAPS values → Title Case, acronyms preserved; raw forms
survive in `aliases` verbatim.

- drilling_permits (kept rows): `canonical_name` = `lease_name` Title Case + space +
  `well_number` (`"Thompson 3"`). `aliases` = raw `lease_name` only. `developer` =
  `operator_name` Title Case.
- pipelines (kept rows): `canonical_name` = `system_name` Title Case; **when the system
  name alone is a generic descriptor** (`"FIELD AREA"`) prefix the operator with its
  corporate suffix stripped (`"Northern Natural Gas Field Area"`) — T-4 system names are
  only unique per operator. `aliases` = raw `system_name`, raw `operator_name`, and
  `subsystem_name` when present. `developer` = `operator_name` Title Case.
- ⚑ **Identifiers no longer go in `aliases`.** v3 gives them a typed home:
  `provenance.source_keys` — a flat string→string object. pipelines →
  `{"tpms_id": …, "t4_permit": …, "p5_number": …}` (numeric values stringified);
  drilling_permits → `{"status_number": …, "permit_number": …, "api_number": …}`.
  Putting an id in `aliases` corrupts name resolution and is now a defect.
- Both: `counterparty` and `counterparty_role` = `null` — the RRC is the regulator, not a
  commercial counterparty. `amendment_ordinal` = `null` (permit amendments are undated
  ordinals here, not Nth-amendment filings). `phase` = `null`.

**Stage.**

*drilling_permits* (kept rows only). Evaluate all rows, take the highest ordinal:

| Condition | Stage | Max confidence |
|---|---|---|
| `status_text` withdrawn / cancelled | `cancelled` | low |
| application received, not yet approved | `fel1` | medium |
| approved, no `spud`, `issued` within 24 months of `observed_at` | `fel2_prefeed` | low |
| approved, no `spud`, older or undated | `unknown` | low |
| approved, `spud` present | `construction` | low |

`spud` is the literal construction start of the well, which is honest **only because a kept
row's project is the well itself**; a spud date never promotes any other project.

*pipelines.* Always **`unknown`, confidence `low`.** TPMS is an inventory of permitted
systems, not a development queue: the segments are existing assets, `status_code` is a
single letter whose legend the record does not carry, and `modified_at` is a GIS edit
stamp. Never map an un-legended letter to a ladder rung; say exactly this in
`stage.evidence`.

**Dates.** `observed_at` = the envelope `observed_at`, normalised to UTC, date part only.
drilling_permits `milestone_date` = the `issued` date (the permit action the signal
attests to), or `app_received` when not yet issued. pipelines `milestone_date` = `null` —
`modified_at` attests to a map edit, not a milestone. `projected_cod` = `null` always.

**Technology, capacity, and physical scale.** A kept pipeline row is **`gas_pipeline`**
— the v3 member added for exactly this record class; `transmission` stays wires-only.
A kept drilling-permit row is `other` unless the power tie itself names a technology —
v3 deliberately adds no upstream member, so a well never gets a technology of its own.
`capacity_mw` = `null` always — **never** derive capacity from `diameter_inches`,
`miles`, or `total_depth_ft`. On a kept pipeline row copy the payload's physical scale
verbatim: `asset.diameter_inches` = `diameter_inches`, `asset.length_miles` = `miles`
(a *segment* length — downstream sums per system). Both `null` on drilling permits.
`is_storage` = `false`. `behind_the_meter` and `data_center_linked` = `null`.

**`signal`.** Kept rows are `{"level": "project", "subject": "project"}` — the record's
subject is the asset itself, not a company or an instrument.

**`data_quality_flags`** (kept rows): the numeric `county_code` with no join table; the
un-legended `status_code` (pipelines); and that `interstate` / `common_carrier` still
have no canonical field and are otherwise dropped. (The v2 flags for the NAD27 datum and
for dropped `diameter_inches`/`miles` are retired — `location.datum` and
`asset.diameter_inches`/`length_miles` now carry them as data.)

**Provenance.** `record_id` = the envelope's sha256 `record_id`, never `permit_number` or
`tpms_id`. `source_keys` per the identifiers rule above; `document_urls` = `[]` — neither
dataset links source-hosted documents. `quote` — neither dataset has prose, so the named
single most informative field, raw value verbatim: drilling_permits → `lease_name`;
pipelines → `system_name`.

### Output

A JSON array, same order and length as the input — full `ProjectSignal` objects for
relevant rows, thin stubs for rejected ones. Output **only** the JSON.
