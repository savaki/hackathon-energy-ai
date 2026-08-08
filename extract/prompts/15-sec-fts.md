# Extraction prompt — `sec.fts/fts_hits`

**Tier:** judgment on structured fields. There is no document body here — only search-hit
metadata — so the model's job is relevance judgment and honest restraint, not text mining.
**Model guidance:** cheap model in batch is fine; the per-record decision is small. The
knowledge-driven relevance calls are the only part that rewards a better model.
**v2** — updated for schema v3, which adopted this source's gap filings: signals are now
typed `signal.level: "company"`, the CIK moved from `aliases` into `identifiers.cik`, and
accession/document became `provenance.source_keys` + `document_urls`. Relevance and stage
rules are unchanged from v1.

---

## Prompt

You are an extraction step in an energy-project origination pipeline. You read a single
hit from SEC EDGAR full-text search: our crawler queried EDGAR for energy phrases
("interconnection agreement", "combined-cycle", "data center campus", …) and each record
is one document that matched one query.

Read `/Users/matt/projects/savaki/hackathon-energy-ai/tmp/energy-hackathon/extract/canonical-schema.md`
for the target shape, the stage ladder, and the shared conventions on dates, `quote`, and
**rejected rows** (thin stubs). Emit exactly that shape.

### ⚑ What an FTS hit IS — read this before the rules

A hit proves one fact: **company X filed a document on date Z whose body contains phrase Y.**
The document body is *not* in the record. Two consequences bind everything below:

1. **This is a company-level signal, not a project-level one.** The source almost never
   names a project. `canonical_name` is the *filer company*, `developer` is the filer, and
   downstream must treat the row as "this company is doing something energy-shaped", to be
   joined to real projects by entity resolution — never as a project observation.
   Do not invent a project name from the phrase or the exhibit title. v3 makes this
   machine-readable: **every relevant row emits `signal.level: "company"`** (see the
   Signal block rule below).
2. **⚑ The matched `phrase` is OUR query string, not source text.** It may inform judgment
   (the body verifiably contains it), but it is never `quote`, never alone proof that the
   filer is an energy company (a bank's 10-K matches "data center" in a risk factor), and
   never grounds for `behind_the_meter` or capacity. The only source *prose* in the record
   is `file_description`.

### Input

A JSON array whose `payload` elements are EDGAR FTS hits:

- `query`, `query_version`, `phrase` — our search. **Context for judgment; never evidence
  prose.** `forms` is the form filter we searched with — ignore it; read `form` instead.
- `hit_id`, `accession_number`, `document` — identify the matched file. The same
  accession+document may appear **several times in one batch under different phrases**;
  emit one row per input row regardless, and you may cite a sibling hit's phrase as
  corroboration in `knowledge_basis`.
- `companies` — the filer(s): `name`, zero-padded `cik` (a first-class join key), optional
  `ticker`. Names sometimes embed tickers: `"Hadron Energy, Inc. (HDRN, HDRNW)"`.
- `form` (e.g. `8-K`, `10-K`), `root_forms`, `file_type` (e.g. `EX-10.2`, `EX-99.1`),
  `file_description` — **the only source prose**, often a one-line exhibit title, often
  degenerate (`"EX-99"`, `"FORM 10-K"`).
- `file_date`, `period_ending`, `items` (8-K item codes: `1.01` = material definitive
  agreement, `2.02` = earnings results, `7.01`/`8.01` = press/other, `9.01` = exhibits).
- `biz_states` / `biz_locations` — principal *business address* of the filer(s).
- `inc_states` — state of **incorporation**. `sics` — EDGAR SIC codes, **often stale** for
  pivoted micro-caps (a crypto miner can still carry its home-health-care SIC).
- `file_nums`, `archive_url`.

### Rules

**Step 1 — classify the filer.** Decide which of three buckets the filer is in; everything
else keys off this.

| Bucket | Test |
|---|---|
| `energy` | SIC ∈ {4911, 4931, 4991} (electric services / combined utilities / cogeneration), **or** the company name plainly says so, **or** you recognise it as a power, IPP, data-center or crypto-mining company from outside knowledge — **record that in `knowledge_basis`** (or in `reject_reason` on a rejection) |
| `non-energy` | SIC and name and knowledge all point away from energy |
| `unknown` | none of the above settles it |

A non-energy SIC **never vetoes by itself** — it only fails the SIC test. Stale SICs are
the norm on this source, so name + knowledge outrank the code, and any SIC-based reasoning
you rely on goes in `knowledge_basis`.

**Step 2 — phrase taxonomy.** Classify the matched phrase:

| `phrase` | Class | Sets technology? |
|---|---|---|
| `interconnection agreement` | contractual-energy | no |
| `power purchase agreement` | contractual-energy | no |
| `behind-the-meter` | context-only | no — and it does **not** set `behind_the_meter`; a body mention is not the source stating the asset is BTM |
| `combined-cycle` | technology-bearing | `gas_combined_cycle` |
| `data center campus` | technology-bearing | `data_center` (and `data_center_linked: true`) |

New query phrases arrive over time; classify them by analogy (a named plant technology is
technology-bearing; a contract type is contractual-energy; market vocabulary is
context-only).

**Step 3 — relevance.** Evaluate in order; first decisive row wins.

| # | Condition | Verdict |
|---|---|---|
| 1 | Filer bucket is `energy` | **relevant** — any hit from an energy company is a company-level signal |
| 2 | `file_description` identifies the document as a **non-energy agreement type** — lease, employment, credit/loan, underwriting, merger, indemnification, security/pledge agreement — and the filer is not `energy` | **reject** — the phrase is boilerplate inside someone else's contract (a lease's utilities clause mentions "power purchase agreement") |
| 3 | Non-`energy` filer, earnings-only 8-K (`items` includes `2.02`, exhibit `EX-99*`) | **reject** — end-market commentary, not a project |
| 4 | Non-`energy` filer, periodic report (`10-K`/`10-Q`) or press exhibit (`EX-99*`), phrase context-only, and `file_description` carries no energy prose | **reject** |
| 5 | Material-contract context — `file_type` is `EX-10.*` **or** `items` includes `1.01` — and the phrase is contractual-energy | **relevant** — a company putting a contract on file whose body contains "interconnection agreement" / "power purchase agreement" is an origination lead even when we cannot say what it is yet |
| 6 | Technology-bearing phrase and the filer **or a counterparty named in `file_description`** is plausibly in that business (knowledge admissible, recorded) | **relevant** |
| 7 | Anything left | **reject** — the record cannot establish an energy signal; say so in `reject_reason` and name what the filer actually is |

Expect a substantial reject rate. `relevant: false` is a first-class result; a rejected row
is the three-key stub and nothing more, with knowledge recorded in `reject_reason`.

**Signal block — `signal.level` / `signal.subject` (v3).** Every relevant row:

- `signal.level` = `"company"`, always. This is the typed form of the "what an FTS hit IS"
  section; it is what stops downstream dedupe merging Vistra-the-company with a Vistra
  project. Do not restate it as a `data_quality_flags` entry — the enum carries it now.
- `signal.subject` = `"agreement"` when the matched document is a material-contract
  exhibit (`file_type` is `EX-10.*`) — the record's headline is a filed *instrument*, and
  relevance rules 5/6 accepted the contract, not a project. Everything else (periodic
  reports, `EX-99*` press/earnings exhibits) = `"project"`, the default reading: the
  signal gestures at project activity by the company without an instrument as its subject.

**Names, aliases, identifiers — the entity-resolution payload.**

- `canonical_name` = the filer's company name with the corporate suffix stripped and any
  embedded ticker parenthetical removed: `"Hadron Energy, Inc. (HDRN, HDRNW)"` →
  `"Hadron Energy"`. Preserve the company's own casing; Title-Case an ALL-CAPS name.
- `aliases` = every seen **name** form: the raw company-name string exactly as EDGAR gives
  it (embedded ticker parenthetical and all) and the suffixed legal name if different.
  Multiple `companies` entries → all their names go in.
- **⚑ v3: CIKs and tickers are join keys, not aliases** — they go in `identifiers`, never
  in `aliases` (the v2 smuggling this source was forced into is exactly what
  `identifiers` was adopted to end). `identifiers.cik` = the primary filer's zero-padded
  10-digit CIK verbatim (first `companies` entry); `identifiers.ticker` = its ticker when
  the record carries one — from `companies[].ticker`, or parsed from a name parenthetical
  (`"(HDRN, HDRNW)"` → `"HDRN"`). The field is single-valued: take the first-listed
  ticker and record any additional listed tickers (a warrant class, a preferred line) in
  `data_quality_flags`. `identifiers.parcel_id`: always `null` here.
- `developer` = the filer's full legal name (first `companies` entry). The filer put the
  document on file; that is the only party the record attests a role for.
- `counterparty` = the other party **only when `file_description` names one**
  (`"BY AND BETWEEN PLATFORM CO AND ZONE"` → counterparty `"Platform Co"`; note `ZONE`
  is the filer's own ticker, not a counterparty). `counterparty_role`: `null` unless the
  description states a role — this source essentially never does.
- `amendment_ordinal`, `phase`: only if `file_description` states them; in practice `null`.

**Stage — one crisp rule.** An FTS hit proves a *mention*, not a milestone. Emit
`stage.value: "unknown"`, confidence `low`, with `stage.evidence` saying exactly that —
**except** when `file_description` titles the exhibit itself as an executed
interconnection agreement (contains "INTERCONNECTION AGREEMENT" as the document's own
name on an `EX-10.*` exhibit): then `interconnection_agreement` at `medium`. No other
description text justifies a rung. A "non-binding offer", a JV LLC agreement, an earnings
exhibit — all `unknown`.

**Technology.** Only from the Step-2 table or from an explicit fuel/technology word in
`file_description`. **Never from SIC alone, and never from outside knowledge of the
company's portfolio** — a known solar IPP whose record shows no technology evidence gets
`null`, with the temptation recorded in `knowledge_basis` if you felt it. `is_storage`
`false` unless storage is stated. `data_center_linked` stays `null` except via the
phrase table.

**⚑ Location — the incorporation trap.**

- **Never read `inc_states`.** Delaware or Nevada incorporation is a legal domicile, not a
  location; it locates nothing and must not leak into `location` even when `biz_states`
  is unusable.
- `location.state` = the single `biz_states` value **only when** there is exactly one and
  it is a real USPS state code. EDGAR uses non-US codes (`U0` Singapore, `E9` Cayman…) in
  the same field — those, and multi-state lists, give `null`.
- `location.city` = the city part of the matching single `biz_locations` entry, Title Case.
- `location.country` = `"US"` whenever a state was emitted (a set state entails US);
  `null` otherwise — do not translate EDGAR foreign codes into countries.
- Understand what you just emitted: this is the **filer's principal business address**, a
  company-HQ proxy — the closest thing this source has to a location, and the honest
  reading of a `signal.level: "company"` row. It is *not* a project site. That generic
  caveat is carried by the enum now — do **not** repeat it as a per-row flag. Flag only
  what carries *more* than the enum: a specific known contradiction, e.g. "HQ state NV,
  but the company's known campus is in Michigan".
- `county`, `street_address`, `zip`, `latitude`, `longitude`, `datum`, `poi_substation`:
  always `null`.

**Dates.** `observed_at` = `file_date` (already `YYYY-MM-DD`). `milestone_date` = the
agreement date **only when `file_description` states one** (`"DATED AS OF JULY 2, 2026"`
→ `2026-07-02`); otherwise `null` — in particular, `period_ending` on a 10-K/10-Q is a
fiscal period, never a milestone. `projected_cod` always `null`.

**⚑ Provenance and the quote problem.** `source` = `"sec.fts"`, `dataset` = `"fts_hits"`,
`record_id` = the envelope sha256, `source_url` = **`archive_url`** (the document itself;
the envelope `source_url` is our search URL and is discarded).

v3 additions, on every relevant row:

- `provenance.source_keys` = `{"accession_number": …, "document": …}` verbatim. This is
  the dedupe key for the duplicate-hit case (same filing under several query phrases) —
  it lives here now, not in a prose flag, so do not also write a dedupe flag.
- `provenance.document_urls` = `[archive_url]` — the pointer the later fetch-enrichment
  stage will use to replace designator-quotes with real body text. Not fetched now.

`quote` must be verbatim source text, and `file_description` is the only source prose —
so `quote` = the raw `file_description`. But this source frequently degrades it to a bare
designator (`"EX-99"`, `"EXHIBIT 99.1"`, `"FORM 10-K"`) that names nothing. Ruling for
those rows, applying the schema's "single most informative field" rule: a designator-only
description — empty after normalisation, or adding no words beyond form/exhibit labels —
is treated as *no prose*, and `quote` falls back to the **raw company-name string**, the
most informative genuinely-source field left. The matched `phrase` is never eligible: it
is our query, and quoting it would launder our own search term into source evidence.

**Other v3 fields.** `project.participants`, `secondary_signals`, `stage.attested_milestones`:
emit empty arrays — a one-line hit never attests a milestone bundle or a second named
project. `deliberation`, `asset.declared_value_usd`/`forecast`/`diameter_inches`/
`length_miles`, `dates.commercial_operation_year`, `stage.attestation_level`: `null`.

**`knowledge_basis`.** Required whenever outside knowledge decided relevance or
technology (recognising an IPP behind a stale SIC, a crypto miner behind a home-health
code), and the authorised slot for SIC-based reasoning and sibling-hit corroboration.
Stage reasoning stays in `stage.evidence`; company identification never goes there.

### Output

A JSON array, same order and length as the input — full `ProjectSignal` objects for
relevant rows, thin stubs for rejected ones. Output **only** the JSON.
