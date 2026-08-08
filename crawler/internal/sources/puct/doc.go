// Package puct crawls the Public Utility Commission of Texas Interchange, the
// only Texas energy regulator with a native change feed.
//
// Two crawlers are exported:
//
//   - [NewDailyFilings] ("puct.daily") walks the daily filings feed. It is the
//     daily trigger for the whole Texas pipeline and is checkpointed, so a
//     scheduled run costs one page per day elapsed rather than a full
//     re-crawl.
//   - [NewDocket] ("puct.docket") walks specific control numbers. Docket
//     [DocketInterconnectionAgreements] (35077) is the strongest single
//     generation signal available in Texas: every transmission and
//     distribution utility files each ERCOT Standard Generation
//     Interconnection Agreement there, and the filing description names the
//     generator entity. [ParseSGIA] turns those descriptions into structured
//     party records.
//
// # Endpoint paths, as verified live
//
// docs/SOURCES.md §4 states that "the UI path is NOT the results path — use
// /search/search/ (not /search/filings/)". Live probing on 2026-08-06 found
// that inverted, and this package implements what the server actually does:
//
//   - [PathDailyFilings] returns the daily results table. Correct in the doc.
//   - [PathFilings] IS the results path for a docket search — 200 with the
//     filings table, 1.5 MB for docket 35077.
//   - [PathSearchRedirect] always answers 302 with a Location pointing at
//     [PathFilings]. It is a normalising redirect endpoint, not a results
//     path. Following it is safe (same host, so the fetch client's default
//     redirect policy handles it) and yields the canonical query string.
//   - [PathDailyWrong] ("/search/daily/") is the trap. It answers 200 with the
//     empty *search form* rather than an error, so a crawler that only checks
//     the status code reports zero filings and looks healthy. Every parse in
//     this package therefore fails with [ErrNoResultsTable] when the expected
//     header set is absent, and never returns an empty success.
//
// # Table shapes
//
// The two result tables do not share a column set, so they do not share a row
// type. See [DailyColumns] and [DocketColumns].
//
// # Records emitted
//
//   - "puct.daily_filing" — one per daily-feed row ([DailyFiling]).
//   - "puct.docket_filing" — one per docket row ([DocketFiling]).
//   - "puct.interconnection_agreement" — additionally emitted for docket rows
//     whose description parses as an interconnection agreement
//     ([InterconnectionAgreement]). The plain docket row is still emitted for
//     those, so nothing is lost to a parser miss.
//
// # What this package deliberately does not do
//
// There is no generation-CCN detector, because competitive ERCOT generation
// requires no Certificate of Convenience and Necessity at all. See the comment
// in docket.go.
package puct
