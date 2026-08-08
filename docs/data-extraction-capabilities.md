# Data extraction capabilities report

**Prepared:** August 8, 2026  
**Scope:** Data-source adapters, captured records, extraction schemas, and application wiring in this repository.

## Executive summary

The repository contains a broad crawler proof of concept and a narrower application implementation:

- **18 registered source adapters** exist in `tmp/energy-hackathon/crawler`; **16 are enabled by default** and 2 deliberately refuse collection for robots-policy reasons.
- The adapters implement **35 source-shaped record datasets**. The checked-in local corpus currently contains **83,817 logical records across 30 datasets**, stored in **696 compressed JSONL batch parts**. This is a partial verification corpus, not a production backfill.
- The extraction work can normalize those records into project, person, and conference-session signals. A checked-in evaluation set covers **201 records**: **57 of 131 project candidates** were retained as relevant, and all **70 conference person/session records** were normalized.
- The strongest project data is available from **ERCOT GIS, PUCT, EIA-860M, ERCOT MORA, TCEQ Permit Search, SEC EDGAR, and Texas Comptroller**. Together they can supply project identity, participants, capacity and technology, location, interconnection and permitting milestones, target dates, corporate identifiers, and source evidence.
- The strongest people data is available from **conference publishers**. It supplies speaker identity, title, company, biography, LinkedIn URL when published, session appearances, topics, and event timing—enough to rank ICP fit and conference relevance.
- The main operational gap is not source access. It is the **missing production bridge from source observations to canonical entities**. The scheduled `cmd/ingest` handler still writes a placeholder project. A tested PUCT daily-filings fetch/evaluate/store slice exists under `lambda/internal/fetchpipeline`, but it is not yet invoked by that handler or exposed through GraphQL.

In practical terms, the code can already build a strong evidence-backed project radar and speaker radar. It cannot yet produce a trustworthy unified live application without scheduling, entity resolution, materialization, and API work.

## What “available” means in this report

| Level | Meaning |
|---|---|
| **Live-capable** | An implemented adapter can fetch a public source without special authorization and parse it into records. It may still need scheduling and deployment. |
| **Local-drop** | Parsing and history logic work, but source policy requires an operator-supplied file rather than an automated network fetch. |
| **Key-gated** | The adapter is implemented, but part of the source requires an API key. |
| **Policy-blocked** | The adapter intentionally refuses to request the source under the checked-in policy. |
| **Captured** | At least one parsed record is present in the repository’s local corpus. Capture volume is test evidence, not an estimate of total source coverage. |
| **Production-integrated** | The main Lambda ingest, DynamoDB model, and GraphQL API consume and serve the data. This is currently true only for the placeholder project path; the real source pipeline is not fully connected. |

## Source-by-source capability matrix

### Project and infrastructure sources

| Source / adapter | Acquisition status | Datasets | Data we can extract | Highest-value signal | Important limits |
|---|---|---|---|---|---|
| **PUCT Interchange daily filings** (`puct.daily`) | **Live-capable**; anonymous; date-checkpointed | `daily_filing` | Control number, item number/type, filed date, utility type, filing party, filing description, and documents URL | Daily evidence of newly filed Texas utility and project activity | High noise; description often lacks MW, county, coordinates, or a stable project ID |
| **PUCT docket filings** (`puct.docket`) | **Live-capable**; anonymous | `docket_filing`, `interconnection_agreement` | Docket/control and item IDs, file stamp, party, description, document link; parsed generator, TDU, agreement type, amendment pattern, and confidence | Executed or amended interconnection agreements and large-load docket activity | Coverage depends on configured docket numbers; description parsing does not replace document-body extraction |
| **ERCOT GIS** (`ercot.gis`) | **Local-drop by default**; network endpoints gated | `gis_large_gen`, `gis_small_gen`, `gis_inactive`, `gis_cancellation`, `gis_commissioning`, `gis_change` | INR/base INR, project and interconnecting entity, county, POI/substation/bus/kV, MW, fuel/technology, study phase, projected COD, financial security/NTP, detailed study/construction/energization milestones, permit states, and monthly field changes | The most complete project lifecycle record; month-over-month diffs turn snapshots into stage-change events | No source coordinates; split INRs complicate lineage; ongoing liveness requires a compliant monthly file drop or written access |
| **ERCOT MORA** (`ercot.mora`) | **Live-capable** on permitted ERCOT paths | `mora_outlook`, `mora_capacity`, `mora_resources`, `mora_prrm` | Outlook MW and highest-risk hour; capacity category installed/available MW; unit name/code, INR, county, fuel, zone, in-service year, installed/rating MW; PRRM metrics and percentile curves; edition dates and URLs | Resource-adequacy context and confirmation that units are expected to be available in specific outlook periods | Not an early discovery feed; one historical workbook layout is known to need another parser variant |
| **EIA-860M** (`eia.860m`) | **Live-capable**; monthly public workbook | `generators_planned` | Entity and plant IDs/names, generator/unit IDs, state/county, balancing authority, coordinates, nameplate/summer/winter MW, technology, fuel and prime mover, construction-status ladder, planned operation month, report month | Structured independent confirmation of capacity, technology, location, and construction maturity | Excludes generators under 1 MW; monthly snapshot; usually later than origination-stage filings |
| **TCEQ Permit Search** (`tceq.permitsearch`) | **Live-capable** using an anonymous bearer token | `permit_search` | RN/CN and permit identifiers, permitted/operator/entity names and roles, AIR/NSR program, status, NAICS/industry, county/city/ZIP/location, latitude/longitude, region, affiliation date | Geocoded evidence of a pending air-permit record and regulated-entity identity | Permitted endpoint cannot apply the high-value power-unit filter; relevance is low without downstream classification |
| **TCEQ NSR power-project search** (`tceq.nsr`) | **Policy-blocked** by default | `nsr_application` | Parser supports permit/project numbers, customer/legal name, CN/RN, project type/status/name, received/complete/renewal dates, regulated entity, physical location, county/nearby city/region, applicable rules, and unit ID | A high-precision pending electric-generation permit feed | The source path has a blanket robots block; no records should be fetched without documented authorization |
| **Texas Comptroller** (`txcomptroller`) | **Live-capable**; public CSV/API | `ch380_agreements`, `ch312_reinvestment_zones`, `ch312_abatements`, `ch312_post_abatement_valuations`, `jeti_agreements` | Agreement/record and prior-record IDs, project/zone and beneficiary names, local government, county/CAD/school district, agreement/status/type, zone acreage, incentive/base value, effective/created/expiration/submission/update dates, scope and summary, source row, and derived project-type hint | Reinvestment-zone creation and economic-development agreements can precede public project announcements | Mostly self-reported and text-light; relevance varies sharply by table; JETI excludes data centers by statute |
| **SEC EDGAR full-text search** (`sec.fts`) | **Live-capable** with a declared contact User-Agent | `fts_hits` | Search phrase/family, accession and document filename, CIK, company, ticker, filing/form/document type, file and period dates, 8-K items, business/incorporation locations, SIC, file number, and archive document URL | Corporate disclosure of PPAs, interconnection agreements, combined-cycle plants, behind-the-meter systems, and data-center campuses | Search hits contain limited prose until the filing document is fetched; 10,000-result search window; documents are opt-in |
| **FERC bulk data and eLibrary** (`ferc`) | **Key-gated** for bulk data; eLibrary path separate | `ownership_edge`, `company`, `form556_facility`, `elibrary_document` | Direct/upstream ownership edges, owner/owned entity names and normalized keys, equity percentages, relationship dates, CID, utility flags, EIA plant/generator/unit IDs, facility/docket/capacity data; eLibrary accession, docket, filing date, applicants, description, class/type and availability | Corporate ownership graph and federal docket evidence that can connect project LLCs to parent companies | Bulk route requires `FERC_API_KEY`; current real corpus contains no FERC records and checked-in bulk fixtures are synthetic |
| **RRC drilling permits** (`rrc.permits`) | **Live-capable** from the permitted daily bulk file | `drilling_permits` | Permit/status/API numbers, operator number/name, lease and well, application/issue/amend/spud/expiry lifecycle, well type, depth, acreage, gas-well flag, nearby-city bearing/distance, field IDs, and NAD27 surface/bottom-hole coordinates | Early gas-supply and upstream development context for gas-to-power projects | Most drilling records are not power projects; county is initially a numeric code; coordinates require NAD27-to-WGS84 conversion |
| **RRC pipelines** (`rrc.pipelines`) | **Live-capable** from public ArcGIS REST | `pipelines` | TPMS/T-4/P-5 and system/subsystem identifiers, operator, commodity, diameter, status/system/interstate/common-carrier codes, county code, segment miles, and modification time | Existing gas-pipeline capacity and operator context near a proposed plant or data center | Geometry is intentionally not collected; approximately 492k segments make full backfill substantial; codes need enrichment |
| **Municipal permits** (`municipal.socrata`) | **Live-capable**; Austin configured | `permits_commercial` | Permit ID/type/class/work class/status, description and project label, applied/issued/expiry dates, total/building/electrical valuation, coordinates/address/ZIP, contractor/trade, applicant organization, source link, raw source row, and deterministic energy tags | Ground-level construction and behind-the-meter equipment signal, including contractor identity and declared value | Currently only one Austin commercial-permit dataset; relevant energy rows are sparse without tagging and filtering |
| **County and city agendas** (`counties.legistar`) | **Live-capable**; Harris County, Dallas, and San Antonio configured | `agenda_event`, `agenda_item` | Meeting body/date/time/location/status, agenda/minutes/meeting URLs and timestamps; item title/notes, matter IDs/file/type/status, action/pass/consent fields, and deterministic energy terms | Public deliberation over incentives, land, infrastructure, and agreements before construction | Harris County has a short rolling window; Dallas data is noisy; San Antonio’s observed feed is historical; agenda PDFs are not yet fully extracted |
| **OEM press releases** (`oempress`) | **Live-capable**; GE Vernova and Siemens Energy implemented | `press_release` | Publisher, canonical URL, title, publication/update dates, dateline location, summary, full article body, and derived order/project keyword signals | Equipment order, EPC/vendor award, FID, construction-start, and named-project evidence | One article can mention multiple projects but the current extraction contract is one signal per record; additional OEM/EPC publishers are not implemented |

### Conference and people sources

| Source / adapter | Acquisition status | Datasets | Data we can extract | Highest-value signal | Important limits |
|---|---|---|---|---|---|
| **Gastech-family agenda API** (`conferences.gastech`) | **Live-capable**; public agenda API | `event`, `session`, `speaker` | Event name/edition and bounds; session ID/title/abstract/time/room/type/tracks; speaker ID/name/title/company/country/bio/avatar/LinkedIn; session appearances and moderator status | Complete agenda plus nested speakers can directly support ICP and topic scoring | Published times can be zone-less local wall clock; some event slugs have partial agenda coverage |
| **Clarion event sites** (`conferences.clarion`) | **Live-capable** for verified sites; sitemap/page crawl | `event`, `session`, `speaker` | POWERGEN/DISTRIBUTECH/DTECH/Infocast event, session, and speaker page data; JSON-LD identity, biographies, schedule fields, tracks, and source URLs | Public speaker pages expose name, role, employer, and topical context | POWERGEN and DISTRIBUTECH are live-verified; DTECH and Infocast rely on a shared CMS assumption; session-to-speaker joins can be incomplete |
| **Data Center World Power schedule** (`conferences.dcw`) | **Policy-blocked** with no override | None emitted | Adapter records an explicit refusal; it does not request or store content | None under current policy | The site names AI crawlers individually in robots policy, so routing around it is intentionally prohibited |

## Fields available after normalization

Every source record first carries a common evidence envelope:

`record_id`, `source`, `dataset`, `source_url`, `artifact_key`, `fetched_at`, `observed_at`, `content_hash`, `schema_version`, and the source-specific `payload`.

That envelope makes raw artifacts replayable, gives every claim a source URL and observation time, and allows content changes to be detected without silently overwriting evidence.

### Canonical project signal

The proof-of-concept extraction schema can represent:

- **Relevance:** keep/reject decision and reason.
- **Project identity:** canonical name, aliases/SPVs, developer, counterparty and role, amendment number, project phase, and named participants such as vendor or EPC.
- **Join identifiers:** CIK, ticker, parcel ID, INR, plant/generator IDs, docket/control/item IDs, RN/CN, FERC CID, RRC P-5/T-4, and source-specific record keys.
- **Location:** country, state, county, city, street address, ZIP, latitude/longitude, coordinate datum, and POI/substation.
- **Asset:** technology, capacity MW, storage flag, behind-the-meter flag, data-center linkage, declared value, gas-pipeline diameter/length, and capacity forecast.
- **Stage:** normalized stage, confidence, evidence, directly attested milestones, and attestation granularity.
- **Dates:** observed date, milestone date, projected COD, and year-only commercial-operation evidence.
- **Public-process signal:** deliberation body, meeting/action/status, and linked agenda documents.
- **Quality and provenance:** knowledge basis, data-quality flags, source keys, source/document URLs, and an exact supporting quote.

The currently implemented Lambda evaluator is a smaller subset. It emits project name/aliases, developer/counterparty, amendment/phase, state/county/city/coordinates/POI, technology/capacity/storage/BTM/data-center flags, stage/confidence/evidence, observed/COD/milestone dates, quality flags, provenance, model, prompt version, and raw S3 key. It does **not** yet implement the full v3 identifiers, participant graph, deliberation, forecast, or multi-signal fields.

### Canonical person signal

Conference speaker records can be normalized into:

- Full name, title, company, seniority, and functional role.
- ICP band (`strong`, `possible`, `weak`, or `disqualified`) with reasons and disqualifiers.
- Company type, classification basis, and confidence.
- Event and session identity, event slug, session title/time, speaker or moderator role.
- Topic tags such as data-center power, behind-the-meter, gas-to-power, interconnection, grid reliability, storage, project delivery, finance, nuclear, transmission, and policy.
- Source URL and exact supporting quote.

The crawler deliberately does **not** emit email, phone, address, or similar contact fields. Those fields were null in all measured publisher rows and are omitted to avoid implying the source provides contactability.

### Canonical session signal

Session records can be normalized into event series and edition, session identity/title/time/room/speaker count, topic tags, and a `hot`/`warm`/`cold` ranking with an evidence basis and rationale. A feedback block compares model judgment with the cheap deterministic keyword pass so the rules can improve over time.

## What is already present in the local corpus

The checked-in crawler corpus contains the following parsed records:

> Counts are the sum of each batch part's `record-count` metadata. The object store uses one compressed JSONL part for many envelopes, so counting files measures storage parts, not records.

| Source group | Records | Dataset breakdown |
|---|---:|---|
| ERCOT MORA | 38,913 | 594 outlook, 893 capacity, 36,425 resource, 1,001 PRRM records |
| Municipal permits | 19,000 | 19,000 Austin commercial permits |
| Texas Comptroller | 7,993 | 4,381 Ch. 380 agreements, 1,233 reinvestment zones, 1,381 abatements, 960 post-abatement valuations, 38 JETI agreements |
| RRC | 6,246 | 246 drilling permits, 6,000 pipeline segments |
| PUCT | 5,714 | 496 daily filings, 2,837 docket filings, 2,381 parsed interconnection agreements |
| TCEQ Permit Search | 2,232 | 2,232 permit rows |
| Conference publishers | 2,186 | 9 events, 708 sessions, 1,469 speakers |
| EIA-860M | 539 | 539 planned-generator records |
| ERCOT GIS | 342 | 111 large-gen, 24 small-gen, 17 inactive, 20 cancellations, 24 commissioning, 146 changes |
| County/city agendas | 305 | 39 meetings, 266 agenda items |
| SEC EDGAR | 282 | 282 full-text-search hits |
| OEM press | 65 | 65 press releases |
| **Total** | **83,817** | **30 captured datasets in 696 compressed batch parts** |

There are no current real FERC records, no TCEQ NSR records, and no Data Center World Power records in this corpus for the access reasons described above.

## What the evaluated samples demonstrate

The checked-in normalized evaluation corpus is small and deliberately mixed, but it demonstrates the following:

| Input | Evaluated | Retained | Demonstrated normalized output |
|---|---:|---:|---|
| ERCOT GIS project rows and changes | 12 | 12 | Project/developer, county, POI, MW, technology, stage, COD and milestone changes |
| PUCT docket and parsed IA records | 18 | 17 | Project/SPV, developer, TDU, amendment, IA stage, filing and milestone date |
| EIA-860M | 6 | 6 | Plant/entity, coordinates, county, MW, technology, construction maturity, planned COD |
| ERCOT MORA resources | 8 | 8 | Resource name, county, fuel, capacity/rating and operational context |
| TCEQ Permit Search | 8 | 1 | Strong location and entity data, but low power-project precision |
| Texas Comptroller | 14 | 2 | Project/beneficiary/government identity and early public-incentive signal |
| RRC | 16 | 1 | Gas infrastructure candidate with operator, dimensions/location evidence |
| County agendas | 11 | 0 | Parser works; the sampled agenda window contained no retained project candidates |
| Municipal permits | 20 | 2 | Energy tagging improved precision from 0/10 on the untagged slice to 2/10 on the tagged slice |
| SEC EDGAR | 10 | 7 | Corporate/project names, CIK/ticker, agreement evidence and filing date; stages mostly unknown without document text |
| OEM press | 8 | 1 | Named project, parties, technology, MW, FID/construction evidence and date |
| Conference speakers and sessions | 70 | 70 normalized | 62 people classified for ICP and 8 sessions ranked by topic heat |

These are evaluation fixtures, not statistically representative precision/recall measurements. In particular, several pairs are alternate tagged/untagged versions of the same sample family.

## Cross-source products we can derive

Once the observations are resolved into canonical entities, the available fields support:

1. **A project lifecycle timeline** — economic-development discussion → permit → queue entry → study milestones → IA → financing/order → construction → COD/availability.
2. **Stage-change and slippage alerts** — monthly ERCOT diffs, EIA status changes, amended PUCT filings, permit-status changes, and new press or SEC evidence.
3. **A map and regional rollup** — source coordinates where published, county/city, county-centroid fallback, POI/substation, and Texas resource zone.
4. **A corporate relationship graph** — project LLC/developer, PUCT counterparty, FERC ownership, SEC CIK/ticker, RRC operator IDs, contractor/vendor/EPC, and local-government counterparties.
5. **Capacity and technology views** — MW, generation/storage technology, pipeline dimensions, resource adequacy, and planned/available capacity.
6. **Evidence-backed project ranking** — source count, recency, stage confidence, early-signal strength, data-center/BTM relevance, and exact quotes/document links.
7. **Conference origination ranking** — ICP-fit people, hot sessions, upcoming event timing, and a company-to-live-project join.

## Binding gaps and caveats

### Operational gaps

- `lambda/cmd/ingest` still writes a hard-coded sample project. It does not invoke the real PUCT pipeline or the broader crawler.
- `lambda/internal/fetchpipeline` implements a tested PUCT daily fetch → raw S3 → AI evaluation → DynamoDB signal path, but it is not yet connected to the scheduled handler.
- GraphQL exposes only a simple project list/detail shape: ID, name, company, stage, confidence, sources, and update time. It cannot serve raw evidence, signal history, people, conferences, ownership, or source events.
- No production entity-resolution/materialization process currently merges many observations into one project or company.
- The broader crawler lives under ignored `tmp/`, so it is prototype code and data unless deliberately promoted into tracked production packages.

### Data gaps

- **Large-load/data-center visibility:** ERCOT does not publish a per-project large-load queue comparable to the generator queue. Data-center linkage is usually a cross-source inference and must retain a confidence/basis label.
- **Contacts and outreach:** conference sources provide identity and affiliation, not email or phone. Outreach data, sequence state, opens, replies, meetings, and opt-outs require a separate compliant system.
- **FERC reality check:** the parser and ownership graph are implemented, but an API key and a real capture are still needed before field assumptions can be treated as production-verified.
- **TCEQ precision:** the compliant Permit Search source is broad; the high-precision NSR unit-filter source is blocked by policy.
- **Geospatial consistency:** some sources have no coordinates, RRC coordinates are NAD27, and the RRC pipeline feed omits geometry.
- **Document depth:** many source rows link to richer PDFs or filings that are not yet downloaded and parsed. Metadata-only extraction can identify an opportunity but often cannot establish its full scope.
- **Publisher coverage:** conference sites vary in robots policy, CMS structure, time-zone quality, and speaker/session linkage.
- **One-to-many text:** a press release or filing can describe multiple projects. The current one-record-to-one-signal extraction shape can drop secondary projects unless upgraded.

## Recommended implementation order

1. **Connect the existing PUCT vertical slice to scheduled ingest** and expose signal/provenance fields through GraphQL. This proves the real production loop with the smallest change.
2. **Promote four high-value POC sources:** ERCOT GIS local-drop plus diffs, EIA-860M, ERCOT MORA, and TCEQ Permit Search. This yields the strongest project identity/stage/location coverage.
3. **Implement canonical entity resolution and materialization** using hard identifiers first, normalized names second, and geospatial/capacity/date similarity only as supporting evidence.
4. **Promote conference event/session/speaker ingestion** and materialize company joins. Keep contact enrichment out of scope until a compliant source and retention policy are defined.
5. **Enable FERC with a key and real verification**, then add SEC document fetches and selected linked PDFs to deepen ownership and milestone evidence.
6. **Add monitoring and source-health metrics** for freshness, record counts, parser warnings, schema drift, blocked sources, and last successful observation.

## Evidence and reproducibility

This report was compiled from:

- Runtime source registry: `go run ./cmd/crawlctl --json sources` in `tmp/energy-hackathon/crawler`.
- Implemented source payloads under `tmp/energy-hackathon/crawler/internal/sources`.
- Current parsed corpus under `tmp/energy-hackathon/crawler/content/records`.
- Canonical extraction contract in `tmp/energy-hackathon/extract/canonical-schema.md`.
- Evaluated sample metrics in `tmp/energy-hackathon/extract/validation.json` and `coverage.json`.
- Production application code in `lambda/cmd/ingest`, `lambda/internal/fetchpipeline`, `lambda/internal/gql`, and `lambda/internal/store`.

Useful companion documents are [`tmp-data-fetchers-inventory.html`](./tmp-data-fetchers-inventory.html), [`data-readiness-gap.html`](./data-readiness-gap.html), and [`fetch-pipeline.html`](./fetch-pipeline.html).
