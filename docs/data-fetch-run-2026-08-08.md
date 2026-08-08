# Data fetch run — 2026-08-08

## Outcome

The hackathon backfill produced **922,693 unique normalized records** from the
currently runnable sources. The local object store occupies **735 MB** and
contains **1,211 raw artifacts** plus **1,293 compressed normalized-record
parts**.

Output directory:

`tmp/energy-hackathon/crawler/fetch-20260808/data`

There are 922,711 physical normalized rows. The 18-row difference from the
unique count is repeated conference-speaker record IDs; all source totals below
use unique record IDs.

## Records by source family

| Source family | Unique records | What was captured |
|---|---:|---|
| RRC | 492,575 | 492,329 pipeline segments and 246 drilling permits |
| FERC | 337,657 | 286,492 ownership edges, 44,733 Form 556 facilities, and 6,432 companies |
| ERCOT | 39,255 | 38,913 MORA records and 342 GIS records/diffs from three local workbooks |
| Austin municipal | 31,406 | Commercial permits from 2024-01-01 through 2026-08-07 |
| Texas Comptroller | 8,000 | Chapter 312, Chapter 380, JETI, reinvestment-zone, and post-abatement records |
| PUCT | 5,676 | 3,292 filings and 2,384 interconnection agreements from configured feeds/dockets |
| Counties | 2,864 | 39 meetings and 2,825 agenda items from configured Legistar jurisdictions |
| Conferences | 2,371 | 709 sessions, 1,653 speakers, and 9 events |
| TCEQ | 2,230 | Permit-search records, all with coordinates |
| EIA-860M | 539 | Texas planned-generator rows from the June 2026 release |
| OEM press | 120 | Parsed GE Vernova and Siemens Energy press releases |
| **Total** | **922,693** | |

## Source-specific observations

- **RRC pipelines:** the backfill reached the end of the live TPMS layer at
  exactly 492,329 segments. Early local queue retries were reconciled by stable
  record IDs; the final stored and unique counts both equal 492,329.
- **FERC:** all six configured bulk datasets are represented. Five came from
  the authenticated API. The Form 556 main endpoint repeatedly returned 502,
  so its public website CSV-export route was used instead. FERC details reported
  46,792 rows while that export contained 46,604; normalization retained 44,733
  unique facility keys after duplicate collapse.
- **FERC eLibrary:** the QF26 and ER26 searches returned `success=true` with
  zero hits. The bulk FERC tables above are unaffected, but the empty eLibrary
  feeds should not be treated as proven complete without checking the web UI.
- **ERCOT MORA:** 22 editions produced 38,913 records. The July 2025 workbook's
  reshaped Resource Details sheet could not be parsed, so that one edition lacks
  `mora_resources`; its other MORA tables were captured.
- **ERCOT GIS:** this is limited to the three workbooks already supplied in the
  local drop directory (December 2018, June 2026, and July 2026).
- **SEC full-text search:** all five configured searches were rejected with HTTP
  403 from this environment, so SEC contributed no records. Those jobs were
  preserved under `work/structured_small/blocked-sec-403`.
- **Conference parsing:** five `speaker-library-test` pages contained only
  Organization JSON-LD and no Person or Event data. They were preserved as
  non-data failures under `work/web_sources/ignored-nondata-test-pages`.
- **Robots exclusions:** `conferences.dcw` and `tceq.nsr` were not fetched.
  Their sites explicitly disallow this crawler path; no compliant automated
  acquisition route is configured.

## Scope caveats

This is a full drain of the crawler's **configured seeds**, not a claim that
every source's entire historical universe was collected. Important configured
boundaries include the Austin date range, selected PUCT dockets, the current
EIA-860M planned-generator/Texas filter, recent FERC eLibrary windows, and the
three available ERCOT GIS workbooks.

## Crawler fixes made during the run

- Updated FERC from the obsolete `/download` route to the documented `/data/`
  route, moved the key into the `X-Api-Key` header, and added parsing for the
  current JSON response shape.
- Reduced RRC TPMS work units from 25 pages to 10 and gave local CLI backfills a
  longer request timeout, response cap, and queue visibility lease. Lambda/AWS
  defaults remain unchanged.
- Removed six stale local queue files that had embedded the FERC key in URLs;
  no copy of the key remains anywhere under the fetch-run directory.

All Go packages passed with `CGO_ENABLED=0 go test ./...` after these changes.
