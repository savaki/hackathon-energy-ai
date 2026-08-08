# Canonical schema v3 — proposal from the gap-closing source round

**Provenance.** Six new sources (ercot.mora, rrc ×2, counties.legistar,
municipal.socrata, sec.fts, oempress) were crawled live on 2026-08-08, sampled
(78 records across 9 sample files, unbiased + tagged-positives), extracted
against **canonical-schema.v2 unchanged** (prompts 11–16), and validated to
0 issues / 0 ungrounded. Every gap below was hit by a real record in that run;
the per-source evidence lives in `gaps/*.md`. Nothing here is speculative.

## What the new sources added under v2, before any schema change

| Source | Kept | What it uniquely contributes today |
|---|---|---|
| ercot.mora (11) | 8/8 | Monthly *operational reality check* with INR join to the GIS queue; `cod` confirmations; planned-unit SGIA attestation reaching `interconnection_agreement`; caught a synchronized-but-not-COD unit |
| rrc (12) | 1/16 | Gas-transmission enabler signals (NGT trunk lines); honest rejection of upstream wells keeps precision |
| counties (13/13b) | 0/11 | Reject-rule validation: 100% precision on noise, incl. the transit-TIF keyword false positive |
| municipal (14/14b) | 2/20 | `construction`-stage + `behind_the_meter` + street-addressable signals (1.7 MW BTM rooftop PV); every decoy class rejected |
| sec.fts (15) | 7/10 | Company-level `data_center_linked` and counterparty edges; CIK identity; 8-K item-code context |
| oempress (16) | 1/8 | `fid`-stage calls from firm equipment orders; MW from prose; vendor→buyer relationship edges |

Stage-ladder coverage widened: the new sources emitted `cod`,
`construction`, `interconnection_agreement`, `fid`, and disciplined `unknown` —
the first `fid` and prose-derived stages in the corpus.

## Proposed changes, grouped by theme

### 1. Identity and joining (highest value)

- **`provenance.source_keys` (object, per-source typed keys).** Counties
  matter_id/matter_file, MORA unit_code, TPMS_ID, EDGAR accession, Austin
  master-permit number. Today these either corrupt `aliases` or are dropped.
  Three of six sources filed this independently.
- **`identifiers` block: `cik`, `ticker`, `parcel_id`.** The corpus's best
  non-name join keys are currently bare strings inside `aliases`.
- **`location.street_address` + `location.zip`.** The municipal headline gap:
  permits have no project names, so the address/parcel is the only key that
  resolves a site across permits ↔ TCEQ coordinates ↔ agenda prose.

### 2. Signal semantics

- **`signal_level: company | project`** (sec). A filer name and a project name
  share `canonical_name` today with nothing machine-readable separating them.
- **`signal_subject: project | zone | agreement | ordinance | policy`**
  (counties). "Reinvestment Zone No. 12" is a container, not a project;
  merging containers with contents corrupts downstream dedupe.
- **`fuel_supply` / enabler signal kind** (rrc). A gas trunk line enables
  gas-to-power but has no generation lifecycle; today it rides as
  `technology: other` + prose.

### 3. Asset and magnitude

- **Technology enum additions: `gas_pipeline`** (rrc; `transmission` is
  rightly wires-only) and a decision on **gas steam turbines** (MORA `GAS-ST`
  currently collapses to `other`).
- **`asset.declared_value_usd`** (municipal). Permit valuation is the only
  magnitude signal permits carry — a rejected switchgear job carried $3.0M of
  inadmissible-but-suggestive electrical valuation. Needs a 0/1-placeholder
  sentinel rule. oempress order values (€/$) want the same slot + currency.
- **`forecast` block** (mora): `rating_mw` per outlook month — the expected
  availability that is MORA's entire point has no v2 slot.
- **Pipeline physical attributes** (diameter, miles) — the pipeline analogue
  of `capacity_mw`.

### 4. Stage machinery

- **`stage.attested_milestones[]` + `attestation_level: row | cohort`**
  (mora). A section header bundling "Executed SGIA, Air Permit, GHG Permit"
  collapses to one ladder rung today; the bundle is strictly more informative.
- **`deliberation` block** (counties): body, consent-vs-contested,
  disposition. "Abatement denied" has no honest encoding — `cancelled` is
  wrong, the project may proceed.

### 5. Location

- **`location.country`** (oempress). International projects are currently
  indistinguishable from US ones; NeuConnect emitted state=null + flags.
  Two-endpoint linear assets (interconnectors, pipelines) also have no shape.
- **`location.datum`** or a deterministic NAD27→WGS84 enrichment (rrc) — RRC
  coordinates are NAD27 in an otherwise-WGS84 corpus.

### 6. Dates

- **`dates.commercial_operation_year` (int)** (mora, oempress). Year-granular
  in-service data cannot enter `dates.*` without fabricating a month/day; both
  sources chose null over invention, losing real signal.

### 7. Participants

- **`project.participants[]`** with roles, and/or **`counterparty_role`
  additions `vendor`, `epc`** (oempress, municipal). The densest relationship
  press releases carry — who is building it — emits as null today. Contractor
  identity on permits (data-center GCs) has no legal slot either.

### 8. One-to-many (biggest structural change)

- **Allow one record to emit multiple signals** (oempress). A rejected
  corporate-wrapper article contained a dated SMR construction start and a
  740 MW project mention; the one-signal-per-record contract discarded both.
  This changes the result-array contract and validate.py's length check —
  propose `signals: []` per input record rather than one object.

### 9. Documents

- **`provenance.document_urls[]`** (counties agenda PDFs) and an
  **EDGAR document-fetch enrichment** (sec): half the kept SEC rows' quotes
  are company names because the only source prose is a one-line exhibit
  title, while the real evidence sentence is one GET away at `archive_url`.

## Enrichment-stage work (not schema changes)

1. **`tx_county_codes.json`** — RRC county codes → names, deterministically,
   like `tx_county_centroids.json`. Every RRC row is county-null until this
   exists; model recall against numeric codes is forbidden and stayed so.
2. **SEC document fetch** (bounded, robots-verified path already implemented
   in the crawler) to upgrade quotes and enable accession-level dedupe.
3. **NAD27→WGS84 conversion** with `geo_basis` recorded.

## Prompt v-next fixes surfaced by the tagged runs (not schema)

- municipal 14 v1.1: telecom-site decoy row + standby-genset kW floor (a
  cell-tower backup genset currently squeaks into positive class 2).
- counties: weight future samples toward commissioners-court `PrimaryBody`
  items; Dallas committee noise dominates the corpus otherwise.

## Operational findings worth acting on

- **Harris County's Legistar API exposes only a rolling ~30-day agenda
  window** — deal items age out of API reach; the crawler must poll
  continuously (it checkpoints correctly, so scheduled runs suffice).
- **MORA edition 2025-07 has a reshaped Resource Details sheet** (extra
  column, renamed headers) — parsed 21/22 editions; the loud skip is in the
  crawl log and the parser needs a second header variant.
- The validator's numeric-grounding check assumed capacity is always its own
  source field; fixed 2026-08-08 to accept word-boundary matches inside prose
  (`validate.py`), plus a per-result `SOURCE_FACTS` allowlist for
  dataset-level facts (Austin→Travis) so grounding stays strict everywhere
  else.
