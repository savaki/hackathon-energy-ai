// Package conferences implements the Track 2 sources: energy-industry
// conferences, the sessions they run, and the speakers who appear at them with
// their company affiliation.
//
// Three crawlers live here, because three publishers with three different
// compliance postures cannot share one registry entry:
//
//   - [GastechCrawler] ("conferences.gastech") reads a public, unauthenticated
//     JSON API that serves the whole agenda of a dmg::events conference —
//     Gastech, EGYPES, AixEnergy, ADIPEC — in a single request. Sessions and
//     their speakers arrive together, which makes it by far the richest source
//     in this package.
//   - [ClarionCrawler] ("conferences.clarion") reads the Clarion Events sites
//     (POWERGEN, DISTRIBUTECH, DTECH, Infocast), which publish one schema.org
//     Person block per speaker page and one Event block per session page.
//     Discovery is sitemap-driven: the sitemaps enumerate individual speaker
//     and session URLs, which is cheap and precise.
//   - [DCWCrawler] ("conferences.dcw") is implemented and permanently refuses.
//     See "Compliance" below.
//
// # Datasets
//
// All three emit into the same three datasets, so a consumer joins across
// publishers without knowing which crawler produced a row:
//
//	conferences/event    one row per conference edition
//	conferences/session  one row per session, talk or panel
//	conferences/speaker  one row per person per event, with the sessions they appear in
//
// [SessionRecord.TimeBasis] says whether a session's times are true instants or
// zone-less local wall-clock; see [TimeBasisUTC] and [TimeBasisLocalWallClock].
// Do not compare times across events without reading it.
//
// # Personal data
//
// A speaker record is personal data. It carries a named individual's job title,
// employer, biography, photograph and — where the publisher printed one — their
// LinkedIn profile. That imposes obligations this package is built to support
// rather than to work around:
//
//   - Every emitted record carries SourceURL and FetchedAt on the envelope, so
//     any person record can say exactly which published page it came from and
//     when. [records.Validate] rejects a record that cannot.
//   - Gastech and EGYPES are EU- and Asia-facing events, so a GDPR
//     legitimate-interest analysis applies to the speaker dataset. The
//     balancing test is helped considerably by what this data *is*: a
//     conference roster is published by the organiser expressly to promote
//     those speakers to an industry audience. Appearing on it is the point of
//     appearing on it. That is what makes a published roster a defensible
//     collection source in a way that, say, a scraped attendee list would not
//     be.
//   - Contact details are deliberately NOT emitted. The Gastech API returns
//     email, phone, mobile, fax, poBox, street, city, state and postCode keys
//     on every speaker, and every one of them was null in 100% of the 1,647
//     speaker rows measured across five events on 2026-08-06. Carrying
//     always-null fields would imply a contactability the source does not
//     provide, and would create a place for real contact details to
//     silently start appearing. See NOTES-conferences.md for the measured
//     per-field rates.
//
// Derived fields are marked as derived. [SessionRecord.TopicSignals] is a
// keyword match, not a model: it carries the rule-set name that produced it and
// a Derived flag that is always true. Scoring and contact enrichment are
// downstream product work and deliberately absent here.
//
// # Compliance
//
// Verified by direct fetch of each host's robots.txt on 2026-08-06.
//
//	conferenceapiagenda.s.cmshelp.dk  404 — no robots.txt served, unrestricted
//	www.powergen.com                  Allow: /
//	www.distributech.com              Disallow: /themes/, /sites/ only
//	dtech-events.com                  Disallow: /themes/, /sites/ only
//	www.infocastinc.com               Disallow: /themes/, /sites/ only
//	tcagenda2023.s.cmshelp.dk         User-agent: * / Disallow: /   ← BLOCKED
//	schedule.dcwpower.com             ClaudeBot et al. Disallow: /  ← BLOCKED
//
// Neither blocked host is crawled. The first is the separate Gastech speakers
// endpoint prior research suggested using for LinkedIn URLs; it turns out to be
// unnecessary as well as disallowed, because linkedinLink is present in the
// session payload we already fetch (see [GastechCrawler]).
//
// The second is [DCWCrawler]. schedule.dcwpower.com names ClaudeBot, GPTBot,
// CCBot, Amazonbot, Bytespider, Google-Extended, Applebot-Extended and
// meta-externalagent individually with Disallow: /, and sets
// "Content-Signal: search=yes,ai-train=no,use=reference". A site that goes to
// the trouble of naming AI crawlers has expressed an intent that changing our
// user-agent would route around, so [DCWCrawler] refuses every job kind before
// any request is constructed and offers no override — not even the
// AllowRobotsDisallowed escape hatch that tceq.nsr has. It has a tempting
// public full-schedule CSV export; that is precisely the temptation being
// declined.
//
// [KnownUnavailable] records the sources that were investigated and found
// unreachable, so nobody spends another afternoon rediscovering them.
package conferences
