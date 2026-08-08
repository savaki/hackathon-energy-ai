# Prompt defects found by test runs

Recorded as each simulated extraction reports back. Applied in a single consolidated
revision pass once all nine runs are in — editing prompts while agents are mid-run would
make their outputs incomparable.

Severity: **P1** changes what gets extracted · **P2** non-determinism between runs/models ·
**P3** cosmetic or unused-field noise.

---

## Cross-cutting — belong in `canonical-schema.md`, not in individual prompts

| # | Sev | Defect | Fix |
|---|---|---|---|
| G1 | P2 | `provenance.quote` is mandated by the schema but undefined for sources with no prose. A GIS row is a spreadsheet line — there is no sentence to quote. The test run invented a pipe-delimited digest, which will differ across models and runs. | Add a global rule: for structured sources, `quote` = a named field verbatim (e.g. `study_phase`), specified per prompt. Never free-composed. |
| G2 | P2 | Date output format never stated. Payload values are full RFC3339; the schema example shows `YYYY-MM-DD`. Run emitted date-only by analogy — a literal reading gives `2020-12-15T00:00:00Z`. | State once, globally: all `dates.*` are `YYYY-MM-DD`. |
| G3 | P2 | Timezone handling unstated. `edition.publish_date` is `2019-01-01T12:00:00-05:00`; the envelope's `observed_at` is `2019-01-01T17:00:00Z`. Same instant, but "the date part" of each disagrees for any evening publish time. | State: normalise to UTC, then take the date. |
| G4 | P3 | `behind_the_meter` is in the schema but never mentioned by prompt 01. | Add a global default: omitted-from-prompt optional fields are `null`. |

---

## `01-ercot-gis-large-gen.md`

| # | Sev | Defect | Fix |
|---|---|---|---|
| E1 | **P1** | **Stage table contradicts the ladder.** Table order is construction → fid → IA → feed → …, reading as first-match-wins. But the canonical ladder puts `interconnection_agreement` *before* `fid`. For a row with `financial_security_and_ntp == "Yes"` **and** `ia_signed` set, "most advanced" and "first match" give different answers. Records 3 and 5 are exactly that case — masked only because energization approval outranked both. | Reorder the table to match the ladder and state: "evaluate every condition, take the highest on the canonical ladder." |
| E2 | **P1** | **No `cod` condition exists**, yet the data plainly contains operating projects. Mesteno Wind was approved for synchronization 2019-12-12 and is being read in the **July 2026** snapshot — six and a half years synchronised is not "under construction". | Add a `cod` rule: `approved_for_synchronization` set and `projected_cod` in the past relative to `edition.publish_date` → `cod`. |
| E3 | **P1** | **`FIS Started` vs `FIS Completed` unstated.** The condition is just "`study_phase` contains `FIS`", which `"FIS Started"` satisfies. Four of six sampled rows read `SS Completed, FIS Started, No IA`. Strict reading drops all four from `feed` to `fel2_prefeed` — a 4-of-6 swing in the stage distribution hanging on an unstated reading. | State explicitly that `FIS Started` reaches `feed` (the ladder says "requested/underway"), and `FIS Completed` also `feed`. |
| E4 | P2 | **Incoherent source dates have no handling.** Big Star Solar: energised 2022-12, `projected_cod` 2026-01-31, observed 2026-07 — a COD date in the past relative to the snapshot. | Say what a lapsed `projected_cod` means; feeds E2. |
| E5 | P2 | `base_inr` / `split_suffix` are described at length in the Input section and then never used by any rule, and have no schema field. Strongest join key in the corpus, silently dropped. | Add `base_inr` to `aliases` explicitly. |
| E6 | P2 | `milestone_date` tie-break undefined when two dates justify the call. Records 3 and 5 have both energization and synchronization approval. ERCOT's own dates are also out of order (FIS requested 2006-07-21, screening complete 2006-10-02). | State: use the date of the field named by the matched condition; on ties take the latest. |
| E7 | P2 | **Tap interconnections lose real location data.** `poi_substation` rule reads only `poi.substation`, but tap rows (`poi.is_tap: true`) carry no `substation` key and instead populate an `endpoints` array. Two of six rows emitted `null` while parsed endpoint names (`Lytton`/`Holman`, `BONHAM_P8`/`Allens Creek`) sat unused. | Add a tap branch: join `endpoints` names. |
| E8 | P3 | Technology mapping tail is a bare list with no arrows — unclear whether those are `class` values passing through or enum targets. `is_storage` specified only for battery; nothing says `false` vs `null` otherwise. | Write every mapping as an explicit arrow; state `is_storage: false` default. |
| E9 | P3 | Payload fields never addressed and silently dropped: `cdr_reporting_zone`, `planning_guide.*`, `permits.*`, `economic_study_required`, `change_indicators` (one record carries `"COD"`, which looks stage-relevant). The ladder's `fel2_prefeed` row mentions "air permit under review" but the stage table never reads `permits.air`. | Either use them or state they are deliberately unused. |
| E10 | P3 | Bare name suffixes are alias-ish but unhandled: `"Saddle Horn Station Solar SLF"`, the directional `W` in `"Grandview 5 W"`. | Note in the alias rule. |

**Extraction quality itself was good:** 6/6 relevant, 0 schema violations, 0 ungrounded
values, and SPV→project resolution worked (`GRS BESS TEXAS SEVEN, LLC` → `Steelhead Energy
Storage`, carrying INR `27INR0145` as alias).

---

## `07-eia-860m.md`

| # | Sev | Defect | Fix |
|---|---|---|---|
| A1 | **P0** | **`T` and `L` status codes are transposed — a factual error.** Verified against the sample: `status_code: "T"` carries `status_text: "Regulatory approvals received. Not under construction"`, which my table assigns to `L`. The prompt then compounds it by insisting "map `status_code` directly. This is the most reliable ladder in the corpus", overriding the contradicting text. Result: a project placed a rung and a half too low with `stage.evidence` that reads self-contradictory. | Swap: `T` → `fid` / high, `L` → `feed` / medium. |
| A2 | **P1** | **`status_rank` and `status_on_ladder` are listed as inputs and given no rule.** The crawler already computed an ordinal ladder (`P`=1, `T`=3, `V`=5, `OP`=7). That is authoritative, ordered, and would have caught A1 outright. | Use `status_rank` as the primary ordering signal; `status_code` maps to the stage name. |
| A3 | **P1** | **`planned_operation_date` exists in the data but is missing from the prompt's Input list.** `projected_cod` is defined as "`null` unless the row carries an operating date" — naming no field and no format. The field is month-granular (`"2026-10"`). The run guessed correctly and normalised to the first of the month, but both the field identity and the day convention were inferred. | Name the field; state first-of-month normalisation. |
| A4 | P2 | Alias construction is mechanical and produces strings nobody ever wrote: `"Lupinus Solar 2, LLC LP2BA"`, `"Project Matador Gas Plant (PMG) EG041"`. These pollute fuzzy matching. | Only emit the `plant_name + generator_id` alias when `plant_name` lacks a corporate suffix. |
| A5 | P2 | `canonical_name = plant_name` conflicts with "best human-readable name" — record 4's canonical name is the SPV string `"Lupinus Solar 2, LLC"`. | Strip corporate suffixes for `canonical_name`, keep the raw form in `aliases`. |
| A6 | P2 | `provenance.quote` unspecified (same as G1). Run composed `"<plant_name> (<generator_id>): <status_text>"`. | Template it: `quote` = `status_text` verbatim. |
| A7 | P3 | `counterparty_role` never mentioned (only `counterparty`). `prime_mover_code` listed as input, never used — and it disagrees with `technology` on one row (`Natural Gas Fired Combined Cycle` with `prime_mover_code: "CT"` at 57 MW). | Name both; state prime mover is deliberately unused. |
| A8 | P3 | `data_center_linked` is `null` for Fermi America's Project Matador, a data-center-campus power build. Under the current rule 860M will *never* surface the brief's priority lens. | Decide whether name-based inference is allowed here. |

**Extraction quality:** 6/6, all status codes covered by the table, stage spread
`fel2_prefeed` 3 / `feed` 1 / `construction` 1 / `cod` 1. Correct apart from A1.

---

## `02-ercot-gis-change.md`

| # | Sev | Defect | Fix |
|---|---|---|---|
| C1 | **P0** | **`milestone_date` is defined as something that is not a milestone date.** "`observed_at` = `to_publish_date`. `milestone_date` = same." This makes the two fields always identical and *discards the only real milestone date in the row* — one record carried `2019-12-12`, another `2026-07-17`, both overwritten with the publish date. The schema defines `milestone_date` as "the date this signal itself attests to", which is exactly `new_value` on a milestone row. Straight bug. | `milestone_date` = `new_value` when the changed field is a date; else `to_publish_date`. |
| C2 | **P0** | **"`developer` = `null` (the diff row does not carry the interconnecting entity)" is factually false.** One sampled record *is* an `interconnecting_entity` change with `new_value: "McCrae Wind Energy II, LLC"`. The parenthetical justification is wrong on the single highest-value row in the sample — an SPV naming event on a project already at IA. Both the developer name and the alias were discarded. | When `field == interconnecting_entity`: `developer = new_value`, push `old_value` into `aliases`. |
| C3 | **P1** | **The "anything else" fallback throws away the milestone.** A row with `field: approved_for_synchronization` matches no table row, so it falls to "infer from `study_phase` … low" → `interconnection_agreement`. But prompt 01's ladder says synchronization → `construction` / high, and prompt 02's own governing sentence says "set `stage.value` to the state the project is in *after* the change". Principle and table disagree; a cheap model will follow the table and silently downgrade a synchronized project. | Add explicit rows for energization / synchronization / construction-start / financial-security fields. |
| C4 | **P1** | **Table row 3 is unparseable against the data shape.** "`study phase advancing to contain` `IA`" — a diff row carries the *current* `study_phase` as context metadata, never an old/new pair for it. There is no way to detect "advancing to contain IA" from this input. Unusable rule. | Rewrite against fields that actually diff. |
| C5 | P2 | Confidence column contradicts prompt 01 for identical inference (`low` here vs `high` there). Unstated whether these are floors, ceilings, or overrides. | Make confidence a single shared table. |
| C6 | P2 | Capacity has no rule. Prompt 01 forbids emitting `capacity_mw` unless `capacity_stated` is true; diff rows have no such field. The run emitted raw values — precisely the hallucination risk prompt 01 warns about. | State it explicitly. |
| C7 | P2 | Parenthetical splitting produces garbage: `"Wise County Power Repower (CT1, CT2)"` → alias `"CT1, CT2"`, a turbine-unit list. Also undefined whether a comma-separated parenthetical is one alias or two. ERCOT uses parentheses for unit designations as well as alternate names. | Exclude parentheticals matching unit patterns (`CT\d`, `U\d`, digit lists). |
| C8 | P2 | `location`, `counterparty`, `behind_the_meter`, `data_center_linked`, `is_storage` unspecified; the run imported prompt 01's rules by inference. | State inheritance explicitly. |
| C9 | P3 | `quote` unspecified (same as G1). | Template it. |

**Coverage gap, not a defect:** COD slippage gets two paragraphs and a table row as "the most
valuable single signal here" — and **no sampled record exercises it**. That logic is entirely
unvalidated. Needs a targeted sample of COD-change rows before it can be trusted.

---

## `03-puct-docket-filing.md` — the highest-value prompt, and the most defective

| # | Sev | Defect | Fix |
|---|---|---|---|
| P1 | **P0** | **`filing_description` is truncated at exactly 255 chars — 5 of 10 sampled rows are cut off mid-name** — and the prompt says descriptions are "sometimes truncated" then gives no rule. One row ends `"(SanPat Solar I"`; the run promoted `"SanPat Solar I"` to `canonical_name`, which may really be `SanPat Solar II`. **A fabricated project name entering the join key.** | "If a name is cut off by truncation, never use it as `canonical_name`." Also makes the `quote` "truncate at 300 chars" rule dead code — nothing can reach 300. |
| P2 | **P0** | **"Prefer the parenthetical as canonical" breaks on phase labels.** Followed literally, one row gets `canonical_name: "Solar Phase 1"` — a globally non-unique string that collides with every phased project in the corpus. The run overrode it without licence. | Add a guard: unless the parenthetical is a phase/unit label rather than a project name. |
| P3 | **P1** | **"Decide by known utility, not position" was never exercised.** The TDU is named first in **all 9** relevant rows — including the Sharyland row the prompt cites as the tricky case. A naive "first party = TDU" heuristic scores 9/9. The sample cannot validate the rule the prompt is built around. | Sample rows where the SPV is named first before trusting this. |
| P4 | **P1** | **"Individually and as authorized agent for" chains are the dominant shape (4 of 9 rows), not an edge case, and have no rule.** One row's signer is a shared interconnection vehicle while the real generators are two separate SPVs — arguably two projects in one filing, which the "same order and length as input" contract cannot represent. | Decide signer-vs-principal; allow row fan-out. |
| P5 | **P1** | **One row makes two rules contradict.** `"AEP Texas Inc., Coleman County Electric Cooperative, Inc., and Golden Spread Electric Cooperative, Inc. 1st A&R SGIA"` — all three parties are utilities/co-ops, none is an LLC, so by the letter there is **no developer**, forcing a reject; but the relevance rule only permits rejecting *administrative* filings and an executed SGIA is not administrative. The run broke the tie with outside world knowledge the prompt bans elsewhere. | Add a G&T-co-op branch. |
| P6 | P2 | `"1st A&R SGIA"` misses the stage table, which matches only `"AMENDED AND RESTATED" (any ordinal)`. Both the `A&R` abbreviation and the `1st` numeric ordinal fall through. Matched on meaning here; a regex would emit `unknown`. | Broaden the pattern. |
| P7 | P2 | `party` is the TDU on 9 rows and the **developer** on one. Anything trusting `party` as the utility is wrong on that row. The prompt never says to ignore `party`. | State it. |
| P8 | P2 | The `dba` form (`dba MISAE SOLAR PARK II`) is a trading name with more authority than a parenthetical, and is uncovered. | Add it. |
| P9 | P2 | Relevance clause "filings naming no counterparty" is **backwards for this corpus** — every substantive filing names a utility; what goes missing is the *developer*. | Reject on "names no generator". |
| P10 | P2 | The county escape hatch parks location provenance inside `stage.evidence`, corrupting any downstream read of "why did we call this stage". `location.city` has no rule at all — "Brownsville" was visibly discarded. | Separate the fields. |
| P11 | P3 | "Technology from explicit words in the name" — whose name? Canonical, SPV, or full description? Two rows only carry the fuel word outside the canonical name. | Define "the name" as the full description. |
| P12 | P3 | `control_number` is described in the Input section and never used by any rule. | Use or remove. |

---

## `04-puct-interconnection-agreement.md`

| # | Sev | Defect | Fix |
|---|---|---|---|
| I1 | **P0** | **The prompt's own worked example instructs a hallucination.** The example `correction` asserts the generator is `"Wolf Ridge Wind"` and that the parser truncated — but the source text contains **no "Wind" token** and the parser did not truncate. The example can only be produced from outside world knowledge, directly contradicting prompt 03's "Never guess technology from the developer's other projects." A weaker model will pattern-match the example and hallucinate. | Rewrite the example against what the text actually says. |
| I2 | **P1** | **The parser's `confidence` anti-correlates with correctness.** The one wrong record was `confidence: "high"` / `between-and`; the only `"low"` / `dash-abbreviation` record was correct. Confidence measures *pattern-match cleanliness*, not entity-resolution correctness — using it as a triage filter routes the one broken record straight past review. | Do not triage on it; say so. |
| I3 | P2 | `agrees: true` forces `correction: null`, so genuinely useful regex feedback ("dash-abbreviation yields an abbreviated TDU; expand from `party`") **cannot be expressed anywhere**. | Add a `notes` field. |
| I4 | P2 | `parser_check` has slots only for `tdu`/`generator`, but the parser also emits `is_amendment`, `amendment_number`, `kind`, `swapped`, `project_name` — none checkable. The prompt explicitly names an amendment failure mode it then gives no way to report. | Widen the struct. |
| I5 | P2 | `is_amendment` has **nowhere to go** in `ProjectSignal`. Ordinals end up in `stage.evidence` prose, so "which amendment is this" is only recoverable by string-parsing. The brief says repeated amendment is signal — it needs a real field. | Add `amendment_ordinal`. |
| I6 | P2 | Multi-technology naming unhandled: `"Middlebrook Solar and BESS"`. Table gives single-token mappings only. | Add a `hybrid` rule. |
| I7 | P2 | **A transmission-only interconnection was found** (WETT ↔ LCRA TSC) — no generator exists at all. Worse, "Wind Energy Transmission Texas" contains the token "Wind"; a literal technology rule tags a wire company as a wind farm. | Add a transmission branch and a negative-lookahead on "Transmission". |

---

## `05-tceq-permit-search.md`

**Base rate measured: 1 of 8 relevant (12.5%).** 4/8 oil & gas, 2/8 aggregates, 1/8 power.
The filter clearly earns its cost. NAICS was `00000`/`undefined` on 25% of rows, forcing
names-only judgment.

| # | Sev | Defect | Fix |
|---|---|---|---|
| T1 | **P0** | **Degenerate dates.** `affiliation_begin_date` is `"0001-01-01T00:00:00Z"` (a .NET `DateTime.MinValue` sentinel) on **the one relevant record**. Literal compliance emits `observed_at: "0001-01-01"`, silently poisoning every downstream date sort and recency filter. | `0001-01-01` and `""` → `null`, stated globally. |
| T2 | **P1** | `issue_to_name` is `""` on the same relevant record, so `developer = issue_to_name` yields an empty string. **The highest-value row in the sample is also the most sparsely populated** — worth telling whoever owns ingestion. | Empty → `null`. |
| T3 | **P1** | The keyword list over-triggers on bare `energy`: *Plains Eagle Ford **Energy** LLC* is crude-oil midstream. Same trap for bare `power` and `turbine` (compressor-station turbine drivers) — precisely the midstream false positive the prompt elsewhere calls "the single biggest risk". The keyword list and the "do not stretch" paragraph pull against each other. | Frame keywords as *candidate* triggers subject to a midstream veto; call out `energy` as a known decoy. |
| T4 | **P1** | "The holder is a recognisable IPP, utility, or developer" is unbounded, unauditable, and unreproducible — no list, no threshold, no requirement to record which knowledge was used. It also conflicts with T3: Plains, Energy Transfer and Diamondback are all recognisable *energy* companies, just not generation. | Supply an allowlist or drop the clause. |
| T5 | P2 | `city` casing dangles — only `county` gets the title-case instruction, so output carries `"county": "Reeves"` beside `"city": "PECOS"`. Breaks naive city joins. | Title-case both. |
| T6 | P2 | `data_center_linked`: prompt implies binary (`false` default), schema implies tri-state (`null` default). Coin flip. | Pick one. |
| T7 | P2 | The `ACTIVE`-with-"recent"-date stage row **never defines "recent"**. Untested here — every sampled row was `NEW APPLICATION`, so 4 of 5 stage rows are unexercised. | Give it a number (e.g. within 24 months). |

---

## `08-conferences-speaker.md`

**Band distribution: 0 strong / 5 possible / 1 weak / 4 disqualified.** Zero strong records
in ten. The vendor trap caught one clean hit (a Caterpillar-dealer "Sr. Director, Energy
Solutions" whose bio self-convicts with *"provide clients with best-in-class solutions"*).

| # | Sev | Defect | Fix |
|---|---|---|---|
| S1 | **P0** | **The `strong` and `possible` gates contradict each other on regulated utilities.** `strong` requires a company that "builds and owns assets" — a regulated TSO does exactly that and passes verbatim. But `possible` carves out "right function at a large regulated utility rather than a lean developer". Both fire, with no stated precedence. **This one ambiguity is the difference between 0 and 3 strong records in a 10-row sample** — i.e. the entire Track 2 output. | Put "lean" into the strong gate explicitly, or define a regulated/size test. |
| S2 | **P0** | **"Lean" is never defined** and is carrying the whole filter. Headcount? MW? Listed vs private? Absence of in-house engineering? Five speakers were demoted on an undefined word. | Define it operationally. |
| S3 | **P1** | **The input contract does not match the data.** The prompt states the speaker record has no session attached and mandates `session_title`/`starts_at` = `null` — but **7 of 10 payloads carry a populated `sessions` array** with titles, timestamps, and per-session moderator flags. Real present data was discarded by instruction. | Read `sessions`; reconcile with top-level `moderator`. |
| S4 | P2 | `strong` has a seniority floor; `possible` and `weak` do not. So an IC engineer at a lean developer lands in the same band as a VP at a supermajor. | Add a floor to `possible`. |
| S5 | P2 | `quote` "verbatim, max 200 chars" is self-contradictory when the most relevant sentence is 207 chars — truncating breaks verbatim. | Say which constraint yields. |
| S6 | P2 | Topic tags have no escape hatch for a long non-energy bio (one 700-word HR bio). `[]` is only licensed for an *empty* bio, forcing a junk `other` tag. | Permit `[]` for untaggable. |
| S7 | P3 | Seniority enum gaps: "Board Member", "Advisor" bucket nowhere. "General Manager" sits under `director` while "Head of" sits under `vp` — inverted from most org charts. "Executive Director" reads `director` by string but is board-level in reality. | Rework the mapping. |
| S8 | P3 | The event-slug expansion table is presented as exhaustive and omits `gastech-2026` (3 records). Leftover instruction about contact fields describes a schema that does not exist, inviting an invented `email` key. | Complete the table; delete the stale line. |

---

## `09-conferences-session-event.md`

**Heat distribution: 1 hot / 4 warm / 3 cold. keyword-v1 agreement: 3 of 8 (37.5%).**

| # | Sev | Defect | Fix |
|---|---|---|---|
| N1 | **P0** | **The input field inventory is out of date with the data.** The prompt lists twelve payload fields and omits `abstract` — yet **5 of 8 rows carry a substantial abstract**, and it also omits `tracks` (4 rows). Compounding it, the rules say tags come "based on the title" while the purpose section says the prompt "turns a session title into that signal". The only `hot` call in the run rests **entirely on the abstract**; under a strict title-only reading the sample has **zero** hot rows. | Decide title-only vs title+abstract and fix the field list. |
| N2 | **P1** | The heat table has **no bucket for substantive technical content outside the priority lens** — CCS/CCUS, biomethane markets, ministerial policy fit neither `warm`'s list nor `cold`'s. Three rows were coin-flips. | Add a rule: policy/market-structure with no asset content → cold. |
| N3 | P2 | `agrees` is defined only for the *miss* direction; there is no instruction for keyword-v1 firing a **wrong** tag. Two `ai_compute` false positives had two defensible answers. | Define both directions. |
| N4 | P2 | `correction` is free prose but must carry diagnosis *and* proposed rule, sometimes for a miss and a false positive at once. If it feeds automated rule-tuning it should be structured. | `{missed, false_positive, proposed_rule}`. |
| N5 | P2 | Gastech rows have **no per-session URL** — the record-level `source_url` is a bulk API endpoint, so those sessions get no clickable link. The prompt names `url` as a payload field but never says which wins. | State the fallback. |
| N6 | P2 | POWERGEN sessions from **two different conference years (2026 and 2027)** share one `event_slug: "powergen"`, distinguishable only by `session_id`/`starts_at`. Downstream grouping by slug silently merges two events. | Flag for the join layer. |

### keyword-v1 improvements this run identified

1. **`ai_compute` fires on any bare "AI" token — 2 false positives in 3 firings**, including an
   enterprise-procurement-software panel with no power content. Split into `ai_digital`
   (bare token) and `ai_compute` (AI co-occurring *in the same sentence* with a load term:
   data centre, hyperscaler, load growth, MW, behind-the-meter). Only the latter feeds heat.
   **Highest-value fix** — as written, keyword-v1 ranks a supply-chain panel alongside a
   gas-for-datacentres panel.
2. Acronyms missed entirely — `CCS`/`CCUS` in a title matched nothing. Add word-boundary
   acronym matching, and strip agenda-noise prefixes (`"Session 33 : "`) before matching.
3. No reliability lexicon: weatherization, winterization, cold-proofing, critical
   generation, forced outage → `grid_reliability`.
4. No renewable-gas or finance lexicon: biomethane, RNG, biogas → `renewables`;
   offtake, de-risk, FID → `finance`.
5. No EPC lexicon: EPC, modular construction, liquefaction, FSRU, permitting delay →
   `project_delivery`.
6. Title and abstract are unweighted — every miss was a title token, every false positive an
   abstract token. Weight titles higher, or require abstract-only matches to be corroborated.

---

## `06-txcomptroller-agreements.md`

**Base rate: 2 of 14 relevant (14%) — and the brief's core claim is not supported by this
sample.** The prompt's thesis is that ch380 is "the earliest structured signal that exists."
ch380 returned **0 of 8**. Both hits came from **ch312 — the dataset the prompt itself
labels 3.7–4.6 years stale and "history, not news."**

The reason matters more than the count: it is **not** that ch380 is full of retail. It is
that **ch380 rows carry almost no descriptive text to judge on** — in 6 of 8 rows
`project_name` is a verbatim copy of `entity_name`, and `summary` is boilerplate contract
language about payment mechanics. A real data-centre Ch.380 agreement would most likely
present as `"<SPV name>, LLC"` plus a paragraph about sales-tax remittance, and would be
missed the same way. **Fix the text-poverty problem before claiming this is the earliest
signal.**

| # | Sev | Defect | Fix |
|---|---|---|---|
| X1 | **P0** | **The location rules do not fire on ch312 at all — destroying the join key on the only two relevant records in the sample.** ch312 rows have **no `counties` field and no `government_type` field**, so the literal rule yields `county: null, city: null`. Yet every row carries `appraisal_district` (`"Grayson CAD"`, `"Chambers CAD"`) — the county, deterministically — and `government_name` (`"Sherman City"`, `"MONT BELVIEU CITY"`) — the city. The prompt never mentions `appraisal_district`. **The two genuinely valuable records came out unjoinable.** | Map `appraisal_district` → county, `government_name` → city. |
| X2 | **P0** | **World knowledge decided both positives, and the prompt never says whether it is permitted.** Nothing in the Globitech row says "semiconductor"; nothing in the Targa row says "fractionation capacity". A model without that knowledge scores **0/14**. Relevance is therefore non-reproducible across models. | State explicitly whether entity knowledge is admissible evidence — and if so, require it be recorded in `reject_reason`/`reasons`. |
| X3 | **P1** | **The stage table has a hole that swallowed 5 of 8 ch380 rows.** Row 1 covers "Active, effective date within ~2 years"; there is **no row for an Active ch380 agreement older than that** — which is most of the corpus (2016, 2018, 2020, 2021, 2023 here). The run invented `concept_select`/`low`. Also "within ~2 years" of *what* — `observed_at`, run date, or `last_updated`? | Add the stale-Active row; anchor the window. |
| X4 | **P1** | **Stage rows 1 and 3 conflict with no precedence, and the resolution is perverse.** Three rows are Active ch380 *and* carry construction/CO milestones. Row 1 says `concept_select`, row 3 says `fel1`. Taking row 3 moves a 2016 Harley-Davidson dealership *later* on the ladder — under a heading that reads **"Stage — this is the front of the funnel. Never call it late."** | State precedence. |
| X5 | **P1** | **The ch312 "never above `unknown`" rule contradicts the row directly above it.** Three ch312 rows are `Expired`, which the table maps to `cancelled`. Both rules fire. And "above `unknown`" is undefined — `cancelled` and `unknown` are terminal states, not rungs, so "above" has no meaning. | Say what wins for an Expired ch312 row. |
| X6 | **P1** | **`canonical_name` has an uncovered third case hitting 6 of 6 ch312 rows.** In ch312, `project_name` is a *reinvestment zone* name (`"TARGA REINVESTMENT ZONE"`) — neither a real project name nor a repeat of `entity_name`, so neither branch of the rule applies. Run guessed. ALL-CAPS normalisation also unspecified. | Add the zone-name branch. |
| X7 | P2 | **Scope boundary undefined for adjacent heavy industry.** The qualifying bullet lists LNG but not NGL fractionation, which is adjacent and a very large electrical load. Coin flip — and the same question applies to refineries, air separation, steel, chlor-alkali. | Enumerate or give a load threshold. |
| X8 | P2 | **Rejected rows were fully populated** (project/location/stage/dates/provenance) because "emit exactly that shape … including rejections" says nothing about thinness. At 4,381 rows that is a real output-token cost line for golf-cart and theatre records. | Define a thin reject stub. |
| X9 | P2 | `reject_reason` must "name what it actually is" — but some records genuinely do not say. One summary is pure contract boilerplate. Demanding a specific identification **invites fabrication**. | Permit "insufficient description to classify". |
| X10 | P3 | `provenance.record_id` ambiguous: top-level sha256 or `payload.record_number`? `quote` is impossible for ch312 — 12 columns of codes and dollar amounts, no prose at all. The run quoted a bare `entity_name`: verbatim and useless. `"Ignore expiration_date 2078-12-31"` is a dead rule — the placeholder appears in zero rows and the field maps to no output. | Resolve; drop the dead rule. |

---
---

# v2 verification round — residual defects

The v2 prompts were re-run against the identical samples. Fixes that landed are recorded
per prompt; what follows is what the second run *still* found. Numbered `R…` for round two.

## `01-ercot-gis-large-gen.md` — v2 fixes confirmed working

✅ `cod` rule fired on exactly the right record (synchronization approved, `projected_cod`
lapsed relative to the edition) and correctly did **not** fire on the counter-case whose COD
is still ahead of the snapshot. v1 had called that record `construction`.
✅ Tap-interconnection POI recovered `"Lytton / Holman"` and `"BONHAM_P8 / Allens Creek"`;
v1 emitted `null` for both.
✅ `No IA` negative lookbehind and `FIS Started → feed` both fired as intended.

| # | Sev | Residual defect | Fix |
|---|---|---|---|
| R1 | **P1** | **Ordinal 8's `milestone_date` is underspecified.** Condition 8 names two fields (`approved_for_synchronization`, `projected_cod`) and the date rule says "take the latest of them" — which literally yields the *forecast* COD, not the milestone. The run overrode it on judgment. Two runs will diverge. | Scope "latest of several" to `milestones.*` only; name `approved_for_synchronization` explicitly for ordinal 8. |
| R2 | **P1** | **`poi_substation` has no normalisation rule**, and the upstream parser is inconsistent: identical line-tap topologies emit `"Lytton / Holman"` (slash, Title Case, bus suffix stripped) in one row and `"COMANCHE_T8 - SHILOHC"` (hyphen, ALL CAPS, suffix retained) in another, because one was flagged `is_tap` and the other was pre-joined. **These will not join downstream.** | Normalise case and separator; decide whether bus suffixes are stripped. |
| R3 | P2 | **Confidence conflict.** The stage table's ceiling for ordinal 7 is `high`, but the schema says `high` requires the source to *state* the stage — a dated milestone is "follows directly", i.e. `medium`. The schema also says a table confidence is "a ceiling, not a floor", implying `medium`. Every `construction` row in the corpus hinges on this. | Reconcile the table ceilings against the schema's confidence definition. |
| R4 | P2 | **`change_indicators: "COD"` is a landmine.** It is covered by the blanket "deliberately unused" list, but now that a `cod` stage exists a cheap model will take the bait and promote a `feed` row. | Name it explicitly: "a *what changed this month* flag, not a status". |
| R5 | P3 | `split_suffix` still unused — phase B of a project is only recoverable by string arithmetic on the `base_inr` alias. | Emit it, or drop it from the input description. |

**Untested by this sample:** the parenthetical-alias rule and its unit/phase exception (no
sampled row has a parenthetical `project_name`), `relevant: false`, and `cancelled`.

**Accepted trade-off, not a defect:** `quote` is now near-worthless for this dataset — five
of six quotes are one of two `study_phase` strings. That is the verbatim rule working as
designed. The v1 composed digest carried more identifying content but violated the
provenance guarantee. Do not expect the "here is the sentence this came from" UI to be
informative for spreadsheet sources.

## `02-ercot-gis-change.md` — v2 fixes confirmed working

✅ **`milestone_date` fixed on both date-field rows.** A 2019 synchronization approval was
being stamped `2026-07-01` (the publish date); it now reads `2019-12-12`. Marquee fix.
✅ **`developer` recovered** on the `interconnecting_entity` rename row —
`"McCrae Wind Energy II, LLC"`, with the old value in aliases. v1 lost the single
highest-value link in the sample (old SPV → new SPV).
✅ **Unit-designation exception suppressed** the bogus `"CT1, CT2"` alias.
✅ All six `quote` values are now the verbatim `label`; v1 composed all six as
pipe-delimited digests, violating the never-composed rule.

| # | Sev | Residual defect | Fix |
|---|---|---|---|
| R6 | **P0** | **Cross-prompt contradiction introduced by the v2 `cod` fix.** Prompt 01 gained a `cod` ordinal; prompt 02 did not. Diff rows never carry `projected_cod`, so it is always null — meaning **every** synchronization-approval change row satisfies prompt 01's ordinal 8 but is forced to `construction` by prompt 02. The same INR from the same edition emits `cod` from the snapshot stream and `construction` from the change stream. Downstream sees a project going **backwards**. | Add a `cod` row to prompt 02, or state explicitly that the change stream cannot reach `cod` and why. |
| R7 | **P1** | **The new SPV name is not added to aliases.** The developer rule pushes only `old_value`. If the join layer indexes on aliases, the *new* SPV is unfindable — defeating the rule's stated purpose. | Push both old and new into aliases. |
| R8 | P2 | **Alias rules conflict between the two prompts.** Prompt 02 says aliases "must contain `inr` and `base_inr`", full stop; prompt 01 says omit `base_inr` when equal to `inr`. A literal read of 02 duplicates the INR on every non-split row. | Pick one; state it in the schema. |
| R9 | P2 | `milestone_date` is meaningless-but-non-null on 4 of 6 rows — for `_existence` and rename rows it equals `observed_at`, making them look like they carry real milestones. A rename attests to no date; `null` is more honest but the rule forbids it. | Permit `null`. |
| R10 | P2 | **`old_value` has no plausibility guard.** A three-letter token (`"CIP"`) became an alias and will false-match as a join key. | Minimum length / shape guard. |
| R11 | P2 | The COD-slippage rule **never names the actual `field` string**, and is silent on what to emit when a COD moves *earlier*. Still entirely untested — no sampled row has a COD change. | Name the field; handle both directions; sample for it. |

## `07-eia-860m.md` — v2 fixes confirmed working

✅ **The `T`/`L` transposition is fixed and verified.** The `T` row is now `fid` at high
confidence and agrees with its own `status_text`. v1 had it at `feed` — understating a
de-risked 169.6 MW project by two rungs.
✅ `status_rank` served as designed: rank 3 sitting above rank 2 independently confirms
`T` outranks `L`, so even a model carrying the transposed table would have caught it.
✅ Corporate-suffix stripping and junk-alias suppression both fired
(`"Lupinus Solar 2"`; no `"Lupinus Solar 2, LLC LP2BA"`).

| # | Sev | Residual defect | Fix |
|---|---|---|---|
| R12 | **P1** | **`data_center_linked`'s world-knowledge carve-out is unsatisfiable as written** — a defect I introduced in v2. It says to record the basis "the same way prompts 05 and 06 require", but neither prompt has such a convention for this field, and the schema's own ⚑ rule **forbids** parking non-stage inferences in `stage.evidence`. Concrete cost: the Fermi America gas block — plausibly the most data-center-linked row in the corpus — emits `null`. | Give `data_center_linked` its own evidence field, or make it name/entity-string-only. |
| R13 | **P1** | **A geo-vs-county contradiction passes through mute.** One row carries `county: "Franklin"` with coordinates ~200 miles away in Montgomery County. 860M is billed as the cross-check *because* it has lat/lon; a self-inconsistent record should not pass silently, and there is no field to flag it in. | Add a `data_quality_flags` array to the schema. |
| R14 | P2 | A plant *named* `"Gaia Hybrid"` correctly emits `solar_pv`, because 860M splits hybrid plants into one row per generator — but this looks like an extractor error to a reader, and the same `plant_id` will reappear as a `Batteries` row that the join layer must not collapse. | State it explicitly. |
| R15 | P3 | `unit_code` documented with no rule, so it is dropped — on exactly the multi-unit plants whose alias sets need it most. Corporate-suffix stripping is stated only by example (`LLC`); `LP`, `Inc.`, `Ltd.`, `Holdings` undefined, as is whether the comma is stripped. | Enumerate. |

## `05-tceq-permit-search.md` — v2 fixes confirmed working

✅ **Sentinel handled.** A grep of the serialised output for `0001-01-01` returns **zero
hits**. The one affected record is doubly sentinel (both envelope `observed_at` and
`affiliation_begin_date`), and the unknown date did not silently promote or demote its stage.
✅ **The midstream veto and decoy table flipped two calls** that a naive keyword read would
have kept: a crude-oil pipeline facility whose holder is *Plains Eagle Ford **Energy** LLC*
and whose permitted name is `GARDENDALE **STATION**`, and a compressor station whose location
prose contains `ENERGY TRANSFER … STATION`. Both are exactly the bare-`energy`+`station`
trap the table was written for.
✅ **World knowledge used on 3 rows and recorded on all 3**, in the prescribed form.
✅ v1's contract violations all gone: full objects on 7 rejected rows, composed digest
quotes, `counterparty: "TCEQ"`, `data_center_linked: false`, raw-cased `city` beside
Title-Cased `county`.

| # | Sev | Residual defect | Fix |
|---|---|---|---|
| R16 | P2 | `aliases` holds a **case-only duplicate** of `canonical_name` when `ai_permitted_name` equals `re_name`. The rule says "aliases gets the other name form" with no dedup clause. | Case-insensitive dedup against `canonical_name`. |
| R17 | P2 | **A real signal is deliberately discarded.** The one relevant row's `id_number` is `GHGPSDTX258` — a greenhouse-gas PSD permit, which means a combustion source, almost certainly gas. "Technology from the facility name only" forces `null`. Defensible, but a reviewer will read it as an extraction miss. | Either permit permit-type inference or say in the prompt that it is knowingly forgone. |
| R18 | P3 | The `turbine` and `battery` decoy rows were **not exercised** — no sampled record contains either token. Half the decoy table is untested. | Targeted sample. |

---

## ⚑ Cross-cutting defect raised independently by three runs

| # | Sev | Defect | Fix |
|---|---|---|---|
| R19 | **P0** | **The stage tables' confidence ceilings contradict the schema's confidence definition.** The schema reserves `high` for "the source states the stage explicitly" and `medium` for "follows directly from a dated milestone" — and says a table confidence is "a ceiling, not a floor". But prompt 01 ordinal 7, prompt 02 `construction`, and prompt 05 `NEW APPLICATION` all set ceilings that the schema's own rule would derive one band lower. Runs 01, 02 and 05 each hit this independently and each resolved it differently; v1 and v2 disagree on the same record. **Every `construction` row in the corpus hinges on it.** | Decide whether the table ceiling or the schema derivation governs, and say so once in the schema. Recommended: the table is authoritative because it encodes source-specific knowledge the general rule cannot; restate the general rule as guidance for sources without a table. |

## `03-puct-docket-filing.md` — v2 fixes confirmed working

✅ **Truncation guard works.** Five descriptions are exactly 255 characters; three show
visible cut-off (`"(Solar Pha"`, `"(SanPat Solar I"`, `"Greenalia Solar Power Misae III, LL"`).
**No fragment was promoted to `canonical_name`** — each was kept as an alias and canonical
taken from a complete name. The best case: one row's cut name is a *principal* while a
complete `dba MISAE SOLAR PARK II` exists elsewhere in the text, so canonical came out clean.
✅ **Phase-label guard fired once cleanly** — `(Solar Phase 1)` demoted to alias, canonical
from the SPV — and **did not over-fire**: the real project name `(Eastbell Milam Solar II)`
was still promoted.
✅ **G&T co-op rule worked** on the all-utilities row: Golden Spread as `developer`,
AEP Texas as `tdu`, third party into aliases, not rejected.
✅ **`amendment_ordinal` captured on 6 rows**, matching all three forms present: spelled
(`FIRST`/`SIXTH`), ALL-CAPS spelled, and the `1st A&R` abbreviation v1's regex missed.

| # | Sev | Residual defect | Fix |
|---|---|---|---|
| R20 | **P1** | **The schema's own stub contract is self-contradictory** — the prose says "exactly these four keys" and the code block beneath shows three (`relevant`, `reject_reason`, `provenance`). My error. Runs will diverge. | Say three. |
| R21 | **P1** | **Two v2 rules contradict on the same record.** One row's canonical came out `"CGRP 10"` — an opaque code — while `PADRE SOLAR LLC`, a complete human-readable fuel-bearing name, sits in the same string and lands in aliases. The truncation guard says "take canonical from a complete name elsewhere in the text"; the agent-chain rule says "principals go in aliases". Both fire; neither wins. | Tiebreak: when the signing vehicle's name carries no fuel or place token and a principal does, prefer the principal for canonical only. |
| R22 | **P1** | **The `Transmission` override is one careless reading from poisoning the dataset.** Six of nine relevant rows have "Electric Transmission Texas, LLC" as *counterparty*. Read literally, every one becomes `technology: "transmission"`. The run applied it correctly but the prompt never says the override is scoped to the entity in `developer`. | State the scope explicitly. |
| R23 | P2 | **City may be read from a counterparty's name.** The prompt endorses pulling a city from a *developer* name (`Tenaska Brownsville Partners` → Brownsville) but is silent on the counterparty. One row got `city: "Garland"` from "the City of Garland, Texas". | Say which party a city may be read from. |
| R24 | P3 | Truncated-fragment alias formatting unspecified — the prompt writes `"(Solar Pha"` with the paren while parenthetical aliases elsewhere are stored without. Downstream dedupe will care. | Normalise. |

**Correct-but-will-look-wrong:** two rows carry `technology: null` because their names hold no
fuel token, though both are real-world gas. The "never guess from outside knowledge" rule is
what keeps them null. Expect a reviewer to flag these as false negatives; they are not.

## `04-puct-interconnection-agreement.md` — v2 fixes confirmed working

✅ **No hallucination.** The Brazos / Wolf Ridge row emits `technology: null` and
`canonical_name: "Wolf Ridge"` — not "Wolf Ridge Wind". The rewritten example held. Note the
run's warning: *the explicit paragraph is the only thing keeping this right*; the general
"never guess from outside knowledge" rule is weaker on its own because the record genuinely
reads like a wind farm.
✅ **`notes` earned its place** — it carried three observations impossible to express in v1,
including a proposed deterministic rule (expand a dash-abbreviation TDU when it is a
case-insensitive prefix of `filing.party`) and the finding that LCRA and "LCRA Transmission
Services Corporation" must be *separate* known-utility entries, since one owns generation and
the other is the wires subsidiary.
✅ **Transmission-vs-generator handled** on the WETT/LCRA row — the parser's only
`high`-confidence failure, caught because the "don't trust `confidence`" warning was
load-bearing.

## `06-txcomptroller-agreements.md` — v2 fixes confirmed working

✅ **ch312 location recovery works.** Both relevant rows are now joinable:
`"Grayson CAD"` → Grayson / `"Sherman City"` → Sherman, and `"Chambers CAD"` → Chambers /
`"MONT BELVIEU CITY"` → Mont Belvieu (ALL-CAPS normalised before the `" City"` strip).
**No ch312 row came out with null location** — in v1 the two most valuable records in the
sample were unjoinable.
✅ **Entity knowledge used and recorded** on both hits, verbatim in `stage.evidence`.
Without it both would score zero.
✅ Thin stubs on all 12 rejections.

---

# ⚑ v3 fix list — defects introduced or left by v2

| # | Sev | Defect | Fix |
|---|---|---|---|
| R25 | **P0** | **The `Transmission`-beats-fuel-token rule has no stated scope — flagged independently by the 03 and 04 runs as the highest-severity latent defect in the set.** Read literally against the whole `filing_description`, every row whose *counterparty* is "Electric Transmission Texas, LLC" becomes `technology: "transmission"` — six of nine rows in one sample, three of eight in the other, including a BESS project. It is only correct as a per-entity test on the party placed in `developer`, applied at document level only when no generator exists. The schema's ⚑ note gets this right; prompt 03's technology paragraph does not. | Scope it explicitly to `developer`. |
| R26 | **P0** | **The relevance rule contradicts the transmission special case.** Prompt 03 says reject when "no generator can be identified"; special case 2 says emit a full record for transmission-to-transmission filings, which by definition have none. Prompt 04 then shows a rich `parser_check` for exactly such a row — but a rejected row is a thin stub that cannot hold one. | Add "unless the transmission-to-transmission case applies" to the rejection clause. |
| R27 | **P0** | **Two ⚑ schema rules are in direct conflict.** The schema says `stage.evidence` carries **stage reasoning only**; prompts 05, 06 and 07 require entity/relevance knowledge to be recorded there. Every knowledge-driven call currently violates one rule or the other. Raised by the 06 and 07 runs. | Add a dedicated `evidence` block (or `knowledge_basis` field) outside `stage`. |
| R28 | **P1** | **Knowledge-driven *rejections* are unauditable by design.** Six of twelve comptroller rejections turned entirely on outside knowledge, but a thin stub has no `stage.evidence` to record it in. The run put it in `reject_reason` — the only slot available — which the prompt does not authorise. Negative calls are as consequential as positive ones. | Authorise `reject_reason` as the recording slot, explicitly. |
| R29 | **P1** | **"exactly these four keys" but the code block shows three** (`relevant`, `reject_reason`, `provenance`). My error; flagged by both the 03 and 06 runs. A validator written against "four" would fail every stub. | Say three. |
| R30 | P2 | **`asset.technology` has no value for a large industrial load.** The relevance list admits semiconductor fabs and NGL fractionation; the enum holds only generation plus `transmission`/`data_center`. One run emitted `other`, noting `null` was equally defensible. | Add `industrial_load`. |
| R31 | P2 | **The verbatim-quote rule occasionally guarantees an uninformative quote** — one row's only sub-300-char sentence is `"Grant in the amount of $74,921.00"`. Another's entire summary is one 600-char sentence, forcing a sub-sentence clause that is a verbatim substring but not a sentence, arguably outside the rule. | Permit a verbatim clause when no sentence fits. |
| R32 | P2 | `agreement.swapped` is **absent**, not `false`, on most rows — but prompt 04's worked example shows it present. Absent ≠ false, and the example does not match the sample it ships with. | Fix the example. |
| R33 | P2 | **Case normalisation unspecified for party fields.** The `MISAE SOLAR PARK II` → Title Case example is given only for canonical names, not `developer`/`counterparty`. Half the corpus is ALL CAPS. | State it once. |
| R34 | P3 | One run added `"WETT"` as an alias from world knowledge — a defensible entity-resolution aid, but the string does not appear in the text, which is inconsistent with the strict no-outside-knowledge posture applied to technology. Flagged rather than hidden. | Decide whether abbreviation aids are permitted. |

**Untested paths after two rounds:** the Expired-**and**-relevant ch312 branch (no sampled row
is both), COD slippage, `turbine`/`battery` decoys, parenthetical aliases in ERCOT GIS,
`relevant: false` in ERCOT, and `cancelled` outside the vanished case.

## `09-conferences-session-event.md` — v2 fixes confirmed working

✅ **Adding `abstract` to the contract was decisive.** `evidence_from` came out
**title 5 · abstract 3 · tracks 0** — the abstract **flipped the heat on 3 of 8 rows, and on
two of them in opposite directions**: it rescued a biomethane session that the title alone
would have scored cold, it is the entire basis for the one `hot` call, and it *demoted* an
"AI" session by proving it was enterprise procurement rather than powering AI. v1 was scoring
these blind.
✅ **The policy-without-assets clause closed its gap** — a ministerial/diplomacy panel went
`cold` with no stretching.
✅ Structured `keyword_check` produced **6 concrete implementable rules**, and confirmed
keyword-v1 is badly under-firing: zero matches on 5 rows (3 of them warm/hot), and both of
its non-empty results were false positives.

| # | Sev | Residual defect | Fix |
|---|---|---|---|
| R35 | **P1** | **`event_edition` is wrong for half the corpus — my v2 fix backfired.** Gastech slugs already carry the year (`gastech-2025`, `gastech-2026`); POWERGEN's does not. Grouping by `(event_slug, event_edition)` unifies POWERGEN 2026/2027 correctly but splits Gastech into two unrelated event families — the exact failure the field was added to prevent. Compounded: `event_name` derives from the slug while `event_edition` derives from `starts_at`, so a session slipping a year boundary emits `"Gastech 2026"` with edition `"2027"` and no rule says which wins. | Derive a `event_series` (slug with any year stripped) and keep `event_edition` from `starts_at`. |
| R36 | **P1** | **`evidence_from: "tracks"` is unreachable (0/8) and tracks are actively misleading** where topically loaded — `"Natural Gas & LNG"` on a pure diplomacy panel, `"Hydrogen & Low Carbon Fuels"` on a biomethane session with no hydrogen. A run that took them seriously would mis-tag both. | Demote tracks to tie-breaker; state that a track alone never sets heat. |
| R37 | **P1** | **`keyword_check` has a namespace collision.** `topic_signals.matched` uses keyword-v1's vocabulary (`ai_compute`, `data_centre`), which is **not** the canonical enum (`ai_digital`, `data_center_power`). The prompt says "fill with tag names" without saying which namespace. The run put v1 names in `false_positive` and canonical names in `missed` — **downstream cannot join those arrays without a crosswalk that does not exist.** | Define the crosswalk; label each array's namespace. |
| R38 | P2 | **The cold bucket still does not cover corporate-function sessions.** A serious technical session on enterprise AI in procurement is not networking, ceremony, generic sustainability, or policy. It was forced cold on a single clause. An "AI" session landing cold is exactly what a reviewer will challenge. | Add an explicit bucket: digital, supply chain, procurement, cyber, HR. |
| R39 | P2 | **The hot/warm split between two gas rows is the run's inference, not the prompt's.** Both are gas abstracts whose only AI reference is a one-clause demand driver; they were split on whether the asset is power generation (hot) or LNG liquefaction (warm). The prompt supplies no such test. If "AI-driven demand anywhere → hot" is intended, hot becomes 2/8 and "hot is rare" starts to break. | State the test. |
| R40 | P2 | **`agrees: true` gags the feedback channel**, and one `proposed_rule` per record loses rules. Two rows needed the same `ai_compute` fix plus an independent `lng` miss; only spreading them across records got both out. On a batch of one, a rule is silently dropped. | Make `proposed_rule` a list; permit it on `agrees: true`. |
| R41 | P2 | **`other` vs `[]` is inconsistent across the two conference prompts** — prompt 09 says use `other` when nothing fits, the schema's speaker section says emit `[]` and explicitly not to reach for `other`. | Unify on `[]`. |

**Publisher-dependent quality, worth naming:** POWERGEN and EGYPES rows carry **no abstract at
all** (3 of 8). Since the abstract is what rescues policy-shaped titles, heat quality is now a
function of publisher — a policy-shaped title with no abstract always scores cold.

---
---

# Infocast run — a new source, and what it exposed

52 newly harvested Infocast speakers scored against prompt 08. **7 `strong`, 10 `possible`,
7 `weak`, 28 `disqualified`** — against **0 `strong` in 10** from the Gastech/Clarion sample.
The venue is genuinely better targeted. But the run exposed defects the earlier samples could
not, because Infocast publishes **no bios at all**.

| # | Sev | Defect | Status |
|---|---|---|---|
| R42 | **P0** | **A large-cap parent demoted the single best-matching contact in the file.** A *"Senior Vice President of Engineering"* at RWE Clean Energy — the exact title and grade the ICP sentence names — was banded `possible` because RWE was bucketed `major`. That is a verdict about a corporate structure, not about the person. | **fixed** — development-arm rule: a large-cap's dedicated development subsidiary is classified on what the subsidiary does. |
| R43 | **P0** | **The pure-play c-suite case was unstated.** The schema excludes *conglomerate* Group Presidents via `general_management`, then says nothing about the far more common CEO/President of a thirty-person developer — while listing `c_suite` as strong-eligible. **Three of the seven `strong` records rested on this reading**; a reader mapping pure-play CEOs to `general_management` returns four. A 43% swing on one missing sentence. | **fixed** — pure-play c-suite takes the company's primary activity as its function. |
| R44 | **P0** | **No way to express company-type uncertainty, and the band table amplifies the guess.** `company_type` is required, single-valued and feeds a first-match-wins table with no `unknown` and no confidence. On a bio-less source that converts a memory lookup into a `strong`/`disqualified` verdict with nothing in between. **73% of classifications came from `world_knowledge`, 0% from a bio — including all seven `strong` records, making the entire strong list unauditable.** | **fixed** — `company_type_confidence`; `low` caps the band at `possible`. |
| R45 | P2 | **`session_title` = "first entry in `sessions`" is order-dependent, not chronological.** One speaker's array runs 2026-08-19 then 2026-08-18, so he gets the later session as his headline and a "Topic to be Announced" placeholder as `session_title`. | **fixed** — earliest by `starts_at`. |
| R46 | P2 | **`Chief <anything>` → `c_suite` over-captures.** A *"Chief Engineer & Director of Reliability Outreach"* at a standards body is technical staff, not c-suite. Harmless here (`public_body` → disqualified) but at a developer it yields c_suite + engineering + lean = `strong`. | **fixed** — `Chief <X>` reaches c_suite only as an officer title; bare Chief Engineer/Scientist is manager or ic. |
| R47 | P2 | **`Executive Director` is carved out only for regulators.** Nonprofit chief executives (TAEBA, TEPRI) fall to `director` by the literal rule. Harmless here, wrong on the merits. | **fixed** — Executive Director now resolves by organisation type: regulator→board, non-profit→c_suite, company→director. |
| R48 | P2 | **`Managing Partner` is absent from the seniority enum.** Two records; mapped to `c_suite` by analogy. | **fixed** — `Managing Partner` added to `c_suite`. |
| R49 | P2 | **Topic tags are panel-uniform.** With no bio, tags derive from one shared session title, so every panellist gets identical tags regardless of what they personally do — an SVP of Engineering tagged `storage`/`finance` for sitting on a storage-financing panel. Downstream "find me project-delivery people" queries on `topic_tags` will be noisy. | **fixed** — `topic_tags_basis` (bio / sessions / none) is now required, so panel-derived tags are filterable. |
| R50 | P3 | **The `event_name` table does not cover new publishers** and its fallback is wrong: "title-case the slug" yields *"Texas Clean Energy 2026"*, not *"Infocast Texas Clean Energy Summit 2026"*. Every new publisher needs a manual patch. Should be config, not prompt text. | **fixed** — moved to `event_names.json`; an unknown slug now emits `null` instead of a guessed name that would create a second event identity. |
| R51 | P3 | **No whitespace-normalisation rule for `company`.** Five source values carry trailing or non-breaking spaces (`"SERENA "`, `"JUPITER POWER "`). Left raw they fragment entity resolution; the `""` → `null` rule does not cover them. | **fixed** — global whitespace rule incl. U+00A0 / U+202F; validator enforces it. |

**The structural finding:** vague titles have no resolution path on a bio-less source. The
prompt says a vague title "must be resolved from the bio". Three records with titles like
*"Senior Director"* and *"Vice President"* were resolved by company inference instead. It cost
nothing here only because all three were disqualified on company type anyway — luck, not design.

---

## Residual items from earlier rounds — now closed

| # | Fix applied |
|---|---|
| R1 | `milestone_date`'s "latest of several" is scoped to `milestones.*`; `projected_cod` is a forecast and never a milestone. Ordinal 8 names `approved_for_synchronization` explicitly. |
| R2 | `poi_substation` normalised — Title Case, `" / "` separator, trailing bus suffixes (`_T8`, `_P8`) stripped — because the upstream parser emits the same physical line-tap two different ways. |
| R4 | `change_indicators` named as a trap in its own callout: a value of `"COD"` means *the COD moved*, not that the project reached commercial operation. Now that a `cod` stage exists, the blanket "deliberately unused" list was not enough. |
| R5 | `split_suffix` → `project.phase`, a real field. Previously the phase was only recoverable by string arithmetic against the `base_inr` alias. |
| R14 | A plant *named* `"Hybrid"` does not take `technology: hybrid` — 860M splits hybrid plants one row per generator, and the join layer is warned via `data_quality_flags` not to collapse them. |
| R15 | Corporate-suffix list enumerated (`LLC`, `L.P.`, `Inc.`, `Ltd.`, `Holdings`…); `unit_code` now goes in aliases, on exactly the multi-unit plants whose alias sets were weakest. |
| R16 | Aliases deduplicated case-insensitively against `canonical_name`. |
| R17 | A `GHGPSD…` permit number is a combustion signal, so a power project carrying one with no other fuel word is `gas_turbine`, recorded in `knowledge_basis`. Previously this real signal was knowingly discarded. |
| R34 | Aliases must be text-derived — an outside-knowledge abbreviation goes in `notes`, not `aliases`, matching the strict posture already applied to technology. |

**Still open, and not closable by editing prompts:** R18 (`turbine`/`battery` decoys unexercised),
R11 (COD slippage untested), and the Expired-**and**-relevant ch312 branch. All three need
adversarial samples containing rows the corpus does not currently have — a sampling problem,
not a prompt problem, and worth doing before those rules are trusted in production.

---

# v3 verification round

## `05-tceq-permit-search.md` — v3 fixes confirmed

✅ **GHGPSD rule fired** — technology moved `null` → `gas_turbine` on the one relevant record,
with the reasoning in `knowledge_basis` rather than `stage.evidence`.
✅ **Alias dedup worked** — `"PECOS POWER PLANT"` no longer duplicates the Title-Cased
`canonical_name`.
✅ **Sentinel still nulled** — zero occurrences of `0001-01-01` in the output.
✅ Base rate held at exactly 12.5%, and the decoy table again caught the two bare-`energy`
midstream records.

| # | Sev | Defect | Fix |
|---|---|---|---|
| R52 | **P1** | **My geocoding enrichment writes fields the schema does not document, so re-running extraction silently strips them.** The v3 run removed `location.geo_precision` as an undocumented field — correctly, by the schema's own "silence is not licence to infer" rule. `geo_precision`, `geo_basis` and `geo_reliable` are legitimate *enrichment-layer* outputs from `geocode.py`, but nothing says so. **Pipeline-ordering bug as much as a schema bug:** enrichment must run *after* extraction, and the schema must declare which fields belong to which layer. | Document the enrichment block in the schema; re-run `geocode.py` after every extraction round. |
| R53 | **P1** | **R17 over-claims and should be partly reverted.** A GHGPSD permit number means a large *combustion* source — it does **not** mean a turbine. Boilers, reciprocating engines, cement kilns, landfills and ethanol plants all draw GHGPSD numbers. v2's `null` was honest; v3 is more useful and less true. Worse, `knowledge_basis` is now filled with a rule-following note rather than actual outside knowledge, which misuses the field's stated purpose. | Record the combustion signal in `knowledge_basis` but leave `technology` `null` — there is no generic "gas" enum member to promote to, and inventing a specific one is a guess. |
| R54 | P2 | **`aliases` is being used as an identifier bag.** `RN112090626` and `GHGPSDTX258` are registry and permit numbers, not name forms, so downstream resolution matching on `aliases` compares a permit number against a project name. It works only because nothing else emits those strings. | Split `aliases` (name forms) from `identifiers` (registry keys). |
| R55 | P2 | **The single relevant record has no date and no developer** — `issue_to_name` is `""` and both payload and envelope timestamps are the sentinel, so the highest-value row in the batch is un-orderable and un-attributable. Root cause is the prompt's `observed_at` = `affiliation_begin_date` rule, which discards the envelope `observed_at` that is a real timestamp on the other seven records. | Fall back to the envelope `observed_at` when the payload date is a sentinel. |

## `01-ercot-gis-large-gen.md` — v3 fixes confirmed

✅ **`project.phase` populated** on the one split record (`08INR0019B` → `"b"`), with both
`inr` and `base_inr` in aliases; the other five correctly omit `base_inr` because it equals
`inr`.
✅ **`poi_substation` normalisation collapsed the tap/pre-joined split** — the two halves of
the exact defect now emit the same shape (`Lytton / Holman`, `Bonham / Allens Creek`,
`Comanche / Shilohc`).
✅ **`milestone_date` scoping is unambiguous.** The one multi-field record took the latest
milestone (2019-12-12, not 2019-11-26), and the `cod` record correctly took its
synchronization date rather than its 2026 forecast COD.
✅ Stage table confidences emitted verbatim rather than re-derived — the R19 fix holding.
✅ `change_indicators: "COD"` correctly ignored.

**The ladder resolved the one genuinely contested record cleanly:** Mesteno Wind has
synchronization approval (ordinal 8's first condition) but a `projected_cod` *after* the
publish date, so ordinal 8 fails and 7 wins → `construction`. Big Star Solar has both, with a
lapsed COD → `cod`. That is the distinction the v2 fix was written to make.

| # | Sev | Defect | Fix |
|---|---|---|---|
| R52b | **P1** | **Independent confirmation of R52** — this run also stripped the geocoder's `latitude`/`longitude`/`geo_*` fields, and was right to: under the prompt's "lat/lon are `null`, no extra keys", a populated `latitude` on a source with no coordinates is exactly the hallucinated-value failure the schema's first convention forbids. Two agents reached the same conclusion independently. | As R52 — declare the enrichment block, and re-run `geocode.py` after extraction. |
| R56 | **P1** | **`data_quality_flags` has no rule in any prompt**, so its content is entirely invented per-run. This run flagged four things on five records under a self-devised threshold, and suppressed a fifth pattern it judged normal. **That threshold is the model's, not the prompt's — two runs will not agree.** Now the largest remaining variance source in prompt 01. | State what qualifies, or mandate `[]`. |
| R57 | P2 | **The `poi_substation` ⚑ paragraph reads as formatting, not as an override.** The mechanics only instruct joining endpoints when `is_tap` is true; one record has `is_tap: false` with a pre-joined hyphenated substation, so a literal reading emits it untouched — which is what the earlier run did. Only the ⚑ rescues it. | Say explicitly: the rule applies to `poi.substation` regardless of `is_tap`; a hyphen-separated value *is* a tap. |
| R58 | P3 | Title Case is not canonicalisation: `"SHILOHC"` → `"Shilohc"` preserves a truncated bus mnemonic, so the "identical points join" goal holds only if every source spells it identically. | Accept, or add a substation alias table. |
| R59 | P3 | `knowledge_basis` is unreachable from this prompt — every rule is mechanical — but nothing says so, leaving a reader to wonder whether `"Eon"` → E.ON warrants an entry. | State it. |

**Not a prompt bug, but a real entity-resolution problem:** one `interconnecting_entity` is the
bare token `"Eon"`, which becomes both `developer` and an alias and will fragment against
`E.ON` / `E.ON Climate & Renewables` elsewhere in the corpus.

## `02-ercot-gis-change.md` — **my v3 fix was a regression, now reverted**

| # | Sev | Defect | Fix |
|---|---|---|---|
| R60 | **P0** | **The v3 `cod` row I added to prompt 02 manufactured the contradiction it was meant to remove.** Verified against the snapshots: in **v2 both prompts said `construction`/high** for INR 16INR0081 — they *agreed*. The genuine `cod` case (21INR0413 Big Star Solar) does not appear in the change sample at all. My proxy gate ("study_phase past IA") is *always* true when synchronization approval exists — you cannot be approved to synchronise without an IA — so it collapsed to "any synchronization row → `cod`", killed the table's own `construction` row, and made one INR emit `cod`/medium here against `construction`/high from the snapshot stream. | **reverted** — the `cod` row is removed and the prompt now states explicitly that the change stream *cannot* reach `cod`, because a diff row carries no `projected_cod` and therefore cannot replicate prompt 01's lapsed-COD test. The terminal state is the snapshot's job; this stream reports transitions. |

✅ Confirmed working: `milestone_date` null on 4 of 6 rows (v2 stamped all four with the publish
date); the 4-char alias guard correctly suppressed the 3-character `"CIP"`.

**Caveat the run raised:** the sample's only rename row is precisely the one the 4-char guard
strips, so the "index both old and new SPV names" capability is **untested**, and that project's
pre-rename identity is unrecoverable from the signal.

## `07-eia-860m.md` — v3 fixes confirmed

✅ `T` → `fid` holding, with `status_text` and `status_rank` both independently confirming.
✅ **Franklin county-vs-coordinates contradiction flagged** in `data_quality_flags` (~320 km).
✅ **Fermi America / Project Matador now carries `data_center_linked: true`** with the HyperGrid
reasoning in `knowledge_basis` and `stage.evidence` left purely to the status code — the exact
separation R12/R27 were about. In v2 this row was `null`.
✅ Suffix stripping, `unit_code` alias, and the "named Hybrid ≠ technology hybrid" rule all fired.

| # | Sev | Defect | Fix |
|---|---|---|---|
| R62 | P2 | **The suffix list is closed and has no parenthetical-acronym rule**, so `"Project Matador Gas Plant (PMG)"` keeps its acronym — and then, having no corporate suffix, triggers the generator-id alias to manufacture `"Project Matador Gas Plant (PMG) EG041"`. Exactly the pollution the Lupinus rule prevents, arriving through a different door: the alias condition is keyed on "lacks an LLC" when it should be keyed on "is a clean project name". | Strip trailing parenthetical acronyms; gate the generator-id alias on the same test. |
| R63 | P2 | **No slot for knowledge that was *considered and rejected*.** One row's data-centre link is plausible but not certain; the run left the field `null` and wrote the reasoning into `knowledge_basis` anyway, which is off-spec — the field is defined as recording knowledge that *decided* a value. | Either authorise abstention notes or require silence. |

## `03-puct-docket-filing.md` — v3 fixes confirmed

✅ **`Transmission` scoping worked — no row is `transmission`, and no counterparty name touched
technology.** *(Correcting my own earlier framing: the literal-read exposure was **4 of 9**
relevant rows, not 6.)* The near-miss worth naming: one developer is "Javelina
**Interconnection**, LLC" — the scoped test keys on the token `Transmission`, which that name
lacks, so it correctly stayed `wind`.
✅ **Opaque-code tiebreak fired once and changed the answer**: `canonical_name` is now
**"Padre Solar"**, not `"CGRP 10"`.
✅ All four amendment-detection forms exercised, no false positives on the three unamended IAs.
✅ Reject stub is exactly three keys.

| # | Sev | Defect | Fix |
|---|---|---|---|
| R65 | **P1** | **Two rows collide on `canonical_name`.** Both emit `"Corazon Energy Services"` — the signing vehicle — while covering genuinely different principals (Corazon Energy, LLC vs Corazon Energy II, LLC) and different phases. Downstream dedupe merges two distinct projects into one. The opaque-code tiebreak does not rescue it because the vehicle name is descriptive, and the phase-label guard correctly bars the parenthetical. A third row has the same shape. | Extend the tiebreak: when the vehicle name carries **no fuel token** and a principal does, take canonical from the principal. |
| R61 | P2 | **`project.phase` is dead outside prompt 01.** Prompts 02, 03 and 06 have no rule, so the silence convention forces `null` — while the samples hand over `"Solar Phase 1"`, `"(FRACTIONATOR 9)"` and `"(Phase 6)"` on a plate. Same project, phase populated on one stream and null on another. | Add the one-line rule to 02, 03 and 06. |

## `06-txcomptroller-agreements.md` — v3 fixes confirmed

✅ **ch312 location recovery still works**; no relevant ch312 row emitted without a location.
✅ **`industrial_load` is a clear win** — the semiconductor fab and the NGL fractionator now
carry it instead of being lost in `other` alongside genuinely unclassifiable assets.
✅ **The `knowledge_basis` / `reject_reason` split resolved the v2 conflict.** Both kept rows
carry substantive entity knowledge and their `stage.evidence` is purely the ch312 lag argument —
no entity trivia leaking into the stage audit trail. Six knowledge-driven *rejections* are
recorded in `reject_reason`, the only slot a three-key stub has.

| # | Sev | Defect | Fix |
|---|---|---|---|
| R64 | **P1** | **Joint appraisal districts fabricate a county.** "Strip the trailing ` CAD`" turns `"Potter Randall CAD"` into `"Potter Randall"` — not a Texas county. It cost nothing only because that row was rejected before location was emitted; a *relevant* row behind a joint district silently produces a county that fails every downstream join. | Joint-district exception, or a CAD→county lookup. |
| R66 | P2 | **Alias case-normalisation destroys the raw form.** "Normalise ALL-CAPS to Title Case" vs the schema's "all seen forms": the ALL-CAPS strings a raw feed actually presents end up nowhere in the output, which is the one job aliases exist to do. | Exempt `aliases` from case normalisation. |
| R67 | P2 | **The sentence-before-clause quote rule produces a useless quote.** One record's summary is a 406-char descriptive sentence plus `"Grant in the amount of $74,921.00"`; the literal rule forces the 33-char dollar figure as provenance, when a 154-char verbatim clause carrying the actual reasoning was available. | Prefer the most informative verbatim span under 300 chars, rather than sentence-before-clause. |

## `04-puct-interconnection-agreement.md` — v3 fixes confirmed

✅ Brazos/Wolf Ridge still emits `technology: null` — no hallucination.
✅ `"WETT"` is **no longer an alias**; it sits in `notes` flagged as absent from the text.
✅ `notes` is a list on all eight rows; the prefix rule reclassified the abbreviation case from
a false disagreement to agreement-with-a-note.
✅ The transmission-to-transmission row was **kept relevant**, resolving the R26 contradiction.

| # | Sev | Defect | Fix |
|---|---|---|---|
| R68 | **P1** | **The transmission-to-transmission rule demands a determination the text cannot support.** Nothing in *"FIRST AMENDMENT … BETWEEN WIND ENERGY TRANSMISSION TEXAS, LLC AND LCRA TRANSMISSION SERVICES CORPORATION"* says which side *requested* the interconnection — yet the rule requires naming a "requesting transmission company". Prompt 03 forbids using `party` to decide roles, so the only available tiebreaker is banned. The run emitted a coin-flip with high stage confidence and disclosed it in `notes`; the record would be structurally identical if inverted. | Add a "requesting party unknown" convention, or a narrow authorised exception letting `filing.party` break the tie when both parties are wire companies. |

## `09-conferences-session-event.md` — v3 fixes confirmed

✅ **The gas hot/warm test is the most valuable rule in v3, and it genuinely flipped a call
rather than confirming one.** Two gas sessions both carry an AI clause: one is about
liquefaction, terminals and FSRUs (→ **warm**), the other about gas-fired generation serving
grids and datacentre load (→ **hot**). **Pre-v3 both scored hot and were indistinguishable in
the ranking.** This is what makes `hot` mean anything in a Gastech-heavy corpus.
✅ **The corporate-function bucket resolved the enterprise-AI session cleanly**, no hedging —
title reads hot, abstract is supplier visibility and procurement governance, and the room is
literally "Supply Chain & Procurement Hub". Cold, tagged `ai_digital`.
✅ **`evidence_from`: title 4, abstract 4, tracks 0** — tracks set nothing anywhere, as intended.
✅ **The namespace split is observable in the output**: `false_positive` holds keyword-v1 names
(both `ai_compute`), `missed` holds canonical names. Downstream can join on it.
✅ `proposed_rule` non-empty with `agrees: true` fired twice — the v3 behaviour working.
✅ **14 concrete keyword rules emitted** across 8 sessions, all implementable without a model.

| # | Sev | Defect | Fix |
|---|---|---|---|
| R69 | P2 | **Abstract-less publishers are structurally under-ranked and nothing records it.** POWERGEN and EGYPES rows are scored on ~10 words while Gastech rows get ~150, so a consumer comparing heat across publishers is comparing two different measurements. The sharp case: a CCS title is `warm` purely by dictionary lookup on the technology name, with no evidence whether it is a technical deep-dive or a policy roundtable. | Add an `abstract_available` boolean. |
| R70 | P2 | **A secondary tag may contradict the heat, and nothing says whether that is allowed.** `policy` was placed on the hottest session in the sample, so a downstream "show me policy sessions" filter now returns the best lead. | Rule on whether tags may cross-cut heat. |
| R71 | P3 | **`evidence_from` is single-valued but the evidence often is not.** Where title and abstract are equally decisive there is no tie-break, and the asymmetry that matters for ranking survives only in free-text rationale where nothing can query it. | Add `title_and_abstract_agree`. |
| R72 | P3 | **`agrees: true` conflates "the pass correctly found nothing" with "the pass has no vocabulary for this content."** On the diplomacy session it is the latter, so the field overstates keyword-v1's competence. | Distinguish the two. |

**Untested by this run:** `event_names.json` covered every slug in the sample, so the
"unknown slug → emit `null`" path was never exercised. A lookup miss will first be seen in
production.

## `08-conferences-speaker.md` (Gastech/Clarion) — v3 confirmed, but this sample cannot test it

✅ Every v3 revision applied correctly and **changed zero bands**, which is the right outcome:
the rules did not manufacture `strong` records where none exist.
✅ `"Chief Officer - Strategy & Development"` correctly **passes** the new "must end in
*Officer*" test and retains `c_suite`.
✅ `function` on the conglomerate president moved from `other` (v2) to `general_management`.
✅ Earliest-session selection, prefix rules and enum revisions all verified.

**0 strong is structural, not a scoring failure.** Nine of ten companies are state-owned, EPC,
regulator, NGO, equipment dealer, supermajor or regulated utility — an oil-and-gas sample scored
against an ICP written for lean US power developers. **This file is the wrong instrument for
judging the ICP rules**; Infocast is the right one.

**Both new rules turned out inert here**, for instructive reasons:
- The development-arm rule has no candidate — the only near-miss is a supermajor's *integrated
  operating* arm, not a renewables development arm, and its holder's function is `commercial`
  anyway. Doubly inert.
- The pure-play c-suite rule is the hinge and **does not fire**: the sample's only lean company
  is a 147-year-old conglomerate spanning "energy, building and industrial systems, healthcare,
  lifestyle and real estate" — the carve-out verbatim. **The entire strong count of this sample
  rests on one sentence in one bio**; a reader anchoring on the listed power arm rather than the
  parent returns 1.

⚠️ **`company_type_confidence` came out 9 high / 1 medium / 0 low, so the low-caps-at-`possible`
safety valve is entirely untested.** It was added precisely for bio-less sources, and this
source has bios.

| # | Sev | Defect | Fix |
|---|---|---|---|
| R73 | **P1** | **`topic_tags_basis` has no "both" value, and a real signal is being dropped because of it.** One speaker's taggable content splits across sources — two tags from the bio, one from a session title. The run discarded the session-derived tag rather than mislabel the basis. | Make the field per-tag, or add `bio_and_sessions`. |
| R74 | **P1** | **Honorific fragmentation in `full_name`.** One payload carries `"Dr. Harald Link"` inline while others hold `salutation` separately with clean names. No rule covers it, so the same person from two publishers **will not join** — the exact failure entity resolution exists to prevent. | Strip salutations into their own field. |
| R75 | P2 | **`PersonSignal` has no `data_quality_flags`** — only `ProjectSignal` does. One bio contains a bad escape (`Ameren'''s`); the run avoided quoting it by luck, not by process. | Add the field to `PersonSignal`. |
| R76 | P2 | **No enum home for subsurface roles.** "Exploration Technical Advisor" → `engineering` or `other`, both defensible. Band-neutral here, unstable on an upstream-heavy source. | Add `subsurface` or rule it into `engineering`. |
| R77 | P3 | `disqualifiers` is information-free on `disqualified` rows — it restates `reasons` inverted. Provenance quotes on bio-less rows are the job title, which is correct per the rule and evidentially worthless: the UI shows a field already on screen. | Suppress on disqualified; allow `null` quote when only the title exists. |

## `10-conferences-speaker-infocast.json` — the decisive v3 test

This is the sample the ICP rules should be judged on. Both v3 fixes fired, and both were
verified directly against the snapshots rather than taken from the run's own summary.

| Band | v2 | v3 |
|---|---:|---:|
| strong | 7 | **5** |
| possible | 10 | **12** |
| weak | 7 | **8** |
| disqualified | 28 | **27** |

Net −2, but **only 4 of v2's 7 strong records survive** — the churn matters more than the count.

✅ **R42 works: the RWE record moved `possible` → `strong` at `high` confidence.** A *"Senior
Vice President of Engineering"* at RWE Clean Energy is now typed on what the subsidiary does
(`developer`) rather than the parent's balance sheet, so lean + `engineering` + `vp` bands
mechanically. Its `disqualifiers` correctly carry the parent-is-large-cap counterargument.
✅ **R44 works: the low-confidence cap moved four records** — three out of `strong`
(Renascent, Solariant, Sangha) and one out of `disqualified`. **Zero low-confidence records
remain at either extreme**, verified programmatically. These are precisely the memory lookups
the v2 run said it could not stand behind.
✅ **R43 works:** only one strong record still rests on the pure-play-CEO reading, down from three.
✅ Every strong record now states in `icp.reasons` that the source has no bios.

⚠️ **`topic_tags_basis` = 51 `sessions` / 1 `none` / 0 `bio`.** Read that as a warning label:
**98% of tag sets on this file describe a panel, not a person.** The field is doing exactly the
job R49 added it for.

| # | Sev | Defect | Fix |
|---|---|---|---|
| R78 | **P1** | **The cap had an undefined fallthrough.** `possible` has its own conditions, so a `low`-confidence `vendor` can be neither `disqualified` (capped) nor `possible` (wrong type). The run invented `weak`. | **fixed** — fallthrough to `weak` stated in the schema, and the validator now permits it. |
| R79 | **P1** | **My own example list was wrong.** The development-arm rule named "Shell Energy" as an example, but SENA is a trading and retail-supply arm — it develops and owns nothing. The run correctly applied the *test* over my *example*. | **fixed** — example replaced, and the rule now says apply the test, never the list. |
| R80 | **P1** | **An ISO/RTO was `regulated_utility` on a wording technicality** ("network operator"), banding ERCOT staff `possible` when on the merits they are disqualified. Recurs for every ISO/RTO speaker in the corpus. | **fixed** — ISO/RTOs named explicitly under `public_body`. |
| R81 | P2 | **`asset_owner` was absorbing anything that buys power** — hyperscalers, manufacturers, controllable loads. Harmless today, but a corporate offtaker's VP of Engineering would reach `strong`. | **fixed** — offtakers and loads are explicitly not asset owners. |
| R82 | P2 | **`function` had no bucket for software/services leadership**, so the pure-play rule's "the company's primary activity" was unreachable for them — `other` for one reader, `general_management` for another. | **fixed** — `software_services` added, plus `subsurface` for exploration roles. |
| R83 | P2 | **Topic-tag vocabulary gaps** — no `transmission`, `geothermal` or DER/VPP tag, so three readers produce three tag sets on the same panel title. | **fixed** — `transmission`, `geothermal`, `der_vpp` added. |
| R84 | **P1** | **"Lean" still is not a size test.** Pattern Energy and RWE Clean Energy both pass a test whose stated intent is "buys engineering rather than employing it at scale". Right candidates, wrong reason — it will not scale to a corpus mixing thirty-person shops with NextEra-scale developers. | **open** — needs a headcount or portfolio-scale proxy, which the corpus does not currently carry. |
