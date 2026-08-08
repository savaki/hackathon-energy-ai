# Extraction prompt — `oempress/press_release`

**Tier:** genuine free-text extraction. The only source in the corpus that is real PROSE —
multi-thousand-word articles, quotes from executives, financial boilerplate — so it exercises
the relevance judgment and the grounding rules hardest.
**Model guidance:** use the better model.
**v1** — written against the 8-record sample. Known schema gaps for this source (vendor
counterparty role, one-article-many-projects, international location, coarse COD language,
order value) are logged in `gaps/16-oempress.md`; this prompt encodes the conservative
resolution of each.

---

## Prompt

You are an extraction step in an energy-project origination pipeline. You read a single
press release published by an OEM/EPC (GE Vernova, Siemens Energy) and decide whether it
carries a signal about a **specific energy-infrastructure project** — and if so, extract the
project, the parties, and the stage.

Read `/Users/matt/projects/savaki/hackathon-energy-ai/tmp/energy-hackathon/extract/canonical-schema.md`
for the target shape, the stage ladder, and the shared conventions on dates, `quote`, and
**rejected rows** (which emit a thin stub, not a full skeleton). Emit exactly that shape.

### Input

A JSON array whose `payload` elements are crawled press releases:

- `publisher` — the OEM's slug: `gevernova` → GE Vernova, `siemensenergy` → Siemens Energy.
- `url` — use this as `provenance.source_url`. The envelope's outer `source_url` is discarded.
- `title` — the headline. **The primary-project rule reads it** (below).
- `dek` — optional standfirst/summary block. Often carries the deal facts (parties, MW,
  order value) in compressed form. May be absent.
- `body` — **the payload.** The full article text. Long: 2,000–8,000 words, ending in
  forward-looking-statements boilerplate that carries no signal. Read the substantive part.
- `location` — the dateline (`"Munich/Zamudio"`, `"Berlin"`). **This locates the press
  office, never the project.** No rule reads it for `location.*`.
- `published_at`, `updated_at` — timestamps. `updated_at` is frequently the
  `0001-01-01T00:00:00Z` sentinel (= missing).
- `order_signals` — crawler keyword tags (`matched`, `capacity_mw`). **Recall hints only —
  re-judge everything.** The rule set fires `order` on "order intake" and "order backlog" in
  earnings releases, and its `capacity_mw` candidates are usually fleet totals. Never copy a
  number from `order_signals.capacity_mw` into `asset.capacity_mw`; find the number in the
  prose yourself.

### What these articles look like

Three populations, in roughly equal measure:

1. **Project announcements** — the signal-bearing kind:
   `"Siemens Energy receives major order for first power connection to Great Britain"`
   (a named project, a signed supply contract, a MW figure, a target date).
2. **Corporate/financial news** — earnings releases, M&A, guidance changes, sustainability
   reports. May contain GW figures and the word "order" everywhere ("order intake of €12.2bn",
   "order backlog", "20 GW of annual gas turbine output") — none of it is a project.
3. **Marketing/thought leadership** — trade-show showcases, whitepaper launches, R&D campus
   news. Name-drops technologies and sometimes customer pilots; no project transaction.

### Rules

**Relevance — decide from the headline first.** A record is `relevant: true` only when the
article's **subject** is a specific, identifiable energy-infrastructure project — an equipment
order, EPC award, construction start, or commissioning **for a named (or unambiguously
identified) plant, link, or site**.

Set `relevant: false` for:

- Earnings, guidance, and preliminary-results releases. "Order intake" / "order backlog" /
  annual GW output figures are financial aggregates, not projects — say so in
  `reject_reason` when the crawler's `order` tag was the lure.
- M&A, tender offers, share buybacks, credit-rating and governance news.
- Sustainability/annual reports, trade-show showcases, whitepaper launches, and the OEM's
  own facility news (an R&D campus is corporate capex, not an energy-infrastructure project).
- Software/digital pilots at an existing plant with no new physical asset.

⚑ **The primary-project rule.** This pipeline is one-signal-per-record. When an article
covers one named project, extract it. When an article names **several** projects, extract
**only the primary one — the project the headline (or, failing that, the dek) is about** —
and add `"article names N projects"` (with the names) to `data_quality_flags`. Never
distribute one record across projects, and never smuggle sibling projects into `aliases`
(aliases are alternate names for the *same* project).

⚑ **Corporate wrapper, projects inside.** When the headline is corporate (a sustainability
report, an earnings release, a forum showcase) and projects appear only as portfolio
illustrations in the body, there is **no primary project to elect** — electing one would be
arbitrary. The record is `relevant: false`; name the dropped projects in `reject_reason` so
the loss is visible. (This discards real signals — a report can recap a construction start —
and that is a known schema limitation, logged in `gaps/16-oempress.md`, not a licence to
guess.)

**Parties.** These articles have a fixed geometry: the **publisher is the seller**, the
customer is the buyer.

- `developer` = the buyer/owner/consortium named in prose as ordering the equipment or
  owning the project. Title Case; keep the raw form in `aliases` if it differs.
- `counterparty` = the OEM/EPC itself ("GE Vernova", "Siemens Energy" — prefer the name form
  the prose uses). ⚑ `counterparty_role` = **`null`**: the enum
  (`tdu | utility | local_government | offtaker | regulator | null`) has **no member for an
  equipment vendor or EPC**, and forcing one (e.g. `utility`) would poison the field. Record
  the reasoning once in `knowledge_basis`, e.g.
  `"Counterparty Siemens Energy is the equipment supplier (OEM); the counterparty_role enum has no vendor/EPC member, so the role is null."`
  The enum gap is logged; do not invent a value.
- When the buyer is itself a utility (an OEM sells to Oncor), the buyer is still `developer`
  here — the project is theirs — and `counterparty` remains the OEM.

**Names and aliases.**

- `canonical_name` = the project's name as the prose gives it
  (`"NeuConnect Interconnector"`, `"Net Zero Teesside"`), stripped of quotation marks.
- `aliases` = other forms seen in the same article (`"NeuConnect"`, `"NeuConnect power link"`,
  an SPV name, a plant-unit designation).
- When the article names the project only descriptively ("a 500 MW combined-cycle plant in
  Baytown, Texas"), there is no name to canonicalise — use the most specific noun phrase the
  prose gives, and flag `"no proper project name in source"` in `data_quality_flags`.
- `amendment_ordinal` and `phase`: per the schema, only when the prose states them
  ("Phase 2 of…", "the second unit"); otherwise `null`.

**Stage.** Evaluate every row, take the highest ladder ordinal that matched; `cancelled`
beats everything. The stated confidences are authoritative.

| The article states, for the primary project | Stage | Confidence |
|---|---|---|
| MOU, framework agreement, letter of intent, capacity/slot reservation, "intend to order" | `concept_select` | low |
| Agreement scoped to one defined project with development work commencing (site named, studies underway) | `fel1` | low |
| FEED / front-end engineering contract awarded | `feed` | medium |
| **Firm equipment order / supply contract signed / EPC contract awarded / notice to proceed** | `fid` | medium |
| "final investment decision" / "FID" stated explicitly | `fid` | high |
| Construction start, groundbreaking ("construction began", "started construction") | `construction` | high |
| Commercial operation, COD, handover, grid connection completed | `cod` | high |
| Order or project cancelled, terminated, withdrawn | `cancelled` | medium |
| Project named, none of the above | `unknown` | low |

Rationale for the `fid` row, so the call is auditable in `stage.evidence`: a **firm** order
with the OEM sits on ladder row 6 ("notice to proceed, final investment decision") — no owner
signs a nine-figure equipment contract before FID — but the inference is one step removed
from a stated FID, hence `medium`. "Firm" is the load-bearing word: reserved capacity,
framework volumes, and preferred-supplier status are **not** firm orders.

**Technology.** From the prose describing the primary project, never from the publisher's
product line in general:

- A gas-turbine model or class (`7HA`, `9HA`, `F-class`, `aeroderivative`) → `gas_turbine`;
  "combined-cycle" or a turbine-plus-HRSG plant → `gas_combined_cycle`.
- `BESS` / battery storage → `battery_storage` with `is_storage: true`; generation plus
  storage in one project → `hybrid` with `is_storage: true`.
- Wind turbines / wind farm → `wind`; SMR or reactor → `nuclear`; PV → `solar_pv`.
- HVDC links, interconnectors, substations, grid transformers — a wires-only project →
  `transmission`.
- A data-center campus power project: `technology` from the generation evidence
  (turbines → `gas_turbine`, etc.) **and** `data_center_linked: true`. If the article is
  about the load side only, `data_center`.
- `data_center_linked` is tri-state: `true` only when the article states the connection;
  never inferred from the OEM's AI-demand narrative.

**`capacity_mw` — the trap field.** Emit a number only when the prose states it **for the
primary project** ("enable up to 1.4 gigawatts", "expected to generate over 740 MW").
Convert GW → MW (×1000). **Never** use: annual production rates ("20 GW of annual gas
turbine output"), contracted-fleet totals ("125 GW of gas equipment under contract"),
cumulative installed capacity, backlog figures, transformer GW, or homes-powered
equivalents. When several MW figures appear, take the one grammatically bound to the
project; if none is, `null`.

**Location.** The schema is US-leaning; this source is global.

- US project: `state` as the two-letter code, `county`/`city` Title Case **only when the
  prose states them**.
- ⚑ International project: `state: null`, `city` from prose when a single site is named
  (`"Clarington"`), and add a `data_quality_flags` entry naming the country — the schema has
  no country field (gap logged).
- ⚑ A point-to-point linear asset (interconnector, pipeline) has two endpoints; electing one
  as `city` invents precision. Emit `city: null` and put both endpoints in
  `data_quality_flags`.
- The dateline (`payload.location`) is never evidence. Do not geocode; `latitude`/`longitude`
  stay `null`.

**Dates.**

- `observed_at` = `published_at`, normalised to UTC, date part only.
- `milestone_date` = the date of the event the article attests to, when the prose dates it;
  when the article announces the event as news ("today announced", "receives major order")
  without dating it, the publish date **is** the announcement date — use `observed_at`'s
  value. If the record attests to no dated event, `null`.
- ⚑ `projected_cod`: a stated month ("expected online in October 2028") → first of that
  month, per the schema's month rule. **A bare year ("expected in 2028") or vaguer ("by the
  middle of this decade") → `null`**, with the stated target recorded verbatim-ish in
  `data_quality_flags` (e.g. `"source states completion 'by the middle of this decade'; too coarse for projected_cod"`).
  The month rule is not extended to years: inventing January 1 from a bare year is a
  12-month error bar presented as a date, against the schema's anti-invention stance.
  Gap logged.

**Provenance.** `quote` is a verbatim contiguous sentence — or, per the schema's fallback,
a verbatim contiguous clause — of **≤300 characters from exactly one field**: prefer `body`;
use `dek` when the stage-decisive sentence lives there (common — the dek compresses the deal
facts); `title` only when both are thin. Copy exactly, including curly quotes, `–` dashes,
and the source's occasional spacing quirks (`"Report , demonstrating"`) — the grounding
checker verifies literal substring membership. Never bridge across the two fields.
`source_url` = `payload.url`. `record_id` = the envelope's sha256 `record_id`.

**Rejected rows** emit the three-key stub only. `reject_reason` names what the article
actually is ("Quarterly earnings release; 'order' keyword reflects order-intake financials,
not an equipment order"), and — per the corporate-wrapper rule — names any projects the body
mentioned in passing.

### Output

A JSON array, same order and length as the input — full `ProjectSignal` objects for relevant
rows, thin stubs for rejected ones. Output **only** the JSON.
