# Canonical extraction schemas

Every source in the corpus is a different shape. Entity resolution and stage inference
only become tractable once each source is projected onto a **single common record** —
that projection is what the extraction prompts do.

Two canonical types, one per track.

- `ProjectSignal` — Track 1 (Project Radar). One *observation about a project* from one source.
- `PersonSignal` — Track 2 (Speaker Signal). One *observation about a person* from one source.

A signal is **not** a project. Many signals resolve to one project downstream. That is
deliberate: extraction never guesses at cross-source identity, it only emits the keys
that make joining possible.

---

## Shared conventions

| Rule | Why |
|---|---|
| Unknown → `null`, never a guess, never `""` | A hallucinated county is worse than a missing one. Downstream joins must be able to trust a present value. |
| Every non-obvious field carries evidence | Stage calls are contestable. The brief demands "keep the source filings that justify it". |
| `relevant: false` is a first-class result | 4,381 ch380 rows are mostly retail incentives. A prompt that extracts them all is useless. |
| Confidence is `high` / `medium` / `low` | Three bands are defensible from evidence; a 0–100 score is false precision. |
| Verbatim `quote` in provenance | Lets the UI show "here is the sentence this came from" on a single screen. |

---

## `ProjectSignal`

```jsonc
{
  "relevant": true,                  // energy-infrastructure project signal?
  "reject_reason": null,             // required string when relevant=false

  "project": {
    "canonical_name": "Eastbell Milam Solar II",   // best human-readable name
    "aliases": ["Cattlemen Solar Park II, LLC"],   // SPVs, alternate names, all seen forms
    "developer": "Cattlemen Solar Park II, LLC",   // sponsor / owner / requesting entity
    "counterparty": "Oncor Electric Delivery Company LLC",  // TDU/utility/government
    "counterparty_role": "tdu"                     // tdu | utility | local_government | offtaker | null
  },

  "location": {
    "state": "TX",
    "county": "Milam",
    "city": null,
    "latitude": null,
    "longitude": null,
    "poi_substation": null           // interconnection point of interconnection
  },

  "asset": {
    "technology": "solar_pv",        // see enum below
    "capacity_mw": null,
    "is_storage": false,
    "behind_the_meter": null,        // true | false | null when unstated
    "data_center_linked": null       // brief's priority lens; null unless stated
  },

  "stage": {
    "value": "interconnection_agreement",   // see ladder below
    "confidence": "high",
    "evidence": "Executed Generation Interconnection Agreement filed with PUCT"
  },

  "dates": {
    "observed_at": "2026-08-06",     // when the source published/stamped this
    "projected_cod": null,
    "milestone_date": "2024-03-11"   // the date this signal itself attests to
  },

  "provenance": {
    "source": "puct",
    "dataset": "docket_filing",
    "record_id": "…",
    "source_url": "https://interchange.puc.texas.gov/…",
    "quote": "Generation Interconnection Agreement between Oncor Electric Delivery Company LLC and Cattlemen Solar Park II, LLC (Eastbell Milam Solar II)"
  }
}
```

### `asset.technology` enum

`solar_pv`, `wind`, `battery_storage`, `gas_combined_cycle`, `gas_turbine`, `gas_engine`,
`nuclear`, `hydro`, `geothermal`, `biomass`, `coal`, `oil`, `transmission`, `data_center`,
`hybrid`, `other`, `null`

### `stage.value` ladder

The brief's ladder, plus terminal states. Ordered earliest → latest.

| Stage | Typical evidence |
|---|---|
| `concept_select` | Local incentive agreement, land assembly, reinvestment zone, county agenda item |
| `fel1` | Early screening study requested; permit *application* filed |
| `fel2_prefeed` | Screening study complete; air permit under review |
| `feed` | Full interconnection study requested/underway |
| `interconnection_agreement` | IA signed or filed; SGIA executed |
| `fid` | Financial security posted, notice to proceed, final investment decision announced |
| `construction` | Construction start recorded; commissioning approval sought |
| `cod` | Commercial operation; status "Operating" |
| `cancelled` | Withdrawn, cancelled, or vanished from a queue |
| `unknown` | Signal is real but stage is genuinely unstated |

**Confidence rule.** `high` only when the source states the stage explicitly
(an executed IA, a status column reading `Operating`). `medium` when it follows
directly from a dated milestone. `low` when inferred from prose or context.

---

## `PersonSignal`

```jsonc
{
  "relevant": true,
  "reject_reason": null,

  "person": {
    "full_name": "Jonathan Cairns",
    "job_title": "Senior Director - Project Delivery",
    "company": "Elevate Renewables",
    "seniority": "director",         // c_suite | vp | director | manager | ic | other | null
    "function": "project_delivery"   // see enum below
  },

  "icp": {
    "band": "strong",                // strong | possible | weak | disqualified
    "reasons": ["Owns project execution incl. EPC scope", "Owner-operator, lean team"],
    "disqualifiers": []
  },

  "speaking": {
    "event_name": "POWERGEN International",
    "event_slug": "powergen",
    "session_title": null,
    "topic_tags": ["project_delivery"],   // see enum below
    "starts_at": null,
    "role": "speaker"                     // speaker | moderator | panelist | keynote | null
  },

  "provenance": { "source": "conferences", "dataset": "speaker", "record_id": "…",
                  "source_url": "…", "quote": "…" }
}
```

### `person.function` enum

`engineering`, `project_delivery`, `development`, `operations`, `commercial`,
`finance`, `procurement`, `policy_regulatory`, `sales_marketing`, `academic`,
`media_analyst`, `other`, `null`

### `speaking.topic_tags` enum

`data_center_power`, `behind_the_meter`, `gas_to_power`, `interconnection`,
`grid_reliability`, `storage`, `renewables`, `hydrogen`, `lng`, `nuclear`,
`ccs`, `project_delivery`, `finance`, `policy`, `ai_digital`, `sustainability_generic`, `other`

### ICP definition (from the brief)

**Target.** VPs of Engineering and project-delivery leaders at *lean owner-operators and
developers* in power and energy infrastructure.

| Band | Meaning |
|---|---|
| `strong` | Owns engineering or project delivery **and** works at a developer / owner-operator / IPP. Hotter still if the talk topic is data-center power, behind-the-meter, or gas-to-power. |
| `possible` | Right company type, adjacent function (ops, development, commercial) — or right function at a utility rather than a lean developer. |
| `weak` | Energy sector but neither the function nor the company type fits. |
| `disqualified` | Vendor, consultancy, EPC selling services, press, academic, government, or trade body. These are competitors-for-attention, not buyers. |

Sales-side roles at vendors are **always** `disqualified`, no matter how senior — the
motion is buying-side origination.

---

## Extraction-tier note

Not every dataset needs a language model, and pretending otherwise burns budget.

| Tier | Datasets | What the prompt actually does |
|---|---|---|
| **Deterministic** | `conferences/event` | Pure field rename. No prompt; mapped in code. |
| **Judgment on structured fields** | `ercot/gis_large_gen`, `ercot/gis_change`, `eia.860m`, `tceq/permit_search`, `conferences/session` | Fields are already parsed. The model classifies technology, infers stage from milestone dates, and decides relevance. |
| **Genuine text extraction** | `puct/docket_filing`, `puct/interconnection_agreement`, `txcomptroller/*`, `conferences/speaker` | Names, aliases, roles and stage live in free prose and must be pulled out. |

The tier drives cost: deterministic and structured-judgment datasets can run a cheap model
in batch; free-text datasets deserve the better model.
