// Package sec crawls SEC EDGAR full-text search ("sec.fts").
//
// This is the brief's "earnings calls" category, done compliantly. The
// transcript aggregators are walled off — see [KnownUnavailable] — but the
// material substance of an earnings call is not exclusive to them: what a
// public developer, utility or IPP says about named projects and timelines is
// said first, and on the record, in the issuer's own filings. 8-K press-release
// exhibits carry the earnings releases and sometimes the prepared remarks;
// 10-K and 10-Q MD&A carries the project discussions; EX-10 exhibits carry the
// signed agreements themselves. EDGAR full-text search
// (https://efts.sec.gov/LATEST/search-index, the same API behind
// https://www.sec.gov/edgar/search/) covers every filing document from 2001
// onward and is refreshed continuously, so a phrase like "interconnection
// agreement" scoped to 8-K resolves directly to the primary source a
// transcript would only paraphrase.
//
// # Query catalog, and per-project queries
//
// [DefaultQueries] is a small, versioned catalog of exact-phrase searches
// tuned for early-stage power origination — interconnection agreements, PPAs,
// combined-cycle, behind-the-meter, data-center campuses — each form-scoped
// with a written rationale carrying the live-verified hit counts that
// justified the scoping. Small is the point: EDGAR full-text search saturates
// at 10,000 results per query ([MaxResultWindow]), so precision is not a
// nicety, it is what keeps a window pageable.
//
// The second entry point is per-project: a discover job with a "phrase" param
// builds an [AdHocQuery], which is how the entity-resolution layer asks
// "search EDGAR for this LLC name". Ad-hoc queries run through exactly the
// same fetch and parse path but never advance a checkpoint.
//
// # Dataset
//
//	sec.fts/fts_hits   one row per (query, filing document) matched
//
// The payload is [HitRecord]: query identity, EDGAR's hit id
// ("{accession}:{filename}"), the filer CIKs with display names parsed into
// [Company] values (name, zero-padded CIK, ticker), form and exhibit type,
// file_date, business states, and the constructed /Archives document URL. The
// natural key is (query, hit id) — the same document matched by two queries is
// two records, because each match is separate evidence.
//
// Full documents are NOT fetched by default. A search hit is metadata about a
// public index; mirroring filings is a cost and a fan-out the caller must opt
// into with the "fetch_documents" param, bounded by [Config.MaxDocumentJobs],
// or by enqueueing a targeted document fetch directly.
//
// # Incremental crawling
//
// Checkpoints are per-query and file_date based ([Checkpoint]): the search API
// filters on file_date (dateRange=custom&startdt&enddt) and the cursor
// advances over the same field, rewound by [Config.OverlapDays] each run to
// absorb indexing latency. Paging is offset-based (&from=, fixed page size
// [PageSize] of 100) and capped at from+size <= 10,000; a window that
// truncates is stored, parsed and loudly flagged — the fix is a narrower
// window, not a retry. All three behaviours were verified live on 2026-08-08.
//
// # Compliance
//
// Verified by direct fetch on 2026-08-08.
//
//	https://efts.sec.gov/robots.txt      403 {"message":"Forbidden"} — no robots served
//	https://www.sec.gov/robots.txt       200 — explicit "Allow: /Archives/edgar/data"
//	https://www.sec.gov/os/accessing-edgar-data   published automated-access policy
//
// efts.sec.gov serves no robots.txt: the 403 is an "unavailable" status under
// RFC 9309 section 2.3.1.3, which permits crawling. That permission is not the
// whole story, because the SEC publishes an explicit automated-access policy
// instead: at most 10 requests per second, from a client that declares a
// descriptive User-Agent with contact information. Both halves are enforced by
// the shared fetch layer, whose politeness cannot be forgotten per-source —
// and the [core.HTTPClient] contract anticipated this exact publisher, its doc
// comment requiring "a descriptive User-Agent (SEC EDGAR rejects requests
// without one)". Verified still true: a request with no User-Agent answers 403
// on both efts.sec.gov and www.sec.gov.
//
// Document fetches touch only /Archives/edgar/data/, the prefix www.sec.gov's
// robots.txt allows by name; [Crawler] refuses any document URL outside it
// before a request is constructed. The disallowed /Archives/bin, /Archives/etc
// and /Archives/usr paths are never built.
//
// The transcript aggregators this package deliberately substitutes for are
// recorded in [KnownUnavailable] so nobody rediscovers the walls: Seeking
// Alpha names ClaudeBot and Claude-User (among ~100 crawlers) with
// "Disallow: /" and 403s transcript pages anyway; Motley Fool's transcripts
// are fetchable but licence-restricted against exactly the republication that
// storing them here would constitute. EDGAR is not the fallback — for named
// projects and timelines it is the better primary source, with provenance a
// product claim can rest on.
package sec
