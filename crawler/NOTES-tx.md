# NOTES — Texas regulatory sources (`internal/sources/tceq`, `internal/sources/puct`)

Wave 2b. Nothing outside `internal/sources/tceq/` and `internal/sources/puct/` was
modified; `internal/core/core.go` was not touched and `go mod tidy` was not run.

Everything below marked **VERIFIED** was confirmed against the live sites on
2026-08-06 through `internal/fetch` (so rate limiting and robots were honoured).
Roughly 20 requests total across both agencies. Where live data contradicts
`docs/SOURCES.md`, **the live data won** and the discrepancy is recorded here.

## Status

| Gate | Result |
|---|---|
| `go build ./...` | clean |
| `go vet ./internal/sources/tceq/ ./internal/sources/puct/` | clean |
| `go test -race` (both packages) | **268 passing cases**, 0 failures |
| Coverage | tceq **88.3%**, puct **87.5%** |
| `CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build ./...` | clean |
| `gofmt -l` | clean |
| Network in `go test` | none — `httptest` + `testdata/` fixtures only |

```
internal/sources/tceq/                    internal/sources/puct/
  doc.go        package docs, robots posture  doc.go        package docs
  artifact.go   key layout, store/load        puct.go       paths, query builders, errors
  nsr.go        NSRCrawler, BuildForm         daily.go      DailyCrawler + ParseDaily
  nsr_parse.go  20 columns, ExtractRN         docket.go     DocketCrawler + ParseDocket
  token.go      JWT exp, refresh, Invalidate  sgia.go       ParseSGIA — the party extractor
  permitsearch.go  paginated JSON API         checkpoint.go incremental cursor
  join.go       RN join, LinkedProject
```

Fixtures are **real trimmed captures** except the NSR ones, which are synthetic
and labelled as such — see §1 for why they had to be.

---

## 1. The finding that changes the plan: TCEQ NSR is robots-disallowed

```
$ curl https://www2.tceq.texas.gov/robots.txt
User-agent: *
Disallow: /
```

**VERIFIED.** `www2.tceq.texas.gov` — the host serving the NSR ColdFusion
endpoint — excludes *all* automated clients from *all* paths. `docs/SOURCES.md`
§3a does not mention this, and it is not a soft signal: it is a blanket
site-wide exclusion with no user-agent carve-out.

This repo's own rules make that binding, not advisory (`STATUS.md`:
"robots.txt is enforced, not advisory"; `ARCHITECTURE.md`: "Sources known to
disallow our crawler class are marked in the source registry and excluded from
default runs"). So:

| Decision | Rationale |
|---|---|
| `tceq.nsr` is **implemented in full** — every parameter, the omit-empty-numeric quirk, `unit_id` filtering, the pipe parser | The moment TCEQ changes its posture, or an operator obtains written permission, the crawler is ready. Not building it would have thrown away verified spec work. |
| It is **disabled by default**. `NSRConfig.AllowRobotsDisallowed` defaults to `false`; a fetch job returns an error naming the robots rule rather than silently succeeding or silently skipping | A source that quietly returns zero records looks exactly like a source with no new filings. That failure mode is unacceptable for an audit-trail product. |
| The override is **one greppable call site** setting `core.Request.AllowRobotsDisallowed = true`, with a comment quoting the robots.txt body | Matches the design intent already recorded in `STATUS.md`. |
| The **NSR fixtures are synthetic**, constructed from the 20-column spec in `docs/SOURCES.md` §3a | I did not fetch the host. The fixtures are labelled as synthetic in `testdata/`. |

**Consequence for the product:** the selection feed (`unit_id=8340`, which is
what separates 423 power projects from 2,230 concrete batch plants) is the one
piece that cannot lawfully be crawled today. The geocoder can. See §3 for what
that costs.

**Action for whoever owns compliance:** TCEQ publishes the same data through
Central Registry bulk downloads and honours Public Information Act requests. A
written crawl authorisation or a bulk-data agreement is the unblocking move, and
it is a business action, not an engineering one.

---

## 2. TCEQ Permit Search API — VERIFIED and working

`permit-search.tceq.texas.gov` has its **own** robots.txt and **allows** us. It
is a different host from `www2.tceq.texas.gov`; the §1 exclusion does not reach
it. Confirmed with `Client.CheckRobots`.

### Confirmed exactly as documented

| Spec claim | Result |
|---|---|
| `Bearer ` prefix mandatory | ✅ a bad token returns **HTTP 403 with an empty body** |
| `AppName: psp-frontend` header mandatory | ✅ omitting it returns **HTTP 400**, body `{"detail":"Required header 'AppName' is not present."}` |
| Statewide = `radius`/`latitude`/`longitude` all `null` | ✅ |
| 2,230 pending Air New Source applications statewide | ✅ `totalElements: 2230`, exact |
| `pspStatusCd` ∈ NEW APPLICATION / ISSUED PERMIT / RENEWAL/AMENDMENT | ✅ (only NEW APPLICATION observed under this filter) |

### Discrepancies vs `docs/SOURCES.md` §3b

| # | Doc says | Live reality |
|---|---|---|
| 2.1 | token endpoint returns JSON | **Returns a bare JWT as `text/plain;charset=UTF-8`.** Parsing it as JSON fails. A JSON body is accepted as a tolerated fallback, but plain text is the primary path. |
| 2.2 | "token is short-lived" | The JWT carries `{"sub":"psp-frontend","exp":…}` and the observed TTL is **24 hours**. We decode `exp` locally and refresh pre-emptively rather than waiting for a 403. |
| 2.3 | "47 fields" | **52 fields.** |
| 2.4 | `opCnNumber`, `opCnName`, `opCnRole` are among "the ones that matter" | **Null in 100% of the 250 records sampled** (page 0 at size 50, page 1 at size 200). The CN join leg does not currently work from this endpoint. Not treated as an error, but coverage is counted and a zero count is logged as a warning. |
| 2.5 | `pageSize: 50` | **`pageSize: 200` works** and is honoured (`totalPages` drops 45 → 12). Fewer requests against a government host is the polite choice, so 200 is the default. |
| 2.6 | — (not mentioned) | **String values are space-padded inside the JSON**: `aiMediaCd` is `"AIR  "`, `aiStatusCd` is `"ACTIVE    "`, and `aiLocation` / `aiCityName` / `aiZipCd` are padded on many rows. An equality test against `"AIR"` fails. Every string field is normalised through `parse/field.Norm` on decode. |
| 2.7 | — (not mentioned) | **`reRegNumber` is not unique.** One RN can carry several permit rows. `RN112247101` ("ABI-1 Electric Generating Unit", Voltagrid LLC) appears three times on one page as a GHG PSD permit (`GHGPSDTX266`), a PSD permit (`PSDTX1692`) and a registration (`182467`). This is the dual permit path §3a describes, visible in the API. **The unique key is `addnId`**, and it is what the RecordID is built from. Keying on `reRegNumber` would have silently collapsed three filings into one. |
| 2.8 | — | `aiNaicsCd` is `"00000"` on ~20% of rows — a placeholder, not a NAICS code. Do not treat it as an industry classification. |

### The trap the doc does flag, confirmed

`aiIssueToBeginDt` (`"2025-09-29T00:00:00.000"`, no timezone) is an **affiliation
begin date**, not the application received date. It is parsed with
`field.DateIn` in `America/Chicago`, named `AffiliationBeginDate` in the payload,
and carries a doc comment saying so. It is used for `ObservedAt` only as an
explicitly documented fallback.

---

## 3. The RN join, and what §1 costs it

The join is `NSR "Regulated Entity" (RN) ↔ permit-search reRegNumber`, with a
`CN Number ↔ opCnNumber` fallback that is **currently non-functional** for the
reason in 2.4.

Because NSR cannot be crawled (§1), the join runs today only against
NSR records supplied from another route (a manual export, or a future authorised
crawl). The join itself is implemented, tested and order-independent; it is the
input that is blocked, not the code.

`ExtractRN` is deliberately defensive: it prefers the `Regulated Entity` column
when that matches `^RN\d{9,}$`, and otherwise scans every column for an
RN-shaped token. **I could not verify whether TCEQ's NSR export puts the RN
number or the site name in that column** — the host is robots-disallowed, so
both shapes are handled and both are in the fixtures. Whoever obtains a real NSR
export should confirm which it is and simplify.

One RN legitimately matching several permit-search rows is the normal case, not
an error: `LinkedProject.Matches` is a slice. An NSR row with no RN is emitted
with `MatchedBy: "none"` and `Unmatched: true` — never dropped.

---

## 4. PUCT Interchange — the doc has the paths inverted

`interchange.puc.texas.gov` **allows** us. VERIFIED.

`docs/SOURCES.md` §4 says: *"the UI path is NOT the results path. Use
`/search/dailyfilings/` (not `/search/daily/`) and `/search/search/` (not
`/search/filings/`)."*

Half right. Measured:

| URL | Status | Body |
|---|---|---|
| `/search/dailyfilings/?DateFiledFrom=…&DateFiledTo=…&UtilityType=E` | **200** | the real results table (154 KB, 185 rows for two days) — **doc correct** |
| `/search/daily/?…same params…` | **200** | the empty search **form** page (15 KB) — **the trap is real but it is not a 302**, it is a silent success with no data |
| `/search/search/?…` | **302** → `/search/filings/?ControlNumber=35077&ItemMatch=Equal&SortOrder=Ascending` | a *normalising redirect* endpoint. It always redirects. |
| `/search/filings/?ControlNumber=35077&…` | **200** | **the real results page** (1.5 MB, 2,000 rows) — **doc inverted**: this IS the results path |

Two things follow:

1. **`/search/search/` is the form's `action`, not a results endpoint.** The live
   page is literally `<form action="/search/search/" id="searchForm" method="get">`.
   It normalises the submitted fields and 302s to `/search/filings/`. Crawling it
   is fine but pointless; we build the `/search/filings/` URL directly and keep a
   test asserting the 302 behaviour so a future change is caught.
2. **The dangerous failure is the 200-with-a-form-page**, not the 302. A wrong
   path returns HTTP 200 and parses cleanly to zero rows. Any parse that does not
   find the expected header set therefore returns `ErrNoResultsTable` naming the
   URL, rather than an empty success.

### The complete parameter set — read off the live form, not guessed

```
UtilityType  ControlNumber  ItemMatch  FilingParty  DocumentType  ItemNumber
DateFiledFrom  DateFiledTo  Description  FilingDescription  UtilityName  CCN_REG_NUM
```
plus `SortOrder=Ascending` and `Page=N`. `ItemMatch=Equal`. All keys are sent,
empty values included.

### The two tables have different columns

Not mentioned in the doc, and a shared row struct would have quietly produced
empty fields:

| Feed | Columns |
|---|---|
| daily filings | `Control Number, Item Number, Item Type, Date Filed, Utility Type, Filing Party, Filing Description` |
| docket results | `Item, File Stamp, Party, Item Type, Filing Description` |

Tables are selected with `htmltable.FindByHeaders`, never by index.

### Pagination and documents

- 2,000 rows per docket page; `&Page=N`, 1-based. Docket 35077 = 2,545 filings
  over 2 pages (the doc's 2,544 was right at time of writing; it grows).
- The item number links to `/search/documents/?controlNumber={cn}&itemNumber={item}`.
- Document URLs are `…/Documents/{ControlNumber}_{ItemNumber}_{DocumentId}.PDF`
  — **and `.ZIP`**, verified on item 2000 (`35077_2000_1446272.ZIP` alongside
  `35077_2000_1446273.PDF`). The extension is not always PDF; do not hardcode it.

### No generation-CCN detector was built

Per the brief and `docs/SOURCES.md` §4: competitive ERCOT generation files no
Certificate of Convenience and Necessity. `CCN_REG_NUM` appears only as a
passthrough query parameter. There is a comment in `docket.go` recording this so
nobody adds one later.

---

## 5. SGIA extraction — the real shapes, from 2,000 live descriptions

The doc's pattern (`"...between {TDU} and {GENERATOR LLC}"`, amendments as
`"Amendment No. N to the ERCOT SGIA between..."`) covers the majority but not the
tail. Measured over all 2,000 rows of docket 35077 page 1:

- **1,600 (80%) contain `between`.** 400 do not.
- The remaining 400 split into `WITH {party}` / `W/{party}` forms, a
  `{TDU-abbrev}-{Generator}` dash form, and rows that are not agreements at all.

### Cases the naive parser gets wrong, all now tested

| Case | Live example | Why it breaks |
|---|---|---|
| `and` **inside** an entity name | `the City of San Antonio acting by and through the City Public Service Board ("CPS Energy") and Padua Grid, LLC` | splitting on the *first* ` and ` yields "the City of San Antonio acting by" |
| commas + `LLC` on both sides | `CenterPoint Energy Houston Electric, LLC, and Cottonwood Bayou Storage LLC` | comma splitting is useless |
| TDU name ends in `INC.` | `AEP TEXAS INC. AND BT CANTWELL SOLAR, LLC` | sentence-ish splitting on `.` breaks |
| **`AMONG`, not `BETWEEN`** | `FIRST AMENDED AND RESTATED INTERCONNECTION AGREEMENT AMONG AEP TEXAS NORTH COMPANY…` | not in the doc |
| **trailing project parenthetical** | `… AND BT CANTWELL SOLAR, LLC (Arroyo Storage)`, `… (Trojan Solar)`, `… (BRP Seine BESS Project)` | not in the doc — it is a *separate* project name, and leaving it on corrupts the generator entity |
| a quoted parenthetical mid-string | `("CPS Energy")` | must **not** be stripped as a project name; only a *trailing* parenthetical is |
| **source typo, missing space** | `FIFTH AMENDMENTTO INTERCONNECTION AGREEMENT BETWEEN …` | real row, item 543 |
| non-agreement containing ` AND ` | `MOVED TO PROJECT NO. 30240, SEE ITEM # 763 -- WORKFORCE AND SUPPLIER DIVERSITY…` | must return `false`, not a bogus TDU/generator pair |
| only one party named | `GENERATION INTERCONNECTION AGREEMENT WITH ROUTE 66 WIND POWER LLC`, `INTERCONNECTION AGREEMENT W/TEXAS GULF WIND, LLC` | the other party comes from the **Party column**, not the description |

**Splitting rule chosen:** find every ` and ` / ` AND ` at **depth 0** (outside
parentheses *and* outside double quotes) and split at the **last** one. This is
correct on every observed case including the CPS Energy string. It is not
provably correct for a generator genuinely named `"X and Y LLC"`, so when more
than one depth-0 candidate exists the record is marked `Ambiguous: true` and
`Confidence` drops. Being explicitly unsure beats silently guessing on an
audit-trail product.

**Amendment vocabulary** is much wider than `Amendment No. N`. All of these
occur and all are parsed: `AMENDMENT NO. {n} TO …`, `AMENDMENT {ONE|TWO|…} TO …`,
`{FIRST|SECOND|THIRD|FOURTH|FIFTH} AMENDED AND RESTATED …`, bare
`AMENDED AND RESTATED …` (treated as amendment 1), `{FIRST|SECOND} AMENDMENT TO …`.

**Confidence is emitted, not hidden.** `high` for a depth-0 `between`/`among`
split with one candidate; `medium` for the `with`/`W/` form or an ambiguous
split; `low` for the dash form, which is only attempted when the prefix matches a
known TDU abbreviation.

---

## 6. Three defects caught in review, and why they matter

All three were found after the implementation passed its own tests. They are
recorded because each one produces output that *looks* correct, which is the
only kind of bug that survives to production in a data pipeline.

### 6.1 The pager was being emitted as a filing (PUCT) — found by parsing the real page

The Interchange renders its pager **inside** the results `<table>`:

```html
<tr><td colspan="5">«« « 1 2 » »» Export to Excel</td></tr>
```

`htmltable` correctly expands the colspan across all five columns, which gives
the row a non-empty item number and lets it pass the natural-key check. Parsing
the real 2,000-row page for docket 35077 produced **2,001 filings** — the extra
one a record whose item number, file stamp, party and description were all
`"«« « 1 2 » »» Export to Excel"`.

The curated test fixture had the pager trimmed out, so every test passed. It only
surfaced when the parser was run against the full 1.5 MB capture. **Lesson worth
keeping: a trimmed fixture tests the parser against the rows you already
understood.**

Fixed structurally rather than by matching the pager's text — `isSpannedRow`
rejects any row whose every column carries the same value, so a redesigned pager,
an export bar or a "no records found" banner are all caught by the same rule. A
genuine data row cannot trip it.

### 6.2 Line numbers were being hashed (TCEQ)

`NSRApplication.SourceLine` was part of the JSON payload, and `ContentHash` is
computed over the payload. The NSR export is sorted by received date descending,
so **one new filing shifts the line number of every row beneath it** and the
entire dataset reports as changed on any run in which anything was filed. That
turns the content hash — the mechanism that makes re-parsing an unchanged
artifact a cheap no-op — into pure noise.

A regression test asserts that the same logical row at two different line
positions produces the same RecordID *and* the same ContentHash. The field is now
`json:"-"`: still available while parsing, never hashed.

(This is the same hazard `core.Envelope.Payload` now documents, arrived at
independently.)

### 6.3 Unnumbered amendments were read as new agreements (PUCT)

`"AMENDMENT TO THE INTERCONNECTION AGREEMENT"` carries no `AMENDMENT NO. n`, no
ordinal word, and no word before `AMENDMENT` for an ordinal pattern to anchor on,
so it fell through every amendment rule and was classified as an original
agreement. **The count of new interconnections is the single most load-bearing
number this source produces**, and this inflated it. Now matched as
`amendment_unnumbered` with `AmendmentNumber = 0`, with a guard test asserting
that genuine new agreements are still not marked as amendments.

### A fourth, deliberately left as a guard rather than a fix

A results page whose column *headers* still match but whose *values* have moved
would silently yield zero rows and a nil error — indistinguishable from a quiet
day on a daily change feed, and it could run for months unnoticed. Header
matching cannot detect it. `ErrAllRowsDropped` now fires when a table holds three
or more rows and none produced a usable key. The threshold exists because a page
for a genuinely quiet day legitimately contains a pager row and little else.

---

## 7. Emitted record schemas

| Dataset | Natural key (→ `RecordID`) | Notes |
|---|---|---|
| `tceq.nsr` / `nsr_application` | `PermitNumber, ProjectNumber, CNNumber` | one RN legitimately yields several rows (2.7); keying on RN would collapse them |
| `tceq.permitsearch` / `permit_search` | `addnId` | the only unique field (2.7) |
| `tceq` / `linked_project` | `RN, PermitNumber` | `Matches` is a slice; unmatched rows are emitted with `MatchedBy: "none"` |
| `puct` / `daily_filing` | `ControlNumber, ItemNumber` | every daily row, agreement or not |
| `puct` / `interconnection_agreement` | `ControlNumber, ItemNumber` | only when `ParseSGIA` succeeds; the plain filing row is still emitted too, so nothing is lost |

All records carry `SourceURL`, `ArtifactKey`, `FetchedAt`, `ObservedAt` and
`ContentHash` per the `core.Envelope` contract. `ObservedAt` is the filing date
(PUCT) or the TCEQ received date (NSR) — never the fetch time.

---

## 8. What the AWS / CLI agent must wire up

1. **Constructors, not `init()`.** Register these explicitly:
   `tceq.NewNSR`, `tceq.NewPermitSearch`, `puct.NewDailyFilings`, `puct.NewDocket`.
2. **Exclude `tceq.nsr` from default runs.** It reports its own robots status; the
   registry must honour it. Enabling it is an operator decision that needs
   `AllowRobotsDisallowed: true` set deliberately, and should be reviewable.
3. **Rate limits.** Both agencies are under-provisioned. Suggested `fetch.HostRate`:
   `permit-search.tceq.texas.gov` 0.34 req/s burst 1;
   `interchange.puc.texas.gov` 0.34 req/s burst 1;
   `www2.tceq.texas.gov` 0.2 req/s burst 1 *if it is ever enabled*.
4. **Schedules.** `puct.daily` is the daily trigger (it is the only Texas source
   with a native change feed). `puct.docket` weekly. `tceq.permitsearch` daily —
   the token is per-run and the full statewide sweep is 12 requests at pageSize
   200, which is cheap.
5. **Checkpoints.** `puct.daily` stores `{"last_filing_date":…}` under its source
   name and only advances it after a successful write. A wiped state store causes
   a bounded re-crawl (`InitialLookbackDays`), not an unbounded one.
6. **`Job.Attempt`** must be populated from SQS `ApproximateReceiveCount`
   (already flagged in `NOTES-adapters.md` item 8) — the docket crawler widens
   its page fan-out backoff on retry.
7. **Secrets: none.** No API keys, no logins, no cookies on either agency.

## 9. Concerns for the owner of `internal/core`

Not blocking; `core.go` was not modified.

1. **There is no way for a `Crawler` to declare itself robots-restricted.**
   `ARCHITECTURE.md` says such sources are "marked in the source registry and
   excluded from default runs", but the `Crawler` interface has no field or method
   for it, so `tceq.nsr` exposes its own `RobotsRestricted()` that the registry
   cannot see through the interface. An optional interface
   (`interface{ RobotsRestricted() bool }`) type-asserted by the registry would
   make the exclusion automatic instead of a wiring convention someone can forget.
2. **`Result` has no field for partial success or per-record warnings.** Ragged
   NSR rows and low-confidence SGIA parses are reported through `Notes` (free
   text) and the logger. If run manifests ever need to count them, that wants a
   structured field.
3. Echoing `NOTES-parse.md`: `Envelope.Payload` being `any` means a payload
   marshalled once as a struct and once as a map hashes differently. Both packages
   use exactly one payload type per dataset, per the convention `records.Builder`
   nudges toward.
