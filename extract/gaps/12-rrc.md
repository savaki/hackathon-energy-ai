# Schema gaps surfaced by `rrc/*` (drilling_permits, pipelines)

Source 12 is the first purely oil-and-gas regulator in the corpus, and it pushed on parts
of the canonical schema no earlier source touched. Result of the run: drilling_permits
0/8 kept, pipelines 1/8 kept — the low numbers are the honest projection, but four of the
gaps below are why the one kept record is thinner than it should be, and one is why a
class of genuinely useful signal cannot be represented at all. Each gap ends in a
concrete v3 proposal.

## 1. No midstream member in the technology enum — `transmission` is wires-only

The one kept record is a 30-inch interstate natural-gas transmission segment (commodity
`NGT`, operator Northern Natural Gas). Gas transmission is power-relevant midstream: it is
the fuel-delivery layer a gas-fired plant or a behind-the-meter-gas data center
interconnects to. But the enum's `transmission` is explicitly defined wires-only (and that
definition is load-bearing — it is what keeps "Wind Energy Transmission Texas" from being
a wind farm), so the record falls to `other`, where it is indistinguishable from every
other unclassifiable asset. A downstream query for "gas-delivery infrastructure near my
gas-plant prospect" cannot be written.

**v3 proposal:** add `gas_pipeline` to `asset.technology`, documented as
"natural-gas transmission/delivery infrastructure; never gathering, never crude/liquids"
— keeping `transmission` wires-only. (Rejected alternative: an `asset.sector` axis
(power/midstream/upstream); heavier, and only one source needs it so far.)

## 2. No signal type for fuel supply — the schema models projects, not enablers

`ProjectSignal` presumes the observation is *about a power project*. An RRC record never
is: it is about infrastructure that **enables** power projects (a transmission trunk line)
or about upstream supply (a well). We forced the kept pipeline row into `ProjectSignal`
with `stage: unknown`, but that is a shim — the TPMS row is an inventory entry for an
existing asset, and the generation-shaped stage ladder (fel1 → cod) has no honest rung for
it; the same would be true of a *new* pipeline permit, whose lifecycle
(T-4 application → in service → abandoned) never passes through interconnection or FID.
Upstream drilling permits are rejected outright today, which is correct for origination —
but it means a future "gas supply is being developed near X" signal has nowhere to live
either.

**v3 proposal:** a `signal_kind` discriminator on `ProjectSignal` —
`project` (default) | `fuel_supply` — where `fuel_supply` records relax the stage ladder
to `unknown`/`cancelled` and are excluded from pipeline-stage rollups by construction.
That keeps one record shape while stopping enabler assets from polluting stage queries,
which is the same failure mode the rejected-stub rule exists to prevent.

## 3. County codes with no join table — location is null on every RRC row

Both datasets carry `county_code` as a **numeric code** (`"165"`, `"001"`), never a name.
The schema rightly forbids recalling a code→name mapping from model memory (a hallucinated
county is the schema's canonical nightmare, and `knowledge_basis` authorises outside
knowledge only for relevance, technology, and `data_center_linked` — not location). The
corpus has no code table, so every RRC row — including the kept one — emits
`county: null` and becomes unjoinable to the county-keyed sources (Comptroller, counties,
ERCOT). This is exactly the class of problem `tx_county_centroids.json` solved for
coordinates: a deterministic table applied in code.

**v3 proposal:** ship a static `tx_county_codes.json` (FIPS-style code → county name; the
RRC codes are the three-digit Texas county FIPS numbers) and apply it in the enrichment
stage alongside `geocode.py` — never in the prompt. The extraction keeps emitting `null`
plus the raw code in `data_quality_flags`; enrichment fills the name with a recorded
`county_basis: "code_table"`.

## 4. No coordinate datum field — NAD27 points would silently mix with WGS84

Drilling permits carry `surface_lat`/`surface_lon` in **NAD27**; every other coordinate in
the corpus (TCEQ, EIA 860M, the derived centroids) is WGS84. `location.latitude/longitude`
has no datum slot, so a kept permit row's point would enter proximity joins carrying a
silent 10–100 m Texas datum shift. The prompt's mitigation — carry the point, flag the
datum in `data_quality_flags` — makes the problem visible but not machine-readable.
(Moot for the current sample only because all kept rows were pipelines, which carry no
geometry.)

**v3 proposal:** either `location.datum` (`"WGS84"` assumed when absent, `"NAD27"`
otherwise) or, better, convert NAD27→WGS84 deterministically in the enrichment stage and
record `geo_basis: "nad27_converted"` — consistent with the existing rule that enrichment
always records its own precision.

## 5. Pipeline physical attributes have no home — diameter is the capacity analogue

`diameter_inches`, `miles`, `interstate`, and `common_carrier` are the size, extent, and
regulatory character of the asset — for a pipeline, diameter × mileage plays exactly the
role `capacity_mw` plays for a generator (and deriving MW from them is rightly forbidden).
Today they survive only as a prose `data_quality_flags` entry on the kept row, which no
query can use.

**v3 proposal:** an optional `asset.attributes` object (string/number map, source-typed
keys such as `diameter_inches`, `route_miles`, `interstate`) — extraction copies named
payload fields verbatim, never computes. This also gives `total_depth_ft` /
`surface_acres` a home if drilling permits are ever kept, without widening the core
schema for every source.

---

*Also observed, not schema gaps:* pipeline `status_code` is a single un-legended letter
(`I`/`B`) — worth a source-side legend lookup before v3, since it likely encodes
in-service vs abandoned, which would upgrade the pipeline stage story; and one system name
carries a source typo ("STINNETT **GRUDE** GATHERING SYSTEM"), preserved verbatim in the
quote per the provenance rule.
