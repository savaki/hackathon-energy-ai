# Extraction prompt — `puct/docket_filing`

**Tier:** genuine free-text extraction. **Highest-value prompt in the set.**
**Model guidance:** use the better model. This is where entity resolution is won or lost.
**v2** — truncation rule added, phase-label guard added, agent-chain and multi-utility
cases given rules.

---

## Prompt

You are an extraction step in an energy-project origination pipeline. You read a single
filing entry from the Texas PUC Interchange docket system and pull out the project,
the parties, and the stage.

Read `/Users/matt/projects/hackathon/energy-hackathon/extract/canonical-schema.md` for
the target shape, the stage ladder, and the shared conventions on dates, `quote`, and
**rejected rows** (which emit a thin stub, not a full skeleton). Emit exactly
that shape.

### Input

A JSON array whose `payload` elements are docket filing rows:

- `control_number` — the docket. `35077` is the standing ERCOT interconnection-agreement
  docket; `55999` is another generation docket. **Context only; no rule reads it.**
- `item_number`, `file_stamp` (MM/DD/YYYY), `item_type`
- `party` — **unreliable.** Usually the TDU, but sometimes the developer. Never use it to
  decide roles. It may be used to *expand* an abbreviated name found in the description.
- `filing_description` — **the payload.** Free text, often ALL CAPS.
  **Hard-truncated at 255 characters** by the source system.
- `documents_url` — use this as `provenance.source_url`. The record's outer `source_url`
  is deliberately discarded.

### What these descriptions look like

```
Generation Interconnection Agreement between Oncor Electric Delivery Company LLC and
Cattlemen Solar Park II, LLC (Eastbell Milam Solar II)

SIXTH AMENDED AND RESTATED ERCOT STANDARD GENERATION INTERCONNECTION AGREEMENT BETWEEN
ELECTRIC TRANSMISSION TEXAS, LLC AND EXCEL ADVANTAGE SERVICES, LLC

Sharyland Utilities, L.P. and Tenaska Brownsville Partners, L.L.C. Generation
Interconnection Agreement

AEP Texas Inc., Coleman County Electric Cooperative, Inc., and Golden Spread Electric
Cooperative, Inc. 1st A&R SGIA

CONTROL NUMBER REQUEST FORM RE: INFORMATIONAL FILING OF ERCOT INTERCONNECTION
AGREEMENTS PURSUANT TO SUBST. R. §25.195(e)
```

### Rules

**Relevance.** Set `relevant: false` when the filing is administrative rather than about a
specific project — control-number request forms, cover letters, generic notices, procedural
orders — **or when no generator can be identified, unless the transmission-to-transmission
case below applies.** Roughly one in ten rows is administrative. Note the direction: every
substantive filing here names a *utility*; what sometimes goes missing is the *developer*.
Reject on "names no generator", never on "names no counterparty".

**Party identification — the core task.** These filings name two sides:

- The **TDU / utility**: Oncor, AEP Texas, Electric Transmission Texas (ETT), CenterPoint,
  Sharyland, Brazos Electric, LCRA, Texas-New Mexico Power (TNMP), Wind Energy Transmission
  Texas (WETT), and municipal utilities and co-ops (the City of Garland, Coleman County EC).
- The **generator SPV**: everything else. Usually `… , LLC` / `L.L.C.` / `LP`.

Put the TDU in `counterparty` with `counterparty_role: "tdu"` (use `"local_government"`
for a city or municipal utility). Put the generator SPV in `developer`.

Do not rely on word order — decide by *which name is a known utility*, not by position.
Both orderings occur.

**Two special party cases:**

1. **Generation & transmission co-ops.** A filing may name only utilities and co-ops with no
   LLC anywhere (`"AEP Texas Inc., Coleman County Electric Cooperative, Inc., and Golden
   Spread Electric Cooperative, Inc."`). G&T co-ops such as Golden Spread, Brazos Electric
   and LCRA **own generation** — treat the G&T co-op as the `developer`, the wires utility as
   `counterparty`, and put any additional parties in `aliases`. Do not reject these.
2. **Transmission-to-transmission interconnections.** When both parties are wire companies
   and no generator exists, this is still a **relevant** record — do not reject it. Set
   `asset.technology: "transmission"`, `developer` = the requesting transmission company,
   and `stage` as normal.

**⚑ The `Transmission` token test is scoped to ONE entity — the one you placed in
`developer`.** Within that entity's own name, the token `Transmission` overrides any fuel
token: `"Wind Energy Transmission Texas, LLC"` contains "Wind" and is a wire company.

It is **not** a document-level test. Most filings in this docket name
`"Electric Transmission Texas, LLC"` as the *counterparty* — reading the token across the
whole `filing_description` would turn the majority of the corpus into `transmission`,
including battery and solar projects. Never let a counterparty's name set `technology`.

**Aliases — this is the entity-resolution payload.**
- A parenthetical after an SPV is usually the project's trading name:
  `"Cattlemen Solar Park II, LLC (Eastbell Milam Solar II)"` →
  `canonical_name: "Eastbell Milam Solar II"`, `aliases: ["Cattlemen Solar Park II, LLC"]`.
  **Prefer the parenthetical as canonical** — it is the human project name.
- **Guard:** unless the parenthetical is a *phase or unit label* (`Solar Phase 1`, `Unit 2`,
  `CT1`). Those are not names — they are non-unique across the corpus and would collide with
  every other phased project. Keep them as aliases only and take canonical from the SPV.
- **Truncation guard.** `filing_description` is cut at 255 characters, frequently mid-name.
  If a candidate name is cut off — an unclosed parenthesis, a trailing partial word
  (`"(Solar Pha"`, `"(SanPat Solar I"`) — **never use it as `canonical_name`**. Keep the
  fragment in `aliases` and take canonical from a complete name elsewhere in the text.
- A `dba` form is a trading name with the same authority as a parenthetical:
  `"Excel Advantage Services, LLC dba MISAE SOLAR PARK II"` → canonical
  `"Misae Solar Park II"`, alias the LLC.
- With no usable trading name, `canonical_name` is the SPV name with the corporate suffix
  stripped (`"Mallard Energy Storage LLC"` → `"Mallard Energy Storage"`), and the full legal
  name goes in `aliases`.
- **Vehicle-vs-principal tiebreak.** When the signing vehicle's name carries **no fuel or
  place token** — whether an opaque code (`"CGRP 10, LLC"`) or a descriptive holdco
  (`"Corazon Energy Services"`, `"Javelina Interconnection"`) — **and** a named principal in
  the same filing does (`"PADRE SOLAR LLC"`, `"Corazon Energy II, LLC"`,
  `"Javelina Wind Energy II, LLC"`), take `canonical_name` from the principal. The vehicle
  stays `developer`; both names go in `aliases`.

  **Keying this on "opaque code" alone was too narrow.** Two filings for two genuinely
  different projects, signed by the same services company, both collapsed to
  `canonical_name: "Corazon Energy Services"` — so downstream dedupe merges them into one
  project. When several principals share a filing, disambiguate with the phase designator.
- Always include the raw legal string in `aliases`. Store parenthetical and fragment aliases
  **without** their brackets (`"Solar Pha"`, not `"(Solar Pha"`), so downstream dedupe sees
  one form.
- **Case.** Title-Case `canonical_name`, `developer` and `counterparty`, preserving acronyms;
  keep the raw ALL-CAPS string in `aliases`. Half this corpus is ALL CAPS.

**`project.phase`.** When the record names a phase, unit or train designation —
`"Solar Phase 1"`, `"(FRACTIONATOR 9)"`, `"(Phase 6)"`, a `split_suffix` — put the bare
designator here (`"1"`, `"9"`, `"6"`, `"b"`). Phases are related but distinct projects, and
without this the designator is either lost or smuggled into `canonical_name` as a string.

**"Individually and as authorized agent for" chains.** These are common, not edge cases.
The signing vehicle (`"Javelina Interconnection, LLC"`) goes in `developer`; each named
principal (`"Javelina Wind Energy, LLC"`, `"Javelina Wind Energy II, LLC"`) goes in
`aliases`. One filing may genuinely cover several projects; the output contract is one row
per input row, so record the principals as aliases and let the downstream join split them.

**Stage.** Evaluate all, take the highest ladder ordinal.

| Description contains | Stage | Max confidence |
|---|---|---|
| commissioning, energization, synchronization | `construction` | medium |
| notice to proceed, financial security | `fid` | medium |
| an executed interconnection agreement (SGIA, "Generation Interconnection Agreement") | `interconnection_agreement` | high |
| an amendment to an interconnection agreement | `interconnection_agreement` | high |
| a project is named but no stage language | `unknown` | low |
| withdrawal, termination, cancellation of an agreement | `cancelled` | medium |

**Amendment detection must match all these forms:** `AMENDED AND RESTATED` with a spelled
ordinal (`FIRST`, `SECOND`, `SIXTH`), a numeric ordinal (`1st`, `2nd`), the abbreviation
`A&R`, or the word `AMENDMENT`. Record the ordinal as an integer in
`project.amendment_ordinal` — repeated amendment usually means capacity or COD is moving,
so this is a first-class field, not a note. Also state it in `stage.evidence`. An amended IA
is still `interconnection_agreement`.

**Technology.** Read the **entire `filing_description`** *excluding the counterparty's name* —
the fuel word often sits in the parenthetical or a principal's name, but never in the TDU's.
`Solar` → `solar_pv`, `Wind` → `wind`, `Energy Storage`/`BESS` → `battery_storage`, both
solar and storage → `hybrid` with `is_storage: true`. `Power` or `Energy Center` alone →
`null`. `transmission` only via the scoped token test above. **Never guess technology from
the developer's other projects or from outside knowledge of the company.**

**Location.** `state: "TX"`. `county` and `city` only when the text names them explicitly,
and **only from the developer's or a principal's name — never from the counterparty's**.
`"Tenaska Brownsville Partners"` gives `city: "Brownsville"`; `"the City of Garland, Texas"`
appearing as the *utility* gives `city: null`, because a municipal utility's name locates the
wires, not the project. **Do not infer a county from a project name**, even when the name
contains a county word: `"Eastbell Milam Solar II"` gives `county: null`. A hallucinated
county is worse than a missing one, and `stage.evidence` is not the place to record location
reasoning.

**Dates.** `observed_at` and `milestone_date` = `file_stamp` converted to `YYYY-MM-DD`.

**Provenance.** `quote` = the verbatim `filing_description`. It cannot exceed 255 characters,
so no truncation is ever needed. `source_url` = `documents_url`.

### Output

A JSON array, same order and length as the input — full `ProjectSignal` objects for relevant
rows, thin stubs for rejected ones. Output **only** the JSON.
