// Package txcomptroller crawls the Texas Comptroller's economic-development
// databases: Chapter 380/381 local development agreements, Chapter 312 tax
// abatements and their reinvestment zones, and JETI (HB5) agreements.
//
// Statewide, daily, free, no API key and no scraping — a JSON API and a set of
// CSV mirrors, both documented in [Table].
//
// # Why this source is first, not last
//
// A reinvestment zone has to exist before an abatement agreement can be signed
// inside it, and the zone is filed with the Comptroller when it is created.
// [TableReinvestmentZone] is therefore the earliest structured signal in the
// system: it names a county, an acreage and an effective date months before the
// agreement, and often before any news coverage exists at all. The verified
// example the integration test pins is "Kent County DC RZ 2026 Reinvestment
// Zone" — 974 acres in a county of roughly 700 people, effective 2026-06-08.
//
// [TableAbatement] is the opposite: median filing lag is measured in years, so
// it is ingested for history and labelled lagging in the payload rather than
// treated as a signal. [Table.EarlySignal] carries that distinction into the
// data.
//
// # Filing venue classifies the project
//
// JETI statutorily excludes data centers — it covers dispatchable generation,
// advanced manufacturing and critical infrastructure — while Chapter 312 and
// 380 agreements are what data centers actually use. So the table a filing
// appears in is itself evidence about what is being built, before anyone reads
// a document. [ProjectTypeHint] derives that, combining venue with name and
// scope text, and every emitted record carries the result along with the
// reasoning that produced it.
//
// # Incremental crawling
//
// Checkpoint on the source's own change column — `lst_upd_ts` for Chapter 380,
// `Submission Date` for the Chapter 312 tables — plus the maximum agreement or
// record number. Do not checkpoint on `createdAt` or `updatedAt`: those are
// database-reload artifacts. Verified live, a Chapter 380 row whose `lst_upd_ts`
// is 2022-01-04 carries `updatedAt` of 2026-08-05, the same value as every
// other row in the table, because the whole table is reloaded nightly.
// [Checkpoint] enforces this and [ErrForbiddenCheckpointField] names the
// mistake.
//
// # Usage
//
//	c := txcomptroller.New(txcomptroller.Config{}) // zero value is production
//	for _, job := range c.Seeds() {
//	        res, err := c.Handle(ctx, job, deps)
//	        ...
//	}
package txcomptroller
