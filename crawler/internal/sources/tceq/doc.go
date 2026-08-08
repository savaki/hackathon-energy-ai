// Package tceq implements the two Texas Commission on Environmental Quality
// interfaces that together identify and geolocate proposed power projects.
//
// Neither interface is sufficient alone, which is why both are here:
//
//   - [NSRCrawler] ("tceq.nsr") queries the New Source Review permit search.
//     It is the selection feed: filtering on unit_id=8340 (ELECTRIC GENERATING
//     FACILITIES) is what separates a few hundred power projects from the
//     2,200+ pending air applications dominated by concrete batch plants. It
//     carries permit numbers, project types, received dates and the RN
//     (Regulated Entity) number — but no coordinates, no capacity in MW, and
//     no contact details.
//   - [PermitSearchCrawler] ("tceq.permitsearch") queries the undocumented but
//     public Permit Search JSON API. It is the geocoder: every record carries
//     aiLatDecCoord/aiLongDecCoord and the RN that joins back to NSR. It has
//     no permit-type or unit-rule filter, so it cannot replace NSR targeting.
//
// [Join] links the two on the RN and emits a [LinkedProject].
//
// # robots.txt: the NSR host disallows all crawling
//
// https://www2.tceq.texas.gov/robots.txt is, as verified on 2026-08-06:
//
//	User-agent: *
//	Disallow: /
//
// That is a blanket exclusion covering every path on the host, including the
// ColdFusion endpoint the NSR feed lives behind. docs/SOURCES.md does not
// mention it. Consequently [NSRCrawler] refuses to fetch by default:
// [NSRConfig.AllowRobotsDisallowed] must be set explicitly by an operator who
// has decided to override it, and [NSRCrawler.RobotsRestricted] reports true so
// the registry can exclude the source from default runs. Parsing already-stored
// artifacts is unaffected — only the fetch is gated.
//
// permit-search.tceq.texas.gov is a different host with a different
// robots.txt and permits crawling; [PermitSearchCrawler] is unrestricted.
//
// # Live findings that contradict docs/SOURCES.md
//
// Verified against the live API on 2026-08-06 and implemented as observed:
//
//   - The token endpoint returns a bare JWT as text/plain, not JSON. Its exp
//     claim is 24 hours out, not "short-lived". See [TokenSource].
//   - A permit-search record has 52 fields, not 47.
//   - String values are space-padded inside the JSON ("AIR  ", "ACTIVE    ").
//     Every string is normalised on decode; see [PermitSearchRecord].
//   - reRegNumber is not unique. One RN routinely carries several permit rows
//     — a registration, a PSD permit and a GHG PSD permit for the same site.
//     addnId is the unique row key and is what the RecordID is derived from.
//   - opCnNumber, opCnName and opCnRole were null in all 250 records sampled.
//     The CN join leg is therefore implemented but currently inert; see [Join].
package tceq
