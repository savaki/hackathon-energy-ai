// Package rrc crawls the Railroad Commission of Texas — the state's oil and
// gas regulator — for the gas-infrastructure signals that precede gas-to-power
// projects.
//
// # Why this source matters for origination
//
// A gas-fired plant, a gas-supplied data center campus, or a behind-the-meter
// generation deal all need molecules before they need megawatts, and the
// molecule paperwork is filed with the RRC months to years before anything
// appears in an ERCOT queue or a PUCT docket. Two ground-level signals:
//
//   - A W-1 drilling-permit application names an operator, a county, a lease
//     and a proposed completion type (oil vs gas) the day the RRC receives it.
//     A cluster of new gas-well permits around a site is drilling activity the
//     brief calls an early signal — and the daily file carries pending
//     applications (status P) as well as approvals.
//   - A new gas pipeline segment — a lateral toward a site that has no plant
//     yet — appears in the RRC's Texas Pipeline Mapping System (TPMS) with its
//     T-4 permit number, operator, commodity and county. New NGG/NGT segments
//     are gas supply being built toward somewhere, and "somewhere" is the
//     origination lead.
//
// # Datasets
//
//   - [PermitsCrawler] ("rrc.permits", dataset "drilling_permits") ingests the
//     "Drilling Permit Master and Trailer - Daily File (Includes Latitudes and
//     Longitudes)" bulk export: one [DrillingPermit] per application, keyed by
//     the RRC status number, with county, district, operator, lease, well
//     number, application/issue/amend dates, proposed completion types per
//     field (the gas flag), total depth, wellbore profile and NAD27 surface
//     and bottom-hole coordinates. The file is regenerated daily (~250
//     permits, ~650 KB) and yearly archives back to 2018 sit in the same
//     share for backfill.
//   - [PipelinesCrawler] ("rrc.pipelines", dataset "pipelines") ingests the
//     TPMS feature layer on gis.rrc.texas.gov by attribute query: one
//     [PipelineSegment] per segment, keyed by TPMS_ID, with T-4 permit,
//     operator and P-5 number, system/subsystem names, commodity, diameter,
//     status, county, mileage and MODDATE. 492,329 segments on 2026-08-08;
//     incremental crawls filter on MODDATE past the checkpoint.
//
// # Download mechanics (discovered, not documented)
//
// The bulk files hang off the robots-allowed datasets index page as
// GoAnywhere MFT public links, https://mft.rrc.texas.gov/link/<uuid>. A link
// renders a JSF file listing, not a file; downloading takes a session-scoped
// postback — see the protocol notes in godrive.go. Discovery matches the
// index row by its human label so a rotated UUID heals itself, with the
// verified UUID as fallback ([DefaultDailyPermitsLinkURL]). None of these
// hosts serve ETag or Last-Modified; change detection rides on the listing's
// own Modified column, on content-hashed artifact keys, and on TPMS's MODDATE
// cursor.
//
// The daily file itself is an ASCII rendering of an IBM mainframe tape image
// (OGA049M layout): fifteen record types per permit, fixed byte positions,
// COBOL implied decimals, and a documented-position-versus-actual-bytes
// offset quirk — all recorded in dafparse.go where the positions live.
//
// # Dead ends, recorded so they stay dead
//
// See [KnownUnavailable] for the full list with dates: the interactive query
// host is robots-blocked (below), the production/well-status bulk files are
// EBCDIC tape images, there is no bulk T-4 permit file (TPMS is the
// substitute), and the pending-permits share is thousands of paginated
// snapshot files whose content the daily file already carries.
// [KnownBulkDatasets] preserves the full label → UUID → format map from the
// 2026-08-08 index crawl, including datasets this package does not ingest
// (P-5 organizations in ASCII would be the natural next one).
//
// # Compliance
//
// Verified by direct fetch of each host's robots.txt on 2026-08-08:
//
//	www.rrc.texas.gov      200, empty body — unrestricted. (Datasets index.)
//	webapps.rrc.texas.gov  "User-agent: * / Disallow: /" — BLANKET BLOCK.
//	                       The interactive drilling-permit query UI lives
//	                       here. This package never fetches from it, and
//	                       nothing should: the bulk files carry the same data.
//	mft.rrc.texas.gov      404 (HTML error page, no robots.txt served) —
//	                       unrestricted per RFC 9309 §2.3.1.3, the same
//	                       treatment the conferences package applies to hosts
//	                       without a robots file. (GoAnywhere bulk downloads.)
//	gis.rrc.texas.gov      302 → /gisviewer/robots.txt → 404 — unrestricted
//	                       per the same rule. (TPMS ArcGIS layer.)
//
// The fetch layer re-checks robots.txt on every request as a matter of
// course; nothing in this package sets AllowRobotsDisallowed.
//
// # Usage
//
//	permits := rrc.NewPermits(rrc.PermitsConfig{})       // zero value is production
//	pipelines := rrc.NewPipelines(rrc.PipelinesConfig{})
//	for _, job := range permits.Seeds() {
//	        res, err := permits.Handle(ctx, job, deps)
//	        ...
//	}
package rrc
