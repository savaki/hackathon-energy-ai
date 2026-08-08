# NOTES — federal ownership and Texas economic-development signals

Three source packages: `internal/sources/ferc`, `internal/sources/txcomptroller`,
`internal/sources/eia`. Nothing outside those three directories was touched;
`internal/core/core.go` is unmodified and no defects were found in it.

```
internal/sources/eia/
  status.go         the construction-progress ladder, (P)→…→(OP), as an ordered enum
  payload.go        Generator payload, Release arithmetic, coverage note
  crawler.go        discover (HEAD-probe months) / fetch / parse
  probe/            build-tagged tool that regenerates the testdata fixture
internal/sources/txcomptroller/
  tables.go         the five-table registry: endpoints, keys, change columns, caveats
  hint.go           project_type_hint derivation from filing venue + free text
  checkpoint.go     lst_upd_ts cursor, and the refusal to checkpoint on updatedAt
  api.go            DataTables server-side query builder + polymorphic response
  payload.go        one Record shape across five disagreeing schemas
  crawler.go        discover / fetch (CSV mirror, API fallback) / parse
internal/sources/ferc/
  catalog.go        runtime dataset-slug resolution, API-key handling
  ownership.go      OwnershipEdge, Coverage, entity normalisation, Chain
  graph.go          the ownership-graph resolver
  parse.go          Form 556 and MBR CSV → edges
  elibrary.go       AdvancedSearch client and the docket feed
  crawler.go        discover / fetch / parse for both datasets and eLibrary
```

Status: `go build ./internal/...`, `go vet ./internal/sources/...` clean;
`go test -race -count=2` passing on all three; coverage **ferc 88.2%,
eia 85.2%, txcomptroller 81.5%**; `CGO_ENABLED=0 GOOS=linux GOARCH=arm64
go build ./internal/...` clean. Every exported symbol is documented. No test
makes a network call.

> `go build ./...` currently fails on `cmd/lambda-worker`, which has a
> `config.go` and a `router.go` but no `main` yet. That is the CLI/AWS agent's
> in-flight work, not a regression from here.

---

## Read this first: live data contradicted the spec in four material ways

`docs/SOURCES.md` was verified on 5 August 2026. Re-verifying on 6 August found
four differences that change what can be built. **Live data won in every case.**

### 1. FERC bulk data now requires an API key — this is the big one

`api.data.ferc.gov` is up, but every path under `/v1/` answers an
unauthenticated request with `403 API_KEY_MISSING`:

```json
{"error":{"code":"API_KEY_MISSING","message":"No api_key was supplied.
  Sign-up for a key at https://data.ferc.gov/developer/gettingstarted/sign-up-form/"}}
```

The spec's "free bulk CSV/XLSX download, **no login, no key**" no longer holds.
Consequences, and how the package handles each:

| Consequence | Handling |
|---|---|
| Dataset **discovery still works** — the catalog is open | `discover` runs and resolves every identifier with no key |
| **Fetch cannot work** without a key | Fails with `ErrAPIKeyRequired`, quoting `APIKeySignupURL` |
| The exact download **route** could not be confirmed without a key | `Config.DownloadPathTemplate`, default `/dataset/{dataset_id}/download`; an operator with a key sets it once instead of waiting for a code change |
| Keys are credentials | `redactKey` strips `api_key=` from artifact metadata, record `SourceURL`, error messages and job IDs. Four tests cover this; a key rotation deliberately does not change job identity |

**Action required:** someone must sign up for a free key at
`https://data.ferc.gov/developer/gettingstarted/sign-up-form/`, set
`FERC_API_KEY`, and confirm the download path. Until then the FERC *parse* path
is fully implemented and tested but the *fetch* path is blocked. Feeding a
manually downloaded export into the object store exercises the whole pipeline
today.

Because the bulk bytes could not be obtained, `internal/sources/ferc/testdata/*.csv`
are **synthesised to the column lists in docs/SOURCES.md**, not captured live.
The values are invented; the column names are the part that must match reality
and are the first thing to re-verify once a key exists. `ParseDataset` fails
loudly on a missing required column rather than emitting zero rows, so drift
surfaces as an error naming both the wanted column and the header actually found.

### 2. The FERC catalog path in the spec is a 404

`/data-assets/` → **404**. The live path is **`/datacatalog/`**. The registry is
in the page's `__NEXT_DATA__` script at `props.pageProps.datasets[]`, with
`{asset_title, dataset_title, pfdp_asset_id, pfdp_dataset_id, pfdp_url}`.
`ParseCatalog` also accepts the bare JSON served at
`/_next/data/{buildId}/datacatalog.json`, but the `buildId` changes on every
FERC deploy, so the HTML page is the stable entry point.

All six dataset IDs in the spec were confirmed present — 35/36/37 Form 556,
14/16 MBR, 26 CID — but **nothing in the code reads them**. Resolution is by
name, per FERC's own warning that IDs may change, with a test that renumbers
every dataset and asserts resolution is unaffected. One naming trap: dataset 26
is catalogued as **"FERC Company Identifier Listing"** under
**"Company Registration"**, not "CID Listing"; that is what `DatasetSpec.Aliases`
is for.

### 3. eLibrary `GetATMSdocs` does not exist

The spec names `GetATMSdocs` as the new-docket feed. It is not a real endpoint:
every path under `https://elibrary.ferc.gov/eLibraryWebAPI/api/Docket/` resolves
to a **default ASP.NET Web API scaffold** returning `["value1","value2"]`
regardless of arguments — `GetATMSdocs`, `GetDockets` and a bare `Docket` all
return the same two strings.

What does work, and is what the package uses:

- Base URL `https://elibrary.ferc.gov/eLibraryWebAPI/api`, read from the
  application's own `assets/config/app-settings.json`.
- `POST /Search/AdvancedSearch` with the 26-field DTO recovered from the live
  application bundle. `NewELibraryQuery()` returns it pre-filled.
- **A `null` in any string field is fatal.** The service answers `200` with
  `{"success":false,"errorMessage":"Object reference not set to an instance of an object."}`.
  Empty strings work. This cost about an hour and there is a test pinning it.
- `dateType` is `"filed_date"`; categories are `["Issuance","Submittal"]`.
- **The misspelling is real, and is on the response and download side.**
  The request field is `accessionNumber`; the download endpoint requires
  `DownloadPDF?acesssionNumber=` with **three s**. `ELibraryHit` decodes both
  spellings and `DownloadPDFURL` emits the misspelled one. Correcting it breaks
  the request.

**Unresolved, and it matters:** every anonymous `AdvancedSearch` returned
`{"totalHits":0,"success":true}` — including broad queries the web UI answers
with thousands of documents. The bundle contains an `isFERCNetwork` check, so
anonymous access may be silently degraded. Rather than treat that as a normal
empty result, `Search` returns `ErrELibraryNoResults` alongside the response,
`fetchELibrary` logs a warning and stamps `WARNING` into `Result.Notes`, and the
empty response is still captured as an artifact. **Verify a known-good docket
against the web UI before trusting this feed.** A silent empty feed is the
failure mode that looks healthiest.

### 4. Texas Comptroller: the 2,000-row cap and the CSV story are both inverted

The spec says the API caps at ~2,000 rows with no offset, and that the CSV
mirrors are the full-pull path. Live, on 6 August 2026:

| Claim | Live behaviour |
|---|---|
| API caps at ~2,000 rows | **False.** `length=5000` returned all 4,326 `ch380` rows in one response |
| No offset | **False.** `start=4320` returned exactly the last six rows |
| CSV mirrors are the full-pull path | **True for four of five tables.** JETI's advertised `downloadLink` returns `AccessDenied` |

The API base is `https://api.comptroller.texas.gov/open-data/v1`, tables at
`/tables/{name}`, speaking the **DataTables server-side protocol**. Every column
needs a complete positional descriptor; omitting `columns[i][search][regex]`
returns `400 {"error":"\"search.regex\" is required"}`.

The package still pages (`APIPageLimit`, `APIMaxPages`) because an undocumented
cap appearing under load would truncate a pull silently, and still prefers the
CSV mirror because it is one conditional request carrying `ETag` and
`Last-Modified`. It falls back mirror → API automatically on a transport error,
a non-2xx status, or a body that is not CSV — which is what happens when object
storage answers a withdrawn object with an XML `<Error>` document.

Two more differences worth knowing:

- **`ch312-abatement` has 12 CSV columns, not 63, and no `NAICS Code` at all.**
  The spec's "NAICS blank in 94% of rows" understates it: the column is absent
  from the export. Industry must be inferred.
- **A fifth table exists that the spec does not mention**:
  `ch312-abatement-report`, post-abatement property valuations, 955 rows. It is
  registered as `TableAbatementReport` and flagged as lagging.
- **CSV headers are human labels; the API uses snake_case.** `Reinvestment Zone
  Name` versus `abat_zone_nm`, for the same field. Both paths are mapped to one
  `Record` shape.
- **The two table families use different date formats in the same database.**
  Chapter 380 writes `2006-01-02`, Chapter 312 writes `01/02/2006`. Parsing
  `06/08/2026` with the wrong layout silently yields a date months out. Layouts
  are declared per table in `Table.DateLayouts`.

### Confirmed exactly as specified

- **EIA-860M.** Sheet `Planned`, **header row 3**, 23 columns, and
  **539 ERCO rows** — the spec's number, to the row. Status codes arrive as full
  text with a parenthesised prefix. Coordinates present.
- **The Kent County fixture.** `"Kent County DC RZ 2026 Reinvestment Zone"`,
  **974 acres**, created **2026-06-08**, Kent CAD, record `000019813`, submitted
  2026-06-10. It is pinned as an integration test.
- **`createdAt`/`updatedAt` are reload artifacts.** Proven, not assumed: a
  Chapter 380 row whose own `lst_upd_ts` is `2022-01-04T04:33Z` carries
  `updatedAt` of `2026-08-05T11:22Z` — the same value as every other row.
- **`www.ferc.gov` content is Cloudflare-blocked** (403 on `/qf-filings`), while
  `robots.txt`, `data.ferc.gov` and `elibrary.ferc.gov` are open.
  `data.ferc.gov/robots.txt` is `Disallow:` — nothing excluded.

---

## Emitted record schemas

All payloads sit inside `core.Envelope` and carry `SourceURL`, `FetchedAt`,
`ArtifactKey` and an `ObservedAt` that is **the source's own event date**, never
the fetch time.

| Source | Dataset | Payload | Natural key | `ObservedAt` |
|---|---|---|---|---|
| `eia.860m` | `generators_planned`, `generators_operating`, `generators_planned_pr` | `eia.Generator` | plant ID + generator ID | first day of the report month |
| `txcomptroller` | `ch312_reinvestment_zones`, `ch380_agreements`, `ch312_abatements`, `ch312_post_abatement_valuations`, `jeti_agreements` | `txcomptroller.Record` | table + record/agreement number | zone created → effective → submission → last-updated, first non-zero |
| `ferc` | `ownership_edge` | `ferc.OwnershipEdge` | dataset + docket + owner + owned + kind + sequence + plant + generator | filing date where known |
| `ferc` | `company` | `ferc.Company` | dataset + CID + normalised name | — |
| `ferc` | `form556_facility` | `ferc.Facility` | dataset + docket + normalised facility | — |
| `ferc` | `elibrary_document` | `ferc.ELibraryHit` | `elibrary` + accession + docket | docket filing date |

Object keys follow `docs/ARCHITECTURE.md` exactly:
`raw/{source}/{dataset}/{yyyy}/{mm}/{dd}/{sha256[:12]}-{name}.{ext}`. The EIA
date path is the **report month**, not the fetch date, so re-fetching a release
lands on the same key.

### Coverage boundaries are in the data, not only in the docs

Every ownership record carries `Coverage{Regime, Dataset, Weighted,
ReportingThreshold, Limits[]}`. A consumer that never reads this file still sees
that Form 556 covers only PURPA qualifying facilities, that line 5b requires an
upstream owner only when it is **both** ≥10% equity **and** a utility or holding
company — so financial sponsors are under-reported — and that MBR publishes no
percentages at all. Same pattern in the other two packages: `eia.Coverage`
carries the 1 MW survey floor and the snapshot-not-event-log caveat;
`txcomptroller.RecordCoverage` carries `early_signal`, `typical_lag`,
`excludes_data_centers` and `self_reported`.

---

## The ownership-graph API

```go
g, warnings, err := ferc.BuildGraph(map[string][]byte{
    ferc.SpecForm556Direct.Key:          directCSV,
    ferc.SpecForm556Upstream.Key:        upstreamCSV,
    ferc.SpecMBREntitiesToEntities.Key:  mbrEntitiesCSV,
    ferc.SpecMBREntitiesToGenAssets.Key: mbrGenAssetsCSV,
})

chain := g.Resolve("Blue Ridge Solar")
chain.UltimateParent    // "Meridian Global Holdings Inc."
chain.Hops              // each with Regime, SourceDataset, PercentEquity, Weighted, Depth
chain.FullyWeighted     // only then is CumulativePercent meaningful
chain.CumulativePercent // nil unless every hop carries a percentage
chain.Confidence        // none | low | medium | high
chain.Notes             // why that grade, in words
chain.Regimes           // which regimes contributed
chain.Ambiguous / .CycleDetected / .Truncated

g.OwnersOf(name)        // edges, best evidence first
g.PlantOwners()         // indexed by EIA_Plant_Code — the cross-domain join
g.ResolvePlant("66342") // chains for every entity attached to an EIA plant
ferc.ChainFromUpstreamSequence(edges) // one filing's declared chain, by Sequence
```

Design decisions worth arguing with:

- **`PercentEquity` is `*float64`, and MBR's is always nil.** Encoding an
  unweighted edge as `0` would let a consumer's sum-to-100 check pass on
  fabricated data. `Weighted` separately distinguishes "this regime has no
  weights" from "this filer left the field blank" — the pointer alone cannot.
  MBR's `Amount` column is **capacity in MW**, not a share, and is deliberately
  not mapped to a weight; there is a test asserting a 152.7 never becomes a
  percentage.
- **Confidence grading is deliberately pessimistic.** An MBR-only chain is
  `low` however long it is, because affiliation is not a quantified share. A
  mixed chain is `medium`. `high` requires every hop to be a weighted Form 556
  edge and a natural termination.
- **Cycles and depth limits are reported, not raised.** Circular ownership
  genuinely occurs in these filings; refusing to answer is less useful than
  answering with `CycleDetected` attached.
- **An unknown entity is not an error.** It resolves to itself with
  `ConfidenceNone` and a note that *absence of an edge is not evidence of
  independence* — which, given the coverage boundaries above, is the single most
  important thing to say.
- **`NormalizeEntity` drops periods without splitting.** "L.P." must collapse to
  `lp`, not to `l` + `p`; that was a real bug caught in review. Corporate-form
  suffixes are stripped, but word order is preserved and a holdco never collapses
  into its operating twin.

---

## Texas: `project_type_hint`

`DeriveProjectTypeHint(venue, name, text)` returns
`{Type, Confidence, Reasons[], Excluded[], Venue}`.

**Filing venue is the load-bearing input.** JETI statutorily excludes data
centers, so a JETI filing is high-confidence evidence *against* one no matter
what the project is called — that exclusion is applied first and no keyword can
override it. Chapter 312 and 380 have no such carve-out, so a name like
"Kent County DC RZ 2026" is what does the work there. A JETI filing that *is*
named like a data centre is reported as **contradictory evidence** rather than
resolved silently; that is exactly the row a human should look at.

Every non-unknown classification carries its reasoning, because a
classification a human cannot audit is not usable as evidence. Reason strings
are sorted and overlapping keywords are collapsed to the longest — `" dc "` and
`" dc rz"` are one piece of evidence, not two, and counting them twice promoted
a single weak name match to medium confidence until review caught it.

## Texas: checkpointing

`CheckpointBuilder` is the **only** way to advance a cursor in the package, and
it refuses a forbidden column rather than documenting the rule:

```go
cb := txcomptroller.NewCheckpointBuilder(table, previous)
for _, row := range rows { cb.Observe(row) }
cp, err := cb.Checkpoint(clock.Now())  // ErrForbiddenCheckpointField if misused
```

Two cursors, not one: `LastChange` from the table's own change column and
`MaxSequence` from its record number. A row with a blank change time would be
invisible to a time-only cursor; a numeric-only cursor misses an edit to an
existing row. Cursors **never move backwards**, so a partial or stale export
cannot rewind them. `ch380` checkpoints on `lst_upd_ts`; the Chapter 312 family
on `Submission Date`; JETI exposes no change column at all and is a full pull
every time — 38 rows, so it does not matter.

`createdAt`/`updatedAt` are also stripped from `payload.raw`, because a value
that changes nightly for every row would put every record into the content hash
as changed on every crawl.

## EIA: the status ladder

`ParseStatus` splits `"(P) Planned for installation, but regulatory approvals
not initiated"` into a code and a description. `StatusCode.Rank()` gives
`P=1, L=2, T=3, U=4, V=5, TS=6, OP=7`; availability codes `SB`/`OA`/`OS`/`RE`
return `0` and `OnLadder()` false, because a standby unit is not *less built*
than an operating one. **Compare `Rank()`, never the codes** — `"TS" < "U"` as
strings, which is backwards. `Advanced(from, to)` is false whenever either code
is off-ladder, so `(OP)→(SB)` is not reported as a regression.

An unrecognised code is preserved verbatim rather than collapsed to a catch-all,
so a new EIA code appears in the data as itself.

Two operational traps, both tested:

- **Only the current release is at the canonical URL.** Earlier months `301` to
  an HTML index. `discover` HEAD-probes months newest-first; `fetch` verifies
  the ZIP magic bytes and rejects with `ErrNotAWorkbook`, so an HTML page is
  never stored under an `.xlsx` key to fail confusingly in a parse job later.
- **The header row is found by marker scan, not hardcoded to 3.** There is a
  test that shifts the table down two rows and asserts the parser follows.
- Blank cells arrive as a single space, not `""`. `field.Norm` handles it.
- `Planned_PR` is Puerto Rico, not a superset of `Planned`. A test asserts no
  record appears in both.

---

## What the AWS/CLI agent must wire up

Constructors are exported; there is no `init()` registration anywhere.

```go
reg.Register(eia.New(eia.Config{}))                    // zero value is production
reg.Register(txcomptroller.New(txcomptroller.Config{})) // zero value is production
reg.Register(ferc.New(ferc.Config{APIKey: os.Getenv("FERC_API_KEY")}))
```

1. **`FERC_API_KEY` is a new required secret.** Without it, FERC discovery works
   and every fetch fails with `ErrAPIKeyRequired`. Put it in Secrets Manager or
   an encrypted SSM parameter, not a plain Lambda environment variable — and
   note the package already redacts it from artifact metadata, record
   `SourceURL`s, errors and job IDs, so nothing downstream needs to.
2. **Confirm `FERC_DOWNLOAD_PATH_TEMPLATE`** once a key exists, and surface it as
   `Config.DownloadPathTemplate`. The default is a best guess.
3. **Rate-limit domains** — one queue each, per `docs/ARCHITECTURE.md`:
   `www.eia.gov` (one 14 MB file a month), `assets.comptroller.texas.gov`,
   `api.comptroller.texas.gov`, `data.ferc.gov`, `api.data.ferc.gov`,
   `elibrary.ferc.gov`. The Comptroller and eLibrary hosts are the ones to be
   gentle with.
4. **Schedules.** `txcomptroller` daily — the reinvestment-zone table is the
   earliest signal in the system and its discovery already prioritises it.
   `eia.860m` weekly, since it publishes monthly and the probe is three cheap
   HEADs. `ferc` datasets weekly; the eLibrary docket feed daily.
5. **Memory.** The EIA parse holds a ~14 MB workbook plus excelize overhead;
   512 MB is comfortable, 256 MB is not. The Comptroller `ch380` CSV is ~4 MB.
   The FERC upstream-ownership export is **221,341 rows** — it streams through
   `delimited`, but budget for it.
6. **`Job.Priority` is a local hint only.** All three crawlers set it
   (early-signal tables higher). SQS ignores it; the AWS equivalent is a
   separate queue, per `NOTES-adapters.md` item 9. Nothing depends on ordering
   for correctness.
7. **`deps.State` may be nil** and `txcomptroller` degrades to no checkpointing
   rather than failing — useful for a one-shot replay. Only `txcomptroller` uses
   `StateStore`; the other two are stateless beyond conditional-request
   validators, which `internal/fetch` owns.
8. **`ParseInput` is exported on all three crawlers.** `crawlctl` can replay a
   stored artifact with no queue and no network, which is the point of the
   fetch/parse split. `txcomptroller.ParseInput.SkipCheckpoint` exists so a
   backfill cannot advance the live cursor past rows the incremental crawl has
   not seen.
9. **`ferc.BuildGraph` is not a crawler entry point.** It is the query-side API
   over already-parsed exports. Whatever serves ownership lookups should hold one
   `Graph` per refresh and swap it atomically; a `Graph` is not safe for
   concurrent mutation, and is read-only once built.

## Open questions handed back

- **Does anonymous eLibrary AdvancedSearch actually work?** Everything returned
  zero hits with `success:true`. Either an undocumented required field, or
  degraded anonymous access. Blocks the docket feed's usefulness, not its
  correctness. Verify against the web UI.
- **Do intra-ERCOT-only sellers appear in MBR at all?** Still unresolved — it
  needs the real datasets, which need a key. Recorded as a coverage limit on
  every MBR edge rather than assumed either way.
- **The FERC download route** is a template until someone with a key confirms it.
- **`ferc/testdata/*.csv` column names are from the spec, not from live bytes.**
  First thing to re-verify with a key.
- **EIA `Operating` sheet parsing is implemented but untested against ERCOT
  volume.** It shares the row parser with `Planned` and adds retirement columns
  the payload does not yet model.
