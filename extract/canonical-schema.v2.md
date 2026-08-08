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

> **v2.** Revised after nine simulated production runs against real sampled records.
> The runs surfaced 81 defects; the rules below marked **⚑** exist because a run got them
> wrong or diverged. See `FIXES.md` for the evidence behind each.

---

## Shared conventions

| Rule | Why |
|---|---|
| Unknown → `null`, never a guess, never `""` | A hallucinated county is worse than a missing one. Downstream joins must be able to trust a present value. |
| Every non-obvious field carries evidence | Stage calls are contestable. The brief demands "keep the source filings that justify it". |
| `relevant: false` is a first-class result | 4,381 ch380 rows are mostly retail incentives. A prompt that extracts them all is useless. |
| Confidence is `high` / `medium` / `low` | Three bands are defensible from evidence; a 0–100 score is false precision. |
| Verbatim `quote` in provenance | Lets the UI show "here is the sentence this came from" on a single screen. |

### ⚑ Dates — one format, stated once

All `dates.*` values are **`YYYY-MM-DD` strings, or `null`.** Never a full timestamp.

To derive one from a source timestamp: **normalise to UTC first, then take the date part.**
Source values carry mixed offsets (`2019-01-01T12:00:00-05:00` alongside
`2019-01-01T17:00:00Z` for the same instant), so taking the date off the raw string is an
off-by-one for any evening publish time.

**Sentinel values that mean "missing" and MUST become `null`:**

| Sentinel | Where it appears |
|---|---|
| `0001-01-01T00:00:00Z` (and any `0001-01-01`) | .NET `DateTime.MinValue`. ERCOT milestones, TCEQ `affiliation_begin_date`. |
| `""` (empty string) | Everywhere. Applies to **all** string fields, not just dates. |
| `2078-12-31` | Texas Comptroller placeholder for "no set expiration". |

### ⚑ Whitespace normalisation — every string field

Before emitting any string, strip leading and trailing whitespace **including non-breaking and
narrow spaces** (`U+00A0`, `U+202F`, `U+2009`), and collapse internal runs of whitespace to a
single space. A value that is empty after stripping becomes `null`.

This is not cosmetic. Source values such as `"SERENA "`, `"JUPITER POWER "` and
`"SOLARIANT CAPITAL "` are invisibly distinct from their trimmed forms, so left raw they
fragment entity resolution — the same company arrives as two entities and never joins. Five of
fifty-two records in one sample carried such values.

A month-granular source value (`"2026-10"`) becomes the **first of that month**
(`"2026-10-01"`).

### ⚑ `provenance.quote` — never composed

`quote` must be a **verbatim substring of exactly one named source field.** Each prompt
names which field. Never concatenate fields, never build a pipe-delimited digest, never
paraphrase.

When a source has no prose at all (a spreadsheet row), the prompt names the single most
informative field and `quote` is that field's raw value. Max 300 characters; if the chosen
sentence exceeds it, pick a **shorter sentence from the same field** rather than truncating —
truncation breaks the verbatim guarantee.

⚑ When no sentence in the field fits — a single 600-character sentence, or a CV-style bio of
verbless fragments — take a **verbatim contiguous clause** instead. A clause that is a literal
substring still honours the guarantee; a truncated one does not. Both shapes occur often
enough that "pick a shorter sentence" is sometimes unsatisfiable.

### ⚑ Rejected rows — a thin stub, and nothing more

When `relevant` is `false`, emit **exactly these three keys and no others**:

```jsonc
{
  "relevant": false,
  "reject_reason": "Motorcycle dealership expansion; retail, not energy infrastructure",
  "provenance": { "source": "…", "dataset": "…", "record_id": "…", "source_url": "…", "quote": "…" }
}
```

No `project`, no `location`, no `asset`, no `stage`, no `dates`.

This exists because three separate runs diverged on it. Two emitted `stage.value: null`
(not a ladder member); one assigned **real pipeline stages to rows it had just marked
irrelevant** — five `concept_select`, three `fel1`. The result was that a query for "show me
the early-stage pipeline" returned Harley-Davidson dealerships and golf-cart retailers.
An irrelevant row must not be able to claim a stage, because the field does not exist on it.

`reject_reason` should name what the record actually is. When the record genuinely does not
say — boilerplate contract text with no descriptive content — say exactly that
(`"Insufficient description to classify; summary is payment-mechanics boilerplate"`) rather
than inventing an identification.

⚑ **`reject_reason` is also the authorised slot for recording outside knowledge on a
rejection.** A stub has no `knowledge_basis` field, and knowledge-driven *rejections* are as
consequential as knowledge-driven acceptances — over half of one sample's rejections turned
entirely on knowing what a company does. Write it in plainly:
`"Holder Diamondback E&P is a known upstream operator; not generation"`.

### ⚑ Fields not mentioned by a prompt

Any optional field the prompt does not give a rule for is `null` (or `false` for
`is_storage`). A prompt's silence is never licence to infer.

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
    "counterparty_role": "tdu",                    // tdu | utility | local_government | offtaker | regulator | null
    "amendment_ordinal": null,                     // ⚑ 1, 2, 6 … when the filing is an Nth amendment
    "phase": null                                  // ⚑ "b" for 15INR0064B — phases are related but distinct projects
  },

  "location": {
    "state": "TX",
    "county": "Milam",               // ⚑ Title Case
    "city": null,                    // ⚑ Title Case
    "latitude": null,
    "longitude": null,
    "poi_substation": null           // interconnection point of interconnection
  },

  "asset": {
    "technology": "solar_pv",        // see enum below
    "capacity_mw": null,
    "is_storage": false,             // boolean; false unless storage
    "behind_the_meter": null,        // true | false | null when unstated
    "data_center_linked": null       // ⚑ tri-state: null unless the source states it
  },

  "stage": {
    "value": "interconnection_agreement",   // see ladder below
    "confidence": "high",
    "evidence": "Executed Generation Interconnection Agreement filed with PUCT"
  },

  "dates": {
    "observed_at": "2026-08-06",     // when the source published/stamped this
    "projected_cod": null,
    "milestone_date": "2024-03-11"   // the date this signal attests to, or null if none
  },

  // ⚑ Non-stage reasoning lives HERE, never in stage.evidence.
  "knowledge_basis": null,           // string when outside knowledge decided relevance,
                                     // technology, or data_center_linked. e.g.
                                     // "Globitech operates a silicon epitaxial wafer fab in
                                     //  Sherman TX; the record itself is undescriptive."
  "data_quality_flags": [],          // ⚑ source self-contradictions worth surfacing, e.g.
                                     // "county 'Franklin' disagrees with lat/lon, which
                                     //  falls in Montgomery County"

  "provenance": {
    "source": "puct",
    "dataset": "docket_filing",
    "record_id": "…",                // ⚑ the envelope's sha256 record_id, never a source row number
    "source_url": "https://interchange.puc.texas.gov/…",
    "quote": "Generation Interconnection Agreement between Oncor Electric Delivery Company LLC and Cattlemen Solar Park II, LLC (Eastbell Milam Solar II)"
  }
}
```

### ⚑ `stage.evidence` carries stage reasoning only

Do not park location, name, technology, or relevance reasoning in `stage.evidence`. It exists
to answer "why did we call this stage". Everything else goes in **`knowledge_basis`** — which
exists precisely so that outside knowledge can be recorded without corrupting the stage
audit trail. Earlier drafts told prompts to record entity knowledge in `stage.evidence`
*and* forbade exactly that here; `knowledge_basis` resolves the contradiction.

### `asset.technology` enum

`solar_pv`, `wind`, `battery_storage`, `gas_combined_cycle`, `gas_turbine`, `gas_engine`,
`nuclear`, `hydro`, `geothermal`, `biomass`, `coal`, `oil`, `transmission`, `data_center`,
`industrial_load`, `hybrid`, `other`, `null`

⚑ `industrial_load` is for a large electrical *consumer* rather than a generator —
semiconductor fabs, NGL fractionation, electrolysis, air separation, crypto mining. These
qualify as origination signals because they imply new generation, but they are not
generation, and forcing them to `other` loses that distinction.

⚑ `hybrid` is for a single project combining generation and storage
(`"Middlebrook Solar and BESS"`) — also set `is_storage: true`.

⚑ `transmission` is for wires-only assets with no generator. Beware: a **transmission**
company name can contain a fuel word (`"Wind Energy Transmission Texas, LLC"` is a wire
company, not a wind farm). The token `Transmission` in an entity name overrides any fuel
token elsewhere in it.

### `stage.value` ladder

The brief's ladder, plus terminal states. Ordered earliest → latest.

| # | Stage | Typical evidence |
|---|---|---|
| 1 | `concept_select` | Local incentive agreement, land assembly, reinvestment zone, county agenda item |
| 2 | `fel1` | Early screening study requested; permit *application* filed |
| 3 | `fel2_prefeed` | Screening study complete; air permit under review |
| 4 | `feed` | Full interconnection study requested or underway |
| 5 | `interconnection_agreement` | IA signed or filed; SGIA executed |
| 6 | `fid` | Financial security posted, notice to proceed, final investment decision |
| 7 | `construction` | Construction start recorded; commissioning approval sought |
| 8 | `cod` | Commercial operation; status "Operating" |
| — | `cancelled` | Withdrawn, cancelled, or vanished from a queue |
| — | `unknown` | Signal is real but stage is genuinely unstated |

⚑ **Evaluating the ladder.** Where a prompt gives a table of stage conditions, **evaluate
every row, then take the highest ordinal that matched** — never first-match-wins. `cancelled`
and `unknown` are *terminal states, not rungs*: they have no ordinal and cannot be compared
with "above" or "below". A rule saying "never above `unknown`" means "emit `unknown`".

⚑ **`cancelled` beats everything** when the source states withdrawal, termination, or
cancellation, regardless of how far the project previously advanced.

**Confidence rule.**

⚑ **Where a prompt's stage table states a confidence, that value is authoritative — emit it.**
The table encodes source-specific knowledge the general rule cannot: a dated
`approved_for_synchronization` in ERCOT GIS is as good as an explicit statement, because in
that dataset it *is* the statement. Three separate test runs each hit this and each resolved
it differently, so the ambiguity was worth more than the nuance.

For sources with **no** stage table, derive it: `high` when the source states the stage
explicitly (an executed IA, a status column reading `Operating`); `medium` when it follows
directly from a dated milestone; `low` when inferred from prose or context.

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
    "seniority": "director",         // see enum below
    "function": "project_delivery"   // see enum below
  },

  "icp": {
    "band": "strong",                // strong | possible | weak | disqualified
    "reasons": ["Owns project execution incl. EPC scope", "Owner-operator, lean team"],
    "disqualifiers": [],
    "company_type": "developer",       // ⚑ see company-type enum — this drives the band
    "company_type_basis": "bio",       // ⚑ bio | company_name | title | world_knowledge
    "company_type_confidence": "high"  // ⚑ high | medium | low — see the capping rule
  },

  "speaking": {
    "event_name": "POWERGEN International",
    "event_slug": "powergen",
    "session_title": null,
    "topic_tags": ["project_delivery"],
    "topic_tags_basis": "bio",       // ⚑ bio | sessions | none — see below
    "starts_at": null,
    "role": "speaker"                // speaker | moderator
  },

  "provenance": { "source": "conferences", "dataset": "speaker", "record_id": "…",
                  "source_url": "…", "quote": "…" }
}
```

### `person.seniority` enum ⚑ revised

`c_suite` · `board` · `vp` · `director` · `manager` · `ic` · `advisor` · `other` · `null`

| Bucket | Titles |
|---|---|
| `c_suite` | CEO, CTO, COO, CFO, **Chief \<X\> Officer**, President, Group President, Founder, **Managing Partner** |
| `board` | Board Member, Non-Executive Director, Chairman |
| `vp` | VP, SVP, EVP, Vice President, Managing Director, **General Manager**, **Head of** |
| `director` | Director, Senior Director, Associate Director |
| `manager` | Manager, Lead, Superintendent, Principal Engineer with reports |
| `ic` | Engineer, Analyst, Specialist, Scientist, individual consultant |
| `advisor` | Advisor, Senior Advisor, Fellow, Emeritus |

⚑ `General Manager` and `Head of` both sit at `vp` — the earlier split that put GM below
"Head of" was inverted relative to most org charts.

⚑ **`Chief <X>` only reaches `c_suite` when it is an officer title** — i.e. it ends in
*Officer*, or is one of the conventional abbreviations (CEO, CTO, COO, CFO, CIO, CCO). A bare
**"Chief Engineer"**, "Chief Scientist", "Chief of Staff" or "Chief Geologist" is a senior
*technical staff* title, not an executive one: band it `manager` (with reports) or `ic`.
A run banded a *"Chief Engineer & Director of Reliability Outreach"* at a standards body as
`c_suite`. It cost nothing there because the organisation disqualified him anyway — but the
same title at a lean developer yields c_suite + engineering + lean = `strong`, which would be
wrong.

⚑ **"Executive Director" depends entirely on the organisation.**

| Organisation | Meaning | Bucket |
|---|---|---|
| Regulator or statutory body | Board-level statutory appointment | `board` |
| **Non-profit, trade association, industry body** | **The chief executive** | **`c_suite`** |
| Company | Senior management, below VP in most banks and some corporates | `director` |

The literal string rule put non-profit chief executives at `director`, which is wrong on the
merits even where the band was unaffected.

### `person.function` enum

`engineering`, `project_delivery`, `development`, `operations`, `commercial`,
`finance`, `procurement`, `policy_regulatory`, `sales_marketing`, `hr_talent`,
`general_management`, `software_services`, `subsurface`, `academic`, `media_analyst`,
`other`, `null`

⚑ `software_services` is for leadership of a software or technical-services business — the
pure-play c-suite rule says "the company's primary activity", and without this member such a
person falls to `other` for one reader and `general_management` for another.
⚑ `subsurface` covers exploration, geoscience and reservoir roles, which otherwise split
unstably between `engineering` and `other` on any upstream-heavy source.

⚑ `general_management` is for group-level or conglomerate leadership with no single
functional remit — a Group President whose bio spans energy, healthcare and real estate.
**A `general_management` c_suite at a lean owner-operator does NOT reach `strong`**: the
target is the person who owns engineering delivery, not the person who owns the company.
Band them `possible`. Without this bucket such a person maps to `other` by default, and the
whole strong count can hinge on one reader calling it `development` instead.

⚑ **The pure-play c-suite rule.** The far more common case is the CEO or President of a
*single-line-of-business* developer — a thirty-person solar shop, not a conglomerate. Their
function is **the company's primary activity**, normally `development`, unless the bio says
otherwise. They are `general_management` only when the company spans unrelated industries.
<br>
Leaving this unstated was the largest single source of variance observed: three of seven
`strong` records in one 52-person run rested on it, so a reader who mapped pure-play CEOs to
`general_management` would have returned four. That is a 43% swing on one missing sentence.

### `speaking.topic_tags` enum

`data_center_power`, `behind_the_meter`, `gas_to_power`, `interconnection`,
`grid_reliability`, `storage`, `renewables`, `hydrogen`, `lng`, `nuclear`,
`ccs`, `transmission`, `geothermal`, `der_vpp`, `project_delivery`, `finance`, `policy`,
`ai_digital`, `sustainability_generic`, `other`

⚑ Emit `[]` when there is nothing taggable — including when a long bio is entirely about a
non-energy subject. Do not reach for `other` to avoid an empty array.

⚑ **`topic_tags_basis` records where the tags came from**, because the two sources are not
equally good evidence:

| Value | Meaning |
|---|---|
| `bio` | The person's own profile text. Evidence about **them**. |
| `sessions` | Only session titles were available. Evidence about **the panel they sat on**. |
| `none` | Nothing taggable; `topic_tags` is `[]`. |

On a bio-less source every panellist inherits identical tags regardless of what they personally
do — one run tagged an *SVP of Engineering* as `storage`/`finance` purely for sitting on a
storage-financing panel. A downstream query for "project-delivery people" must be able to
exclude `sessions`-derived tags, so this field is required, not optional.

### `speaking.role`

`speaker` or `moderator`. The earlier enum also listed `panelist` and `keynote`; no rule could
ever emit them, so they are removed rather than left as dead values.

---

## ⚑ ICP definition — rewritten

**Target.** VPs of Engineering and project-delivery leaders at **lean** owner-operators and
developers in power and energy infrastructure.

### `icp.company_type` enum — decide this first

| Value | Meaning | Lean? |
|---|---|---|
| `developer` | Develops and owns generation assets; private or small-cap | **yes** |
| `ipp` | Independent power producer | **yes** |
| `asset_owner` | Industrial or corporate owner of **its own generation assets** | **yes** |
| `regulated_utility` | Rate-regulated utility, TSO, DSO — an entity that **owns and operates network assets** | no |
| `state_owned` | National oil/gas/power company, state holding company | no |
| `major` | Supermajor or large-cap integrated energy company | no |

⚑ **The development-arm case.** A large-cap energy company's dedicated renewables or clean-energy
development subsidiary — RWE Clean Energy, TotalEnergies Renewables, BP Lightsource — is
classified on **what the subsidiary does**, not on the parent's balance sheet. If the
subsidiary develops, builds and owns generation, it is `developer` or `ipp`, and therefore
lean. Only classify as `major` when the person's remit is the integrated parent.

**Apply the test, not the example list.** A trading, retail-supply or marketing arm is *not* a
development arm however energy-branded its name — Shell Energy North America supplies and
trades power, it does not develop or own generation, so it stays `major`. The question is
always "does this subsidiary develop, build and own generation", never "does its name sound
like a clean-energy business".
<br>
This exists because a *"Senior Vice President of Engineering"* at RWE Clean Energy — the exact
title and grade the ICP sentence names — was banded `possible` purely because the parent is
large-cap. That is a verdict about a corporate structure, not about the person, and it demoted
the single best-matching contact in a 52-person sample.
| `vendor` | OEM, equipment dealer, technology or software supplier | no |
| `epc_services` | EPC contractor, engineering consultancy, O&M services | no |
| `advisory` | Bank, law firm, consultancy, analyst, press | no |
| `public_body` | Government, regulator, trade association, academia, **and system operators (ISO/RTO): ERCOT, CAISO, PJM, MISO** | no |

⚑ **An ISO/RTO is `public_body`, not `regulated_utility`.** ERCOT owns nothing and builds
nothing — it operates a market. The earlier wording ("network operator") caught it in
`regulated_utility`, which bands its people `possible`; on the merits they are disqualified,
and this recurs for every ISO/RTO speaker in the corpus.

⚑ **`asset_owner` means owning generation, not buying power.** A hyperscaler or manufacturer
that signs PPAs is an *offtaker*, and a controllable industrial load is a *customer* — neither
is an asset owner. Type them `major` or `advisory` as fits. Left loose, `asset_owner` absorbs
every corporate energy buyer and a VP of Engineering at one would reach `strong`.

### ⚑ What "lean" means, operationally

A company is **lean** when it develops or owns assets **and buys engineering execution
rather than employing it at scale**. Test, in order:

1. Is `company_type` one of `developer`, `ipp`, `asset_owner`? If not → **not lean**.
2. Is it rate-regulated, state-owned, or a supermajor? → **not lean**, even though it
   plainly builds and owns assets.
3. Otherwise → **lean**.

Step 2 exists because a national TSO satisfies "builds and owns assets" verbatim while being
the opposite of the target. That contradiction returned 0-or-3 strong records on the same
ten-speaker sample depending on which rule you read first.

### Band table — precedence is top to bottom, first match wins

| Band | Conditions (all must hold) |
|---|---|
| `disqualified` | `company_type` ∈ {`vendor`, `epc_services`, `advisory`, `public_body`} — **regardless of title**. They sell what we sell, or they do not buy at all. |
| `strong` | company is **lean** (per the test above) **and** `function` ∈ {`engineering`, `project_delivery`, `development`} **and** `seniority` ∈ {`c_suite`, `vp`, `director`}. |
| `possible` | `company_type` ∈ {`developer`, `ipp`, `asset_owner`, `regulated_utility`, `state_owned`, `major`} **and** `seniority` ∈ {`c_suite`, `board`, `vp`, `director`} — i.e. right side of the market, but either not lean or an adjacent function. |
| `weak` | Energy sector, but fails the seniority floor or the function fit. |

⚑ Seniority floor now applies to `possible` too. Previously an IC at a developer landed in
the same band as a VP at a supermajor.

⚑ **`company_type_basis`** records how you classified the company:

| Value | Meaning |
|---|---|
| `bio` | The profile text says what the company does |
| `company_name` | The name alone is decisive — `"…Holding Company"`, `"…Regulatory Authority"` |
| `title` | The job title reveals it |
| `world_knowledge` | You knew it from outside the record |

This is not optional. Half of one sample's classifications rested on outside knowledge with
no way to audit them — recording the basis makes those rows filterable and re-checkable.
Outside knowledge **is** admissible; unrecorded outside knowledge is not.

`company_name` exists because a run was forced to log `world_knowledge` for a company whose
own name was most of the evidence, which understates how well-grounded that call was.
Note also that `title` is nearly always useless here — a job title rarely says what the
company does.

⚑ **`company_type_confidence`, and the capping rule.** `high` when the bio, the company name,
or unambiguous public knowledge settles it (Shell, ERCOT, Pattern Energy). `medium` when you
are reasonably but not certainly sure. `low` when you are recalling a company you cannot place
confidently — a thirty-person developer you may be confusing with another.

**A `low`-confidence classification caps the band at `possible`.** It may never produce
`strong` or `disqualified`.

⚑ **Fallthrough when the cap is unreachable.** `possible` has its own conditions, and a capped
record may not meet them — a `low`-confidence `vendor` cannot be `disqualified` (capped) and
cannot be `possible` (wrong `company_type`). **In that case emit `weak`.** Without this the
rule has a hole a run has to invent its way out of.

This exists because the band table is `disqualified`-first, single-valued and mechanical, so on
a source with no bios a single mis-recalled company flips a record between the two extremes with
nothing in between. In one 52-person run, **73% of classifications came from
`world_knowledge` and 0% from a bio — including every one of the seven `strong` records.** An
unhedged memory lookup should not be able to produce a confident verdict at either end.

⚑ **`speaking.starts_at` keeps its full timestamp.** The `YYYY-MM-DD` date rule is scoped to
`ProjectSignal.dates.*`; `PersonSignal` has no `dates` block and session times need the hour.
When several sessions exist, `session_title` and `starts_at` come from the **earliest by
`starts_at`**, not from array position — the arrays are not chronological.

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
