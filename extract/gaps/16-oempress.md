# Schema gaps surfaced by source 16 — `oempress/press_release`

v3 proposals. This is the first source with real prose and the first with an OEM on one side
of every transaction, so it hits parts of `ProjectSignal` that the Texas-regulatory sources
never stressed. Each gap below cites the sample record that forced the workaround, and the
workaround the v1 prompt encodes in the meantime.

---

## 1. `counterparty_role` has no member for a vendor or EPC

**Evidence.** Every accepted record from this source has the same geometry: `developer` = the
buyer/owner, `counterparty` = the OEM. For NeuConnect (`18db1800…`), Siemens Energy supplies
a turnkey HVDC system — it is not a `tdu`, `utility`, `local_government`, `offtaker`, or
`regulator`. The nearest member (`utility`) would be actively wrong.

**Workaround.** `counterparty_role: null` plus a `knowledge_basis` note explaining why. This
makes the most information-dense relationship in the whole source — *who is building it* —
unqueryable: a `null` role is indistinguishable from "no counterparty at all".

**Proposal.** Add `vendor` (equipment OEM) and `epc` (engineering/procurement/construction
contractor) to the enum. Zero migration risk: no existing prompt can emit them.

## 2. One article, many projects — the one-signal-per-record contract drops real signals

**Evidence.** GE Vernova's sustainability report (`81f3f3fd…`) contains a **dated
construction-start** for the Darlington BWRX-300 SMR (May 2025), a construction start plus a
capacity figure for Net Zero Teesside (over 740 MW), and the Deep Sky Alpha DAC hub — under a
corporate headline that names none of them. The primary-project rule (primary = the headline's
project) has no project to elect, so the record is rejected and three genuine stage signals
are discarded, recoverable only from the `reject_reason` text. The PUCT prompt already met a
milder form of this (agent-for chains) and shunted principals into `aliases`, which conflates
"same project, other name" with "other project".

**Workaround.** Reject corporate-wrapper articles; name the dropped projects in
`reject_reason`; extract only the headline project when one exists, with
`"article names N projects"` in `data_quality_flags`.

**Proposal.** Let one input record emit an **array of ProjectSignals** (or add a
`secondary_projects: [{name, stage_hint, quote}]` block). The one-row-in/one-row-out contract
is an artifact of the spreadsheet-shaped sources; prose does not respect it.

## 3. International projects — `location` has no country

**Evidence.** NeuConnect spans Great Britain and Germany; Darlington is in Clarington,
Ontario; Net Zero Teesside is in the UK. `state` is meaningless for all of them, and a
reader of the emitted record cannot even tell the project is not in the US. Point-to-point
assets add a second problem: two endpoint sites (Isle of Grain, England; Wilhelmshaven
region, Germany) with no way to represent either, let alone both.

**Workaround.** `state: null`, `city` only for a single named site, country and endpoints
pushed into `data_quality_flags` as free text.

**Proposal.** Add `location.country` (ISO 3166-1 alpha-2, default `"US"` for existing
sources) and consider `location.endpoints: [string]` for linear assets (interconnectors,
pipelines, transmission lines).

## 4. Coarse COD language — bare years and vaguer have no representable form

**Evidence.** NeuConnect states completion "expected to be completed by the middle of this
decade". The wider corpus of OEM releases is dominated by bare-year targets ("expected online
in 2028"). The schema's granularity rule stops at months (`"2026-10"` → `"2026-10-01"`); a
bare year has no rule.

**Workaround (deliberately conservative).** `projected_cod: null`, with the stated target
recorded in `data_quality_flags`. Extending the month rule to years (2028 → `"2028-01-01"`)
was considered and rejected: it manufactures a date with a ±12-month error bar that is
indistinguishable downstream from a stated month, which is exactly the invention the schema's
anti-guessing stance forbids. The cost is real — a year-only COD is a usable origination
signal and we currently drop it.

**Proposal.** Either add `dates.projected_cod_precision: "day" | "month" | "year"` (year →
first-of-year plus the marker), or a parallel `dates.projected_cod_year: int`. Precision
markers keep one field and make coarse dates filterable instead of lost.

## 5. Order value has no home

**Evidence.** NeuConnect: "The order value for Siemens Energy is in the high three-digit
million euro range and will be booked for the current fiscal year." Contract value is the
single best proxy for project scale when MW is absent (grid, services, and BOP orders often
state € but not MW), and it is a direct FID-strength indicator — yet the schema has nowhere
to put it, so it survives only inside `data_quality_flags` free text.

**Proposal.** Add an optional `asset.contract_value: {amount, currency, precision}` (or
`order_value_musd` normalised) populated only when the prose states it. Ranges
("high three-digit million") need a `precision`/`as_stated` string to avoid inventing a
number.

---

## Minor observations (no proposal, worth knowing)

- **`order_signals` precision is low by design.** The `order` keyword fires on "order
  intake"/"order backlog", so every earnings release arrives tagged; its `capacity_mw`
  candidates in this sample were 100% fleet totals or production rates (26 GW online,
  125 GW under contract, 20 GW annual output). The prompt treats the block as recall hints
  only. 7 of 8 sample records were rejects — the sample skews corporate; a crawl filtered to
  the OEMs' project/order newsroom categories would raise yield.
- **Two vendors on one project** (Siemens Energy converter stations + Prysmian cable on
  NeuConnect): a single `counterparty` slot forces a choice; the second vendor lands in
  `data_quality_flags`.
- **`dek` as a grounding field.** The dek frequently carries the deal facts in one sentence;
  the prompt names `body`, `dek`, and `title` as the three legal quote homes. If the
  grounding checker whitelists quote fields per source, it needs all three here.
