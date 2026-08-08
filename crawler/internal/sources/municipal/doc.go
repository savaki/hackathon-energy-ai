// Package municipal crawls municipal building and electrical permits through
// Socrata Open Data APIs ("municipal.socrata").
//
// # Why municipal permits originate signal
//
// A data-center or generation project physically breaks ground as municipal
// permits — a large commercial electrical service, generator and switchgear
// installations, substation-adjacent site work — and those permits are often
// filed while the state-level paper trail is still pending. This source
// therefore complements tceq (air permit applications, which carry
// coordinates) and txcomptroller (tax agreements, which lag by months to
// years): the city permit is frequently the first record that ground is
// actually being broken, and it names an address, a contractor and a
// valuation.
//
// # Selection feed vs noise
//
// The same lesson as tceq's unit_id targeting applies here: the raw feed is
// dominated by noise. Austin issues hundreds of residential permits a week —
// water heaters, T-poles, home remodels — and none of them are evidence of an
// energy project. Residential permits are filtered out server-side
// ([DatasetEntry.CommercialFilter], `permit_class_mapped='Commercial'` for
// Austin — 565 commercial applications in the five weeks before verification,
// against several thousand total). Every commercial permit is emitted to the
// "permits_commercial" dataset, and each payload carries an [EnergyRelevance]
// tag block ([DeriveEnergyRelevance]: data-center / substation / generator /
// battery / switchgear / transformer / chiller keywords, plus MW, kVA and
// ampacity thresholds) so a downstream consumer can rank without re-reading
// free text. The tags are a hint with the matched evidence attached, never an
// assertion — "No backup batteries or generator proposed" was observed live in
// a fiber-hut description and will (correctly, as a flag for a human) still
// match "generator".
//
// # Incremental crawling
//
// The cursor is the source's own application date ([FieldMap.AppliedDate]),
// stored verbatim as a SoQL floating-timestamp literal per dataset
// ([Checkpoint.LastApplied]) and compared lexically, which for that fixed-width
// ISO layout is chronological order. Each sweep queries
// `applieddate >= cursor` — inclusive, so rows sharing the cursor's date that
// were filed after the last sweep are re-fetched rather than lost; the
// deterministic RecordID makes the re-emission an upsert. Pages are ordered
// ascending by (applieddate, permit number) and fan out through the queue like
// tceq.permitsearch, one fetch job per page window; each parse advances the
// cursor monotonically, so a sweep that dies mid-pagination resumes from what
// it actually ingested.
//
// Socrata reloads these datasets nightly; do not be tempted to checkpoint on
// Socrata's own :updated_at row metadata, for exactly the reason
// txcomptroller.ForbiddenCheckpointFields exists.
//
// # Compliance
//
// All facts verified live on 2026-08-08 ([VerificationDate]):
//
//   - https://data.austintexas.gov/robots.txt disallows only the faceted-search
//     UI paths (/browse, /catalog, /facet and friends, with query filters); the
//     /resource/* API paths this crawler uses are allowed. It sets
//     "Crawl-delay: 1" for all agents; the fetch layer's per-host rate limiting
//     and robots enforcement satisfy both, and nothing here overrides robots.
//   - Dataset 3syk-w9eu ("Issued Construction Permits") is live and current: a
//     permit issued 2026-08-07 was observed on 2026-08-08, and the full column
//     list in [AustinFields] was read from the dataset's own metadata, not
//     assumed. Note the column labelled "Project Name" is the field
//     `permit_location`; there is no `project_name` column.
//   - No authentication is required for public datasets. An application token
//     (X-App-Token) is optional and only raises throttling limits; it is read
//     from [EnvAppToken] or [Config.AppToken] and never required. Without a
//     token the polite page size is 1000 rows ([DefaultPageLimit]).
//   - SoQL supports $where, $order, $limit/$offset paging and $select on this
//     dataset; server-side filtering on permit_class_mapped and applieddate
//     was exercised live. Socrata omits null-valued keys per record rather
//     than sending nulls, so a missing key is normal data, not schema drift.
//   - Timestamps are Socrata "floating" values with no zone offset
//     ("2026-08-03T00:00:00.000"). They are wall-clock dates in the dataset's
//     home zone; ObservedAt parses them in America/Chicago, the same decision
//     tceq documents for the same shape of value.
//
// Dallas, San Antonio and Fort Worth were probed for equivalent datasets and
// did not pan out; [KnownUnavailable] records why, so the next person does not
// spend an afternoon rediscovering a retired dataset.
//
// # Usage
//
//	c := municipal.New(municipal.Config{}) // zero value is production
//	for _, job := range c.Seeds() {
//	        res, err := c.Handle(ctx, job, deps)
//	        ...
//	}
package municipal
