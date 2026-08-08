// Package oempress implements the "Equipment and finance" press sources: the
// press releases and order announcements of the OEMs and EPCs that build the
// grid's hardware.
//
// The origination value is timing. A turbine, transformer or HRSG order
// announcement names the buyer, the site and the megawatts years before
// commercial operation — it is very often the first public confirmation that a
// project reached final investment decision. Hawaiian Electric's Waiau
// repowering appeared here (six LM6000VELOX packages, 250+ MW, COD 2029) long
// before any interconnection queue or air permit will say so in one place.
//
// One crawler ("oempress") serves every publisher; each publisher is a
// [Publisher] adapter behind it, so adding an OEM is an adapter and a config
// entry, never a new registry name:
//
//   - [GEVernova] ("gevernova") reads the GE Vernova News RSS feed —
//     /news/subscribe/all/rss.xml, 20 most-recent releases — and the Drupal
//     article pages it links, which embed a JSON-LD NewsArticle block and
//     wrap the release prose in an article-text-content div.
//   - [SiemensEnergy] ("siemensenergy") reads the global-English sitemap —
//     the press hub renders its list client-side and offers no feed, so the
//     sitemap's ~350 /press-releases/ URLs are the one server-rendered
//     enumeration — and the AEM article pages, which embed the same JSON-LD
//     block (with a dek and a dateline) and wrap prose in aem-richtext divs.
//
// # Dataset
//
//	oempress/press_release   one row per press release per publisher
//
// The payload is [PressRelease]: publisher, canonical URL, title, publish
// date, dek where the publisher prints one, plain-text body with navigation
// and "About the company" boilerplate stripped, and a derived
// [OrderSignals] block. Natural key: (publisher, canonical URL).
//
// [PressRelease.OrderSignals] is a keyword match, not a model: it records
// which order/award phrases ("order", "awarded", "FID", "gas turbine",
// "HRSG", ...) appear in the published text and every megawatt figure the
// text states, so a downstream ranker never re-reads the HTML. It carries the
// rule-set name that produced it and a Derived flag that is always true.
// Scoring is downstream product work and deliberately absent here.
//
// # Discovery, dedupe and checkpoints
//
// Discovery stores the index document (feed or sitemap) verbatim, then fans
// out one fetch per press-release URL not already claimed in the StateStore
// (seen-URL dedupe, [DefaultSeenTTL]); a per-publisher checkpoint records the
// newest publish date the index has listed. Fan-out is capped per run
// ([DefaultMaxArticlesPerRun]) so the Siemens backlog drains politely across
// runs instead of in one burst. Everything downstream is idempotent —
// content-addressed artifacts, deterministic RecordIDs — so replays and
// TTL-lapsed re-crawls overwrite rather than duplicate.
//
// # Compliance
//
// Verified by direct fetch of each host on 2026-08-08.
//
//	www.gevernova.com        Drupal robots: disallows /core/, /profiles/ etc.
//	                         — no press, news or sitemap path is disallowed.
//	www.siemens-energy.com   Disallow: /xy/ only — everything else allowed.
//	power.mhi.com            disallows internal search pages only  (deferred)
//	www.bechtel.com          disallows /wp-json/ only; Crawl-delay 10 (deferred)
//	www.kiewit.com           disallows wpforms uploads only; Crawl-delay 10 (deferred)
//
// No host in scope is robots-blocked or behind anti-bot protection, and no
// request in this package sets AllowRobotsDisallowed — the fetch layer's
// enforcement stands. The press releases themselves are corporate
// communications published to be quoted; no personal data beyond executives'
// names and quotes as printed by their own press offices is captured.
//
// Two catalogues keep the reconnaissance from being re-done: [KnownUnavailable]
// records endpoints that must not be wired up (GE Vernova's site-wide
// /rss.xml answers 200 but is the investor-events feed, not the press feed),
// and [KnownDeferred] records the publishers probed, found crawlable, and not
// yet implemented (Mitsubishi Power, Bechtel, Kiewit), with the discovery
// mechanics an adapter would use.
package oempress
