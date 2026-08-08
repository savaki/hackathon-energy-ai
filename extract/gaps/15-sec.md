# Schema gaps surfaced by source 15 — `sec.fts/fts_hits`

v3 proposals. Each one exists because the v2 `ProjectSignal` forced this source to smuggle
a real, queryable fact into `aliases`, `knowledge_basis`, or `data_quality_flags` prose.

## 1. `signal_level: "company" | "project"` — the biggest one

Every prior source observes a *project*; an FTS hit observes a *company*. The run had to
put a company name in `project.canonical_name` (per the source-15 prompt's explicit rule),
which means the field no longer means one thing: downstream entity resolution now sees
`"CleanCore Solutions"` and `"Eastbell Milam Solar II"` in the same slot with nothing
machine-readable telling them apart. All 7 kept rows in this sample are company-level.

Proposal: a required top-level `signal_level`. Company-level signals join to projects by
developer/CIK, never by name equality; `location` on a company-level signal is understood
as HQ, not site (see gap 6). Without the field, a UI listing "projects observed this week"
will show ticker shells next to solar farms.

## 2. CIK as a first-class identifier — join keys don't belong in `aliases`

The zero-padded CIK is the single best join key this corpus has ever emitted: stable,
unique, government-issued, and reused by every other SEC-derived source we will ever add.
The run stored it as a bare string in `aliases` (`"0001956741"`), where it is
indistinguishable from a name fragment and where the whitespace/Title-Case rules for
aliases don't even make sense for it.

Proposal: `project.identifiers: { "cik": "0001956741", ... }` — an extensible map for
externally-issued IDs (CIK now; EIA plant code, ERCOT INR, RN number later — sources 01,
05 and 07 currently smuggle those into `aliases` too, so this gap is not SEC-specific).

## 3. Document provenance: `form`, `accession_number`, `document`

`provenance` currently identifies our crawl envelope (`record_id`) and a URL — not the
*filing*. This sample contains two pairs of rows that are the same document hit by
different query phrases (accession `0001213900-26-076740` twice, `0001683168-26-005143`
twice). The natural dedupe key is `accession_number + document`, and the natural triage
key is `form` (an 8-K Item 1.01 is a different-grade signal from a 10-Q). All of it lives
in prose flags today.

Proposal: optional `provenance.document: { form, accession_number, document, file_type,
items }`. Cheap, source-agnostic (any regulator with a docket has an analogue — PUCT's
control/item numbers are similarly buried), and it makes the duplicate-hit case a
one-line SQL `GROUP BY`.

## 4. A document-fetch enrichment step — this source's quotes are bad, honestly bad

The v2 quote rule did its job: it *refused* to let us pretend. But the honest outcome is
that 5 of 10 rows carry a company name as `quote` (the `file_description` was `"EX-99"`,
`"FORM 10-K"`, `"EXHIBIT 99.1"` — designators, not prose), and the one thing that would
make a great quote — the sentence around the matched phrase in the filing body — is one
HTTP GET away at `archive_url`.

Proposal: a post-extraction enrichment pass that fetches `archive_url`, extracts a
±1-sentence window around the phrase match, and upgrades `quote`, `technology`, `stage`
and `capacity_mw` with real evidence. Until it exists, source 15 signals should be
treated as pointers, not evidence: the pipeline's grounding guarantee is only as good as
a one-line exhibit title. (This also converts the two CleanCore/Edgemode judgment calls
from knowledge-flavoured bets into text-grounded decisions.)

## 5. `ticker` as a structured field

Tickers arrived three ways in ten records: a proper `companies[].ticker` field, embedded
in the company name (`"Hadron Energy, Inc. (HDRN, HDRNW)"`), and as a party shorthand
inside `file_description` (`"BETWEEN PLATFORM CO AND ZONE"` — ZONE is the filer). The run
flattened them into `aliases`. A structured `identifiers.ticker` (see gap 2) lets
downstream link to market data and, more importantly, lets the extraction recognise
"description names the filer by its own ticker" mechanically instead of by knowledge.

## 6. Location semantics: HQ vs site

`biz_states`/`biz_locations` are the filer's principal business address. The prompt emits
them into `location.*` as the honest best-available — but Hyperscale Data's row now says
`NV` while its known campus is in Michigan, and Alternus's says `NY` while its fleet is
transatlantic. Today that caveat lives in `data_quality_flags` prose on every single row.

Proposal: `location.kind: "site" | "company_hq" | null` (or fold into `signal_level`,
gap 1). One enum member deletes a per-row boilerplate flag and stops a state-filtered
project query from matching HQ states.

## Minor

- **Non-US state codes.** EDGAR emits `U0` (Singapore), `E9` (Cayman) in the same fields
  as USPS codes. The prompt handles it by rule; a shared "valid state codes" convention in
  the schema would stop the next source from re-deriving it.
- **`inc_states` trap, for the record.** State of incorporation (DE ×5 in this sample of
  10) is never a location. Worth one ⚑ line in the shared conventions, since any
  corporate-registry source (SOS filings, franchise tax) will present the same trap.
- **Query provenance.** `query`/`query_version`/`phrase` are our own search parameters.
  If phrase lists evolve, fill-rate comparisons across crawls silently confound; an
  optional `provenance.query` echo would make eval runs stratifiable by query version.
