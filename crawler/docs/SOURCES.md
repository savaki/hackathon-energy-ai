# Source Specifications

> ## ⚠ ROBOTS COMPLIANCE MATRIX — READ BEFORE IMPLEMENTING ANY SOURCE
>
> Verified by direct `curl` of each host's `robots.txt` on **6 August 2026**.
> This was **missing from the original spec** and materially changes which
> sources are crawlable under this repo's binding rule that robots is enforced,
> not advisory (see ARCHITECTURE.md).
>
> | Host | `robots.txt` | Verdict |
> |---|---|---|
> | `www.ercot.com` | **`Disallow: /misapp`** and **`Disallow: /misdownload`** | ❌ **Both GIS endpoints blocked** — the discovery JSON *and* the file download |
> | `www2.tceq.texas.gov` | **`User-agent: *` / `Disallow: /`** | ❌ **Blanket block** — the entire NSR query host |
> | `www15.tceq.texas.gov` | **`User-agent: *` / `Disallow: /`** | ❌ **Blanket block** — the entire Central Registry host |
> | `permit-search.tceq.texas.gov` | none served | ✅ Allowed |
> | `interchange.puc.texas.gov` | none served | ✅ Allowed |
> | `data.ferc.gov` | `Disallow:` (empty = allow all) | ✅ Allowed |
> | `www.eia.gov` | `Allow: /`, narrow disallows not covering `/electricity/data/` | ✅ Allowed |
> | `comptroller.texas.gov` | `Disallow: /*/` with an allow-list including `/economy/` and `/data/` | ✅ Allowed for the economic-development data |
> | `conferenceapiagenda.s.cmshelp.dk` | **404 — none served** | ✅ Allowed (RFC 9309 §2.3.1.3: unavailable = unrestricted) |
> | `www.powergen.com` | `Allow: /` | ✅ Allowed |
> | `www.distributech.com` | `Disallow: /themes/`, `/sites/` only | ✅ Allowed for speakers and agenda |
> | `dtech-events.com` | `Disallow: /themes/`, `/sites/` only | ✅ Allowed (**apex only** — `www.` 301s here) |
> | `www.infocastinc.com` | `Disallow: /themes/`, `/sites/` only | ✅ Allowed |
> | `tcagenda2023.s.cmshelp.dk` | **`User-agent: *` / `Disallow: /`** | ❌ **Blanket block** — the separate Gastech speakers endpoint |
> | `schedule.dcwpower.com` | **`ClaudeBot`, `GPTBot`, `CCBot`, `Amazonbot`, `Bytespider`, `Google-Extended`, `Applebot-Extended`, `meta-externalagent`, `CloudflareBrowserRenderingCrawler` → `Disallow: /`** | ❌ **Named individually.** No override exists or will |
>
> **Consequence.** The three highest-value Texas sources — the ERCOT GIS spine,
> the TCEQ NSR power-project feed, and the TCEQ Central Registry owner graph —
> are all robots-disallowed for automated access. Their crawlers are implemented
> in full but **disabled by default**, reporting `RobotsRestricted() == true`,
> with an override that is a single greppable call site and a hard error rather
> than a silent zero-record result if attempted without opt-in.
>
> **The practical route for ERCOT is a local drop directory.** The GIS report is
> *monthly*. A person downloading one spreadsheet a month in a browser is
> ordinary permitted use; the pipeline then ingests from `./drop/ercot/`. Only
> the fetch leg changes — discovery, parsing, the diff engine and record
> emission are identical. This is the default path.
>
> **Note the gap this exposes.** ERCOT's sanctioned automated-access route is its
> registered Public API — but that API carries **no** GIS, queue, CDR or MORA
> endpoints. So the sanctioned path does not serve the data, and the path that
> serves the data is disallowed. Closing that is a business action (a bulk-data
> request or written authorisation), not an engineering one.

> ## ⚠ MATRIX ADDENDUM — verified 8 August 2026
>
> Re-probed for the Track 1 gap-closing sources. Two changes and eight new hosts:
>
> **`www.ercot.com` robots.txt has GROWN since 6 Aug.** It now also disallows
> `/content/gridinfo`, `/content/news`, `/content/meetings`, `/meetings`,
> `/mp/export?`, `/widgets` and more. `/misapp` and `/misdownload` remain
> blocked (GIS verdict unchanged). Crucially, **`/gridinfo/*` (non-`/content`)
> and `/files/docs/*` remain allowed** — which is exactly where the MORA
> listing page (`/gridinfo/resource`) and its monthly `.xlsx`/`.pdf` files
> live. **MORA therefore has a fully compliant automated path even though GIS
> does not** — see `ercot.mora`.
>
> | Host | `robots.txt` | Verdict |
> |---|---|---|
> | `www.rrc.texas.gov` | 200, **empty body** | ✅ Allowed (incl. the data-sets index page) |
> | `webapps.rrc.texas.gov` | **`User-agent: *` / `Disallow: /`** | ❌ Blanket block — the interactive drilling-permit query UI. Never fetch |
> | `mft.rrc.texas.gov` | HTML error page, no robots served | ✅ Allowed (RFC 9309: unavailable = unrestricted) — the bulk-download host |
> | `gis.rrc.texas.gov` | 302 → `/gisviewer/robots.txt` → 404 | ✅ Allowed — ArcGIS REST services |
> | `webapi.legistar.com` | **404 — none served** | ✅ Allowed; also a vendor-documented public API (Granicus Legistar Web API) |
> | `data.austintexas.gov` | Disallows only `/browse`, `/catalog`, `/facet` UI facets; `Crawl-delay: 1` | ✅ Allowed for `/resource/*` API paths |
> | `efts.sec.gov` | **403 — none served** | ✅ Allowed; SEC's published fair-access policy governs instead (≤10 req/s, declared UA) |
> | `www.sec.gov` | Drupal-standard; `/Archives` not disallowed | ✅ Allowed for filing documents |
> | `www.gevernova.com` | Drupal-standard; press paths not disallowed; `/rss.xml` serves 200 | ✅ Allowed |
> | `www.siemens-energy.com` | Disallows only `/xy/` | ✅ Allowed |
>
> **RIOO — investigated and deliberately not crawled.** RIOO lives on
> `sa.ercot.com` (`/rioo-rs/`, ERCOT's secure-access host), which serves no
> robots.txt and sits behind Imperva/Incapsula anti-bot. It is an
> *authenticated* portal: ERCOT publishes sign-up guides for Interconnecting
> Entity / Resource Entity / TSP user accounts, i.e. access requires
> registering with ERCOT under its user terms — the same class of business
> action as the GIS bulk-data gap above. Its public projection is the monthly
> GIS workbook `ercot.gis` already ingests (ERCOT's own
> `RIOO_IS_Export_data_help_post.xlsx` documents the export columns). The only
> data an authenticated integration would add is intra-month queue-status
> freshness; the monthly GIS diff engine already captures every durable change.
> Verdict: **nothing public is being left on the table.**


Every endpoint, parameter and column below was **verified against live systems on
5 August 2026**. Implementers should not re-derive these — but should re-verify
before trusting anything in production, since government schemas drift.

Priority ordering reflects value-per-unit-effort for an origination product:
find real energy projects early, and identify who is behind them.

---

## 1. ERCOT GIS — `ercot.gis`

The spine. Every planned generation project in the Texas interconnection queue.

### Discovery

Archive listing, JSON, **anonymous, no key**:

```
GET https://www.ercot.com/misapp/servlets/IceDocListJsonWS?reportTypeId=15933
```

Returns fields: `DocID`, `ConstructedName`, `FriendlyName`, `PublishDate`,
`Extension`, `ContentSize`, `ReportTypeID`, `SecurityStatus`.

**98 monthly editions back to 2018/2019 are available.** Discovery must enumerate
all of them, not just the newest — month-over-month diffing is the entire
liveness story (see DIFFING below).

### Fetch

```
GET https://www.ercot.com/misdownload/servlets/mirDownload?mimic_duns=000000000&doclookupId={DocID}
```

Returns `.xlsx`. Anonymous, plain GET.

### Parse — sheet `Project Details - Large Gen` (~1,797 rows, 31 cols)

**Header is on row 31** (stacked header spans rows 30–35); **data starts row 36**.
Do NOT hardcode — scan for the literal marker cell `INR`.

Verbatim columns:

```
INR, Project Name, GIM Study Phase, Interconnecting Entity, POI Location,
County, CDR Reporting Zone, Projected COD, Fuel, Technology, Capacity (MW),
Change indicators: Proj Name, MW Size, COD, SFS/NtP, FIS Request, Status Change INA-to-PLN,
Approval Date for Submission of Proof of Site Control,
Screening Study Started, Screening Study Complete, FIS Requested, FIS Approved,
Economic Study Required, IA Signed,
Financial Security and Notice to Proceed Provided,
Air Permit, GHG Permit, Water Availability,
Meets Planning Guide Section 6.9(1)…, Meets All Planning Guide Section 6.9…,
Meets Planning Guide QSA (Section 5.9) Prerequisites,
Construction Start, Construction End,
Approved for Energization, Approved for Synchronization, Comment
```

Other sheets:
- `Project Details - Small Gen` — header **row 15**, 17 cols, adds `Model Ready Date`
- `Inactive Projects` / `Cancellation Update` — header **row 8**: `INR, Size Category, Project Name, Fuel, County, Inactive Date|Cancel Date, MW **`
- `Commissioning Update` — header **row 8**: `Commissioning Category, INR, Size Category, Project Name, Fuel, County, Approval Date *, MW **`

### Quirks — all verified, all will bite

- **`1-1-1900` is a null-date sentinel.** Legacy GINR migrations. Must parse to
  zero time or every date calculation is poisoned.
- **Blank `Air Permit` ≠ not required.** Blank means required-but-not-obtained;
  `"Not Required"` is a distinct explicit value. This distinction is real stage
  signal — preserve it as a tri-state, do not collapse to bool.
- **Capacity may be zero or negative** (net change for repowering). For projects
  with self-serve load, capacity is "max net MW available to the grid" — so a
  co-located data center appears as a *reduced MW number*, not a load record.
- **Project splits break lineage.** One physical project may be split into
  several `INR`s, and children do NOT inherit milestone dates. Expect rows with
  suspiciously blank histories that are not actually new.
- **`Fuel=OTH` + `Technology=BA` is a battery** — 881 of 1,797 rows are `OTH`,
  so filtering on fuel alone is misleading. Gas is only 130 rows
  (CC 42, GT 53, IC 32, ST 4).
- `GIM Study Phase` has only **6 distinct values** — a clean categorical for
  stage inference.
- **No coordinates at all.** `POI Location` + `County` is the only geographic
  handle. Strings are messy and need real parsing:
  `"59903 Bearkat 345kV"`, `"tap 345kV 3109 Stryker - 3123 Trinidad"`,
  `"#60404 Solstice Substation 345 kV"`, `"To the 138 kV Valley View Substation"`.
  Some contain embedded newlines. Numeric prefixes are ERCOT bus numbers.

### DIFFING — the highest-value feature

Fetch all archived editions, parse each, and **diff consecutive months keyed on
`INR`**. Every changed cell becomes a timestamped event: status advancing, COD
slipping, capacity revised, project appearing or vanishing. Emit these as
`ercot.gis.change` records with `ObservedAt` = the edition's `PublishDate`.

This converts a monthly file into a real event stream and produces a populated
history from the first run. Repeated COD slippage is itself signal.

---

## 2. Texas Comptroller economic development — `txcomptroller`

**Statewide, daily, free, no API key, no scraping.** The earliest structured
signal that exists. Four tables.

| Table | Fields |
|---|---|
| `ch380` | `agmt_nr`, `entity_nm`, `cnty1_nm`…`cnty6_nm`, `govt_type`, `eff_dt`, `agmt_scope`, `agmt_smry`, `totl_agmt_am`, `lst_upd_ts` |
| `ch312-abatement-zone` | `Reinvestment Zone Name`, `Zone Acreage`, `Zone Created/Effective Date`, `Zone Status`, `CAD Name` |
| `jeti` | `id`, `school_district`, `applicant`, `files[].name`, `files[].file_nm`, `files[].posted_date` |
| `ch312-abatement` | 63 cols incl. `Property Owner Name`, `NAICS Code`, `Base Value`, `Business Activity` |

### Notes

- **Reinvestment zone creation precedes the abatement agreement by months** —
  it is the earliest signal in the whole system. Prioritise that table.
- **`ch312-abatement` is NOT an early signal**: median 3.7–4.6 year filing lag,
  `NAICS Code` blank in 94% of rows. Ingest for history only.
- **JETI statutorily excludes data centers** (it covers dispatchable generation,
  advanced manufacturing, critical infrastructure). A JETI filing is therefore
  strong evidence a project IS a gas plant and IS NOT a data center. Chapter
  312/380 data centers do use. Cross-referencing classifies project type from
  filing venue alone — expose this as a derived field.
- ~~**API caps around 2,000 rows with no offset** — use the CSV mirrors for full
  pulls.~~ **CORRECTED 6 Aug 2026:** the cap does not exist. `length=5000`
  returned all 4,326 rows and `start=4320` paged correctly. The guidance is
  **inverted** — the API is fine and **JETI's CSV mirror is the broken one**
  (`AccessDenied`). Prefer the API; fall back to CSV.
- Track `lst_upd_ts` and max `agmt_nr` for incremental. `createdAt` /
  `updatedAt` are database-reload artifacts, NOT real change times — do not
  checkpoint on them. **Confirmed:** a row with `lst_upd_ts` of 2022-01-04
  carries the same `updatedAt` as every other row in the table.

Verified live example that proves the thesis: **"Kent County DC RZ 2026
Reinvestment Zone", 974 acres, created 2026-06-08** — a county of ~700 people,
no news coverage found. Use it as an integration-test fixture.

---

## 3. TCEQ air permits — `tceq.nsr` and `tceq.permitsearch`

Two interfaces, and **you need both**: NSR selects power projects, the API
geocodes them.

### 3a. NSR query — the selection feed

POST, ColdFusion, free, no login:

```
POST https://www2.tceq.texas.gov/airperm/index.cfm
  fuseaction=airpermits.validate_search_criteria
  RequestTimeout=3000
  unit_id=8340                 <-- THE critical filter
  proj_status_txt=PENDING
  date_option=rcv_dt
  date_range_from=MM/DD/YYYY
  date_range_to=MM/DD/YYYY
  sort_dir=desc  order_by=rcv_dt  program=NSR  out_form=text
  loc_cnty_name=  addn_num_txt=  addn_id_typ_txt=  cn_issue_to_txt=  proj_typ_txt=
```

**CRITICAL QUIRK:** you must **OMIT** the empty numeric params
(`proj_id`, `tnrcc_region_cd`, `account`, `cn_ref_num_txt`, `rn_ref_num_txt`).
Sending them empty yields `Invalid data '' for CFSQLTYPE CF_SQL_NUMERIC`.

**`unit_id` is the whole game:**
- `8340` = ELECTRIC GENERATING FACILITIES (423 records Jan 2025–Aug 2026)
- `15627` = NATURAL GAS ELECTRIC GENERATING UNITS
- `7644` = ENGINES AND TURBINES

Without it you are sifting 2,230+ applications dominated by concrete batch
plants and crematories.

Output is **pipe-delimited ASCII** (`out_form=text`). Columns:

```
Program Area, Permit Number, Permit Type, Permit Status, Project Number,
Customer Name, Legal Name, CN Number, Project type, TCEQ Received Date,
Project Complete Date, Renewal Date, Project Status, Project Name,
Regulated Entity, Physical Location, Region Name, County Name,
Near City Name, Rules
```

Vocabularies: `Permit Type` ∈ `STDPMT, CONSTRUCT, PBR, PSD, NONATTAIN, GHG PSD,
FLEXIBLE G/H, PAL` (21 values). `Project type` ∈ `INITIAL, AMEND, RENEWAL,
REVISION, CHANGE OF OWNERSHIP` (26 values).

**Absent:** no lat/long, **no capacity/MW**, no emissions tonnage, no contact.

Note both permit paths: most rows are `STDPMT` (standard permit registrations —
modular units, exactly what microgrids and data-center gensets use); a large
combined-cycle plant appears instead as `PSD`/`NONATTAIN`/`CONSTRUCT` with a much
longer review. The stage model needs both.

### 3b. Permit Search API — the geocoder

Undocumented but fully public JSON. Two-step:

```
GET https://permit-search.tceq.texas.gov/psp-webservices/v1/token?appName=psp-frontend
POST https://permit-search.tceq.texas.gov/psp-webservices/v1/search/permitsWithPages
  Authorization: Bearer {token}      <-- "Bearer " prefix MANDATORY
  AppName: psp-frontend              <-- header MANDATORY (403/400 otherwise)
  {"keyword":"","normalizedAddress":"","radius":null,"latitude":null,"longitude":null,
   "permitStatus":["NEW APPLICATION"],
   "mediaPrograms":[{"mediaCd":"AIR","programDesc":["Air New Source"]}],
   "pageable":{"paged":true,"pageNumber":0,"pageSize":50}}
```

Statewide mode = `radius`/`latitude`/`longitude` all `null`. Verified: **2,230
pending Air New Source applications statewide, each with coordinates.**

47 fields; the ones that matter: `aiLatDecCoord`, `aiLongDecCoord`,
`reRegNumber` (RN — the join key), `aiIssueToName`, `aiNaicsCd`, `aiNaicsDesc`,
`pspStatusCd`, `aiIdNumber`, `opCnNumber`, `opCnName`, `opCnRole`, `aiCnty`.

`pspStatusCd` ∈ `NEW APPLICATION`, `ISSUED PERMIT`, `RENEWAL/AMENDMENT`.

**Caveats:** token is short-lived, fetch one per run. `aiIssueToBeginDt` is an
*affiliation* begin date, NOT the application received date — do not conflate
with `TCEQ Received Date`. The API has **no permit-type/unit-rule filter**, so it
cannot replace `unit_id=8340` targeting. Undocumented and unversioned — cache
aggressively, keep the ASCII query as fallback.

**Join:** NSR `CN Number` / RN ↔ API `reRegNumber`.

---

## 4. PUCT Interchange — `puct`

The only Texas agency with a native change feed.

### Daily filings — plain GET, this is the daily trigger

```
GET https://interchange.puc.texas.gov/search/dailyfilings/?DateFiledFrom=MM%2FDD%2FYYYY&DateFiledTo=MM%2FDD%2FYYYY&UtilityType=E
```

HTML table. Columns: `Control Number`, `Item Number`, `Item Type`, `Date Filed`,
`Utility Type`, `Filing Party`, `Filing Description`.

**Endpoint trap:** the UI path is NOT the results path. Use
`/search/dailyfilings/` (not `/search/daily/`) and `/search/search/` (not
`/search/filings/`). Send the COMPLETE parameter set including empty values or
you get a 302.

Document PDF URL pattern: `/Documents/{ControlNumber}_{ItemNumber}_{DocumentId}.PDF`

### Docket 35077 — the strongest single generation signal

`INFORMATIONAL FILING OF ERCOT INTERCONNECTION AGREEMENTS PURSUANT TO SUBST. R.
§25.195(e)` — **2,544 filings**. Every TDU files each Standard Generation
Interconnection Agreement here, naming the generator entity. Parse
`Filing Description` for the pattern
`"...between {TDU} and {GENERATOR LLC}"`.

Also: **58482** Large Load Demand Management Service (data-center policy docket),
**55999** ERCOT reports.

**Do NOT build a generation-CCN detector.** Competitive ERCOT generation requires
no Certificate of Convenience and Necessity at all — CCN filings are transmission
and service-territory matters only.

---

## 5. FERC — `ferc.form556`, `ferc.mbr`, `ferc.elibrary`

Corporate ownership. Free bulk CSV/XLSX download, **no login, no key**.
`www.ferc.gov` is Cloudflare-blocked to automation, but `data.ferc.gov`,
`api.data.ferc.gov` and `elibrary.ferc.gov` are open.

Resolve dataset slugs via `/data-assets/` — **FERC warns IDs may change, do not
hardcode**. Column list is recoverable from `__NEXT_DATA__`
(`props.pageProps.format[]` = `{column_name, data_type}`).

### Form 556 (QFs) — ownership WITH percentages

| Dataset | Rows | Columns |
|---|---|---|
| Direct Ownership (36) | 48,325 | `Form556_ID, Submission_ID, Docket_Number, Facility_Name, Sequence, Direct_Owner_Name, Utility, Percent_Equity` |
| Upstream Ownership (37) | **221,341** | `Form556_ID, Submission_ID, Docket_Number, Facility_Name, Sequence, Upstream_Owner_Name, Upstream_Percent_Equity` |
| Form 556 main (35) | 46,751 | 132 cols; key: `Applicant_Name, Docket_Number, Facility_Name, Latitude, Longitude, Facility_County, Interconnecting_Utility, Output_Purchaser, MaxNetPwr_Capacity, Owner_Change, Last_Known_Docket_Number, Contact_Name, Contact_Phone` |

All join on `Docket_Number`. `Upstream_Owner_Name` ordered by `Sequence` gives
the full multi-hop chain (~4.7 hops per filing).

**Coverage boundary — state it in the data:** Form 556 covers ONLY qualifying
facilities under PURPA. A merchant gas plant selling at market-based rates does
not file one. Line 5b only requires upstream owners that are BOTH ≥10% equity
AND an electric utility or holding company, so financial sponsors are
under-reported and `Percent_Equity` is often null for them.

### MBR (non-QF merchant) — ownership edges, NO percentages

| Dataset | Columns |
|---|---|
| Entities-to-Entities (14) | `Reporting_Entity_CID, Reporting_Entity_Name, Reportable_Entity_ID, Reportable_Entity_Name, Reportable_Entity_ID_Type_CD, Relationship_Start_Date, Relationship_End_Date, Utility_ID, Utility_Name` |
| Entities-to-Generation-Assets (16) | `EIA_Plant_Code, EIA_Generator_ID, EIA_Unit_Code, Entity_ID, Entity_Name, Relationship_Type, Amount` |
| CID Listing (26) | `Organization_Name, CID, Program, Address` |

**`EIA_Plant_Code` in dataset 16 is the cross-domain join** — corporate graph to
physical plant, and onward to EIA and HIFLD.

**MBR carries no ownership percentages** (verified against the Order 860
dictionary). Edges only. Weights must come from Form 556, EIA-860 Schedule 4,
or Texas PIR §C.

**Open question, unresolved:** whether intra-ERCOT-only sellers appear in MBR at
all. ERCOT's limited FERC jurisdiction makes this genuinely uncertain and it
determines Texas coverage. Flag records rather than assuming.

### eLibrary — new-docket front door

```
GET elibrary.ferc.gov ... GetATMSdocs   -> DocketFullNumber, DocketFilingDate, CommaDelimitedApplicantsList
                          AdvancedSearch -> acesssionNumber (sic — misspelled in the API),
                                            docketNumbers, classTypes, availCode,
                                            affiliations[afType, affiliation, lastName], transmittals[]
```

---

## 6. EIA — `eia.860m`

The reality filter and the coordinate source.

```
https://www.eia.gov/electricity/data/eia860m/xls/{month}_generator{YYYY}.xlsx
```

Free, no key. Sheet `Planned` — 2,297 rows, 23 cols, **header row 3**:

```
Entity ID, Entity Name, Plant ID, Plant Name, Google Map, Bing Map, Plant State,
County, Balancing Authority Code, Sector, Generator ID, Unit Code,
Nameplate Capacity (MW), Net Summer Capacity (MW), Net Winter Capacity (MW),
Technology, Energy Source Code, Prime Mover Code,
Planned Operation Month, Planned Operation Year, Status, Latitude, Longitude
```

Filter `Balancing Authority Code == "ERCO"` for Texas (539 planned generators).

**Status codes arrive as full text inside the cell**, e.g.
`(P) Planned for installation, but regulatory approvals not initiated`.
Ladder: `(P)` → `(L)` → `(T)` → `(U)` under construction ≤50% → `(V)` >50% →
`(TS)` complete not commercial → `(OP)` operating. Operating sheet adds
`(SB)`, `(OA)`, `(OS)`.

This is **more granular on construction progress than ERCOT**, which has no
percent-complete concept. Parse the code out of the prefix.

**Why it matters:** appearing in EIA-860M is a far stronger reality signal than
sitting in the ERCOT queue (~457 GW under study vs ~130 GW of signed IAs). Use
ERCOT for early detection and breadth; EIA-860M as the confirmation filter and
for the coordinates ERCOT lacks. Sub-1 MW facilities are excluded entirely.

---

---

# TRACK 1 ADDENDUM — gap-closing sources

Added **8 August 2026** to close the brief's unimplemented Track 1 categories
(MORA, Railroad Commission, county agendas, municipal permitting, earnings
calls, OEM/EPC press). Every endpoint below was verified live that day; robots
verdicts are in the matrix addendum at the top of this file.

## 11. ERCOT MORA — `ercot.mora`

The Monthly Outlook for Resource Adequacy, and the one ERCOT report with a
**fully robots-compliant network path**: discovery reads
`/gridinfo/resource` (allowed; `/content/gridinfo` is what robots blocks, a
different path) and fetches `/files/docs/YYYY/MM/DD/MORA_<Month><Year>.xlsx`
(allowed). Publish cadence is the first Friday, two months ahead of the outlook
month; the path date is the publish date. 22 editions listed back to Jan 2025.

Datasets per edition: `mora_outlook` (deterministic load/resource stack),
`mora_capacity` (installed vs expected MW by category), `mora_resources`
(~1,900 per-unit rows whose **INR joins to `ercot.gis`** — planned units carry
the same interconnection number), `mora_prrm` (percentile risk-model inputs).
Unparseable-by-construction: the hour-by-hour CAFOR table and the low-wind/BESS
risk profile exist only as embedded chart images; recorded in `mora_parse.go`.

## 12. Railroad Commission of Texas — `rrc.permits`, `rrc.pipelines`

The brief's "ground-level early signals" for gas-to-power. Two crawlers:

- `rrc.permits` — the W-1 **Drilling Permit Master and Trailer daily file**
  (with lat/longs) from the GoAnywhere MFT host `mft.rrc.texas.gov`, ~250
  permits/day incl. pending (status P) applications: county, district,
  operator, lease, dates, completion type (the gas flag), wellbore profile,
  NAD27 surface+bottomhole coordinates. Natural key: RRC status number. The
  download is a JSF/PrimeFaces postback dance (JSESSIONID + ViewState +
  row commandlink → 302 → bytes); mechanics documented in the package.
  The file is an ASCII tape image (OGA049M, 15 record types, COBOL implied
  decimals); the manual's column positions are off by +2 for record type 02 —
  verified byte-by-byte and encoded in `dafparse.go`.
- `rrc.pipelines` — no bulk T-4 file exists, so new gas pipeline construction
  comes from the TPMS ArcGIS layer
  `gis.rrc.texas.gov/server/rest/services/rrc_public/tpms/MapServer/0`
  (492k segments; T4PERMIT, operator, P-5, commodity NGG/NGT = gas, county,
  MODDATE keyset paging). Natural key: TPMS_ID.

The full label→UUID map of RRC's ~25 bulk datasets is preserved in
`catalog.go` (`KnownBulkDatasets`); P-5 organizations (ASCII) is the natural
next dataset. Dead ends in `KnownUnavailable`: `webapps.rrc.texas.gov` is
robots-blanket-blocked (never fetch); production/well-status/R-3 files are
EBCDIC tape images.

## 13. County commissioners' court agendas — `counties.legistar`

The earliest ground-level signal there is: data-center site deals, reinvestment
zones, Chapter 312/381 discussions, road-use and water agreements surface on
county agendas **before** the Comptroller filing exists. Reads the Granicus
Legistar Web API (`webapi.legistar.com`, no robots served, vendor-documented).

Catalog: `harriscountytx` (Commissioners Court, body 138), `cityofdallas`;
`sanantonio` is live but **stale — data ends 2021-09-30** (left Legistar;
noted in catalog). Six TX counties probed and not on the platform (recorded
with the exact 500 error). Datasets: `agenda_event` (client, EventId) and
`agenda_item` (client, EventId, EventItemId) with an 8-family energy tagger
emitting matched terms, not booleans. API traps handled: silent 1000-row
truncation (a real Harris meeting has 1,395 items), placeholder meetings dated
months ahead (checkpoint clamps to past dates), OData-3 date literals.

## 14. Municipal permits — `municipal.socrata`

Where a project physically breaks ground. Reads Socrata SODA APIs; catalog
entry one is Austin's Issued Construction Permits
(`data.austintexas.gov/resource/3syk-w9eu`, `/resource/*` robots-allowed,
Crawl-delay 1). 70 real columns — no `project_name` field exists; the column
labelled that way is `permit_location`. Emits `permits_commercial`
(residential is noise, per the tceq selection-feed doctrine) keyed
(host, dataset, permit_number), checkpointed on `applieddate`, with an
energy tagger (data_center, substation, generator, battery_storage,
switchgear, transformer, chiller_plant, ≥1 MW / ≥1000 kVA / ≥1000 A
thresholds). Dallas migrated to Accela (its Socrata dataset is historical),
San Antonio is CKAN, Fort Worth neither — all in `KnownUnavailable`.

## 15. SEC EDGAR full-text search — `sec.fts`

The compliant version of the brief's "earnings calls": transcript sites are
anti-bot walled (Seeking Alpha names our crawler class in robots; Motley Fool
restricts republication — both in `KnownUnavailable`), but what public
developers/utilities say about named projects lands in EDGAR — 8-K
press-release exhibits, 10-K/10-Q project discussions, searchable from 2001 on.

`efts.sec.gov/LATEST/search-index`: quoted-phrase `q`, `forms`, custom date
range; **fixed page size 100, `from+size ≤ 10000`** (over-cap totals report
relation `gte`; truncated windows are flagged loudly). No User-Agent → 403;
SEC's fair-access policy (≤10 req/s, declared UA) governs. Five default
queries (interconnection-agreement, power-purchase-agreement, combined-cycle,
behind-the-meter, data-center-campus) plus **ad-hoc per-project queries via
job params** — the entity-resolution entry point ("search EDGAR for this
LLC"). Dataset `fts_hits` keyed (query, accession:filename); document fetches
are opt-in, bounded, and hard-restricted to the robots-allowed
`/Archives/edgar/data/` prefix.

## 16. OEM/EPC press releases — `oempress`

The brief's "equipment and finance" signal: a turbine order names buyer, site
and MW at FID, years before COD. One crawler, per-publisher adapters:

- **GE Vernova** — RSS at `/news/subscribe/all/rss.xml` (the site-wide
  `/rss.xml` answers 200 but is the investor-events feed with zero press
  releases — cataloged as `wrong-content`). Articles carry JSON-LD
  NewsArticle; pubDate has an embedded newline, handled.
- **Siemens Energy** — press hub is client-rendered with no RSS; the only
  server-rendered enumeration is `global/en.sitemap.xml` (350 press URLs,
  no lastmod). JSON-LD + `aem-richtext` body, boilerplate excluded.

Dataset `press_release` keyed (publisher, canonical URL) with order-signal
tagging (order/award/contract/FID/gas_turbine/HRSG/transformer/data_center/
combined_cycle) and MW/GW capacity extraction. Mitsubishi Power, Bechtel and
Kiewit are probed, robots-open, and cataloged as deferred adapters with their
discovery mechanics written down.

---

# TRACK 2 — Conferences and speakers

Verified live on **6 August 2026** through `internal/fetch` (18 content
requests). Implemented in `internal/sources/conferences`; the full findings,
including the measured null rates, are in `NOTES-conferences.md`.

Three registry entries, because three publishers have three compliance
postures: `conferences.gastech`, `conferences.clarion`, `conferences.dcw`.

All three emit into the same three datasets, keyed
`records/conferences/{event|session|speaker}/`:

| Dataset | Natural key | ObservedAt |
|---|---|---|
| `event` | `publisher, slug` | latest session `updatedAt` (Gastech); zero for Clarion — no source timestamp exists |
| `session` | `publisher, event_slug, session_id` | `updatedAt` (Gastech); sitemap `<lastmod>` (Clarion) |
| `speaker` | `publisher, event_slug, speaker_id` | latest ObservedAt across the person's sessions |

## 7. Gastech family — `conferences.gastech`

The richest source in the repo per request: one unauthenticated GET returns an
entire conference programme *and* its speakers.

```
GET https://conferenceapiagenda.s.cmshelp.dk/AgendaList/GetAllAgendaDataAllGastech?eventName={slug}
```

**HTTP 200, `application/json`, a top-level JSON ARRAY** — not an object with a
data member. Decoding into a struct or a map fails outright.

Slugs verified to resolve, all served by the one endpoint:

| Slug | eventId | Sessions | Speaker rows |
|---|---|---|---|
| `gastech-2026` | 202 | 175 | 552 |
| `gastech-2025` | 123 | 171 | 681 |
| `egypes-2026` | 141 | 94 | 281 |
| `aixenergy-2026` | 248 | 34 | 91 |
| `adipec-2025` | 148 | **7** | 42 |

The event list is configuration (`GastechConfig.Events`), never hardcoded logic.
**ADIPEC resolves but serves a fragment** of a much larger event — treat its
coverage as partial.

### Quirks — all verified, all will bite

- **`startDateTime` uses `T`, `endDateTime` uses a space**, inside the same
  object: `2026-09-14T13:00:00` and `2026-09-14 13:30:00`. 100% consistent
  across all 481 sessions. Parse against both layouts anyway.
- **No timezone anywhere, and no venue in the payload.** These are local
  wall-clock strings with no way to resolve them to instants. Records carry
  `time_basis: "local-wall-clock"` to say so; Clarion's carry `"utc"`.
- **`user[].id` is per-APPEARANCE; `user[].apiId` is the person.** gastech-2026
  has 552 distinct `id` and **506 distinct `apiId`**. Keying on `id` silently
  turns 506 people into 552 one-session strangers.
- **`eventName` is null on every session object.** The slug is on the nested
  speaker rows.
- **`pS_ModifiedDate` and `pS_CreatedDate` are null on every session.**
  `updatedAt` is the real modification time.
- **`sessionCategories` is a comma-joined string and is lossy** — several live
  category labels contain a comma. Read the structured `session_categories`.
- `hideSession` arrives as the string `"True"`/`"False"`, not a boolean.
- **No event dates, venue, city or country.** Event dates are derived from the
  session range and flagged `dates_derived`.
- `tags`, `hosted`, `category`, `dayname`, `heading`, `subHeading`,
  `startStatus`, `publishedSessionIdReal` are null on every session;
  `assets`, `slots`, `slotsUser`, `agendaStartTimeLists` are empty arrays.

### Contact fields: null in 100% of 1,647 speaker rows

`email`, `phone`, `mobile`, `fax`, `poBox`, `postCode`, `city`, `state`,
`street` — **nine fields, zero non-null values across all five events.** They
are not emitted, and not even declared on the wire struct. Populated fields:
`name`/`firstName`/`lastName`/`company`/`jobTitle`/`country`/`avatar` 100%,
`biography` 76%, **`linkedinLink` 33%**.

### The separate speakers endpoint is blocked AND unnecessary

`tcagenda2023.s.cmshelp.dk` serves `User-agent: * / Disallow: /`. It does not
matter: **`linkedinLink` is present in the agenda payload above**, contradicting
the prior research that pointed at the second endpoint. No request was made to
that host.

## 8. Clarion Events sites — `conferences.clarion`

`powergen.com`, `distributech.com`, `dtech-events.com`, `infocastinc.com`.
schema.org JSON-LD, one block per page.

**Discovery is the sitemap**, not a crawl. `sitemap.xml` is a `<sitemapindex>`
(29 children on powergen, 39 on distributech); the children matching
`speaker`/`session`/`agenda` are fetched and enumerate the individual pages:

```
powergen.com/__media/sitemap_speakers.xml                    86 URLs
powergen.com/__media/sitemap_2026-conference-sessions.xml   156 URLs
```

The `<lastmod>` on each URL is the publisher's own timestamp and becomes the
record's `ObservedAt` — that is worth more than the URL list.

- **Host trap:** `powergen.com` 301s to `www.powergen.com`, and
  `www.dtech-events.com` 301s to the **apex** `dtech-events.com`. The fetch
  layer refuses cross-host redirects, so the configured URL must be the one that
  answers 200.
- Speaker pages: `@type: Person` with `name`, `jobTitle`, `worksFor.name`,
  `image`, `description` (HTML), and `sameAs` on roughly 38%. One captured
  `sameAs` contains a literal `%20` and does not resolve as published.
- **Session pages are `@type: EducationEvent`, not `Event`** — an exact match on
  `"Event"` finds nothing.
- **`performer` is `[]` on every session page observed.** Sessions do not list
  their speakers; the join must run from the speaker side.
- Neither page type publishes an abstract or a track.
- Speaker identity is the URL path, not the name.

Verified live: powergen and distributech. dtech-events and infocastinc are
configured on the strength of the shared CMS and their robots.txt-declared
sitemap, and carry no verification date.

## 9. Data Center World — `conferences.dcw` — IMPLEMENTED AND REFUSED

`schedule.dcwpower.com/robots.txt` names **nine** crawler tokens individually
with `Disallow: /` — `ClaudeBot`, `GPTBot`, `CCBot`, `Amazonbot`, `Bytespider`,
`Google-Extended`, `Applebot-Extended`, `meta-externalagent`,
`CloudflareBrowserRenderingCrawler` — and sets
`Content-Signal: search=yes,ai-train=no,use=reference`.

It offers a public full-schedule CSV export, no login, one request for the whole
programme. It is declined.

The crawler is registered so the refusal is visible in `crawlctl sources`, and
**every** job kind fails with `ErrDCWRobotsRestricted` before a request is
constructed. **Unlike `ercot.gis` and `tceq.nsr` there is no override at all**:
`all.Config.AllowRobotsDisallowed` rejects the name. Those two hosts serve
blanket `User-agent: *` rules that a bulk-data agreement could legitimately
lift; this one names our crawler class, and there is no version of overriding
that is not simply ignoring what the publisher said.

## 10. Known-unavailable — do not re-attempt

Recorded in code as `conferences.KnownUnavailable` so this survives.

| Source | Blocker | Detail |
|---|---|---|
| **CERAWeek** | Akamai | 403 to automated clients **including on `/robots.txt` itself** — the rules cannot even be read |
| **Reuters Events** | DataDome | challenges every request, including `/robots.txt` |
| **Gastech speakers endpoint** | robots | `tcagenda2023.s.cmshelp.dk` → `Disallow: /`, and unnecessary (see §7) |

---

## Compliance — binding, not advisory

- ~~**`schedule.dcwpower.com/robots.txt` explicitly disallows `ClaudeBot`…**~~
  ✅ **Implemented as `conferences.dcw` in Wave 2d** — registered, restricted,
  excluded from default runs, refuses every job kind before any request, and
  deliberately has **no override**. See §9.
- ~~**CERAWeek (Akamai 403) and Reuters Events (DataDome)**~~ ✅ recorded in
  code as `conferences.KnownUnavailable`. See §10.
- SEC EDGAR requires a descriptive User-Agent with contact email — 403 without.
- Conference speaker bios and LinkedIn URLs are **personal data**. Gastech is
  EU/Asia-facing; a GDPR legitimate-interest analysis applies. Store provenance
  (source URL + fetch time) on every person record. **Done:** every
  `conferences/speaker` row carries `SourceURL` and `FetchedAt`, enforced at
  construction by `records.Validate`; the balancing-test reasoning is in the
  `internal/sources/conferences` package documentation. Contact fields are not
  emitted at all — they were null in 100% of 1,647 rows.
- Every record must carry `SourceURL` and `FetchedAt`. A record that cannot name
  its own provenance is not shippable — the product claim is "here is the filing
  that justifies this".
