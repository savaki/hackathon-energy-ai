// Package counties crawls county commissioners' court — and large city
// council — agendas through the Granicus Legistar Web API.
//
// One crawler lives here, [Crawler] ("counties.legistar"), covering every
// government in [DefaultCatalog] through a single vendor API. Adding a
// government is one catalog literal, never code.
//
// # Why county agendas
//
// A county agenda is where a data-center project first becomes a public
// document. Before a reinvestment zone is filed with the Comptroller (see the
// txcomptroller package doc — the zone must exist before an abatement can be
// signed inside it), the commissioners court has to *create* that zone in an
// open meeting, and the item creating it sits on a published agenda days
// earlier. The same is true of Chapter 312 and 380/381 abatement discussions,
// road-use agreements for construction traffic, water supply deals and
// utility easements. Agendas therefore precede every state-level filing this
// pipeline watches; they are the earliest public signal there is.
//
// The agendas are dense enough to carry the signal on their own: a Harris
// County item is a full sentence naming parties, acreages, dollar amounts and
// precincts. [DeriveEnergySignals] runs a deliberately narrow keyword match
// over that text and stamps the matched terms — not a boolean — onto every
// item; see the Derived data section below.
//
// # Datasets
//
//	counties/agenda_event  one row per meeting        key (client, EventId)
//	counties/agenda_item   one row per agenda item    key (client, EventId, EventItemId)
//
// [AgendaItem] rows denormalise the meeting's date, body and agenda PDF URL so
// a single row cites its meeting without a join.
//
// # The API
//
// https://webapi.legistar.com/v1/{client}/... is a vendor-documented public
// REST API (examples at https://webapi.legistar.com/Home/Examples) serving
// JSON with OData 3 query options. Shapes verified live against
// harriscountytx on 2026-08-08:
//
//	/v1/{client}/Events                      EventId, EventDate, EventBodyId/Name,
//	                                         EventAgendaFile, EventInSiteURL,
//	                                         EventLastModifiedUtc, ...
//	/v1/{client}/Events/{id}/EventItems      EventItemId, EventItemTitle,
//	  ?AgendaNote=1&MinutesNote=1            EventItemMatter{Id,File,Name,Type,Status},
//	                                         EventItemAgendaNote, ...
//
// Three behaviours the code is built around, all measured live:
//
//   - Pages cap at 1,000 rows and truncate silently ([MaxPageSize]). Harris
//     County's 2025-06-12 meeting holds 1,395 items, so even a single event's
//     items need $skip paging.
//   - $filter=EventDate ge datetime'YYYY-MM-DD' (OData 3 literal) is how the
//     date window is expressed; $orderby=EventDate,EventId keeps paging
//     stable.
//   - An unknown client answers HTTP 500 with a JSON object, not an array —
//     "LegistarConnectionString setting is not set up in InSite" — which is
//     why [KnownUnavailable] exists and why fetch decodes before storing.
//
// # Incremental crawling
//
// Checkpoint per client on the last *past* meeting date captured
// ([Checkpoint]). Two subtleties matter. Resume is inclusive, because minutes
// and actions land on a meeting after its date and records upsert by key. And
// the cursor never advances past today, because Legistar publishes placeholder
// meetings months ahead (a 2026-12-31 Harris County meeting was live in
// August); a cursor that chased the furthest scheduled date would skip every
// agenda posted in between — the exact window this source exists to watch.
//
// # Derived data
//
// [AgendaItem.EnergySignals] is a keyword match, not a model: it carries the
// rule-set name that produced it, a Derived flag that is always true, and the
// literal terms that matched. The vocabulary is deliberately narrow because
// the corpus punishes loose matching — Harris County agendas are full of
// "Nuisance Abatement Programs" (not tax abatements), "water line easements"
// (not water deals) and "MWBE Contracted Goals" (not megawatts), all observed
// live on 2026-08-08 and all pinned as negative tests. Scoring is downstream
// product work and deliberately absent.
//
// # Compliance
//
// Verified by direct fetch on 2026-08-08:
//
//	https://webapi.legistar.com/robots.txt → HTTP 404. No robots.txt is
//	served, which RFC 9309 §2.3.1.3 treats as unrestricted.
//
// Beyond the robots posture, this is a Granicus-documented public web API
// built for exactly this kind of automated consumption — the vendor publishes
// worked examples — and the payloads are public-meeting records that Texas
// governments are required to publish under the Open Meetings Act. Requests
// go through the shared fetch layer, so per-host rate limiting and the
// descriptive User-Agent apply; one host serves every client ([APIHost]), so
// the per-host limiter naturally paces the whole catalog.
//
// Clients probed and found absent are recorded in [KnownUnavailable] with
// dates, so nobody spends another afternoon guessing county slugs: Travis,
// Bexar, Fort Bend, Denton, Williamson and El Paso counties are not Legistar
// customers. San Antonio is live but stale (data ends 2021-09); the catalog
// entry says so.
//
// # Usage
//
//	c := counties.NewLegistar(counties.Config{}) // zero value is production
//	for _, job := range c.Seeds() {
//	        res, err := c.Handle(ctx, job, deps)
//	        ...
//	}
package counties
