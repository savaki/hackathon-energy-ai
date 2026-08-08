// Package eia crawls the EIA-860M monthly generator inventory.
//
// EIA-860M is the reality filter for a US energy-project pipeline. A project
// sitting in an interconnection queue is a request; a project listed here has
// been reported to the federal government by the entity that owns it, with a
// construction-status code and, uniquely among the free sources in scope,
// coordinates. ERCOT publishes no latitude or longitude at all, so this is
// where a queue position becomes a place on a map.
//
// # What this package emits
//
// One [Generator] payload per generator row, wrapped in a core.Envelope with
// dataset "generators_planned" (or the sheet's dataset name). The natural key
// is (Plant ID, Generator ID), which is stable across monthly releases, so a
// re-parse of the same release upserts and a new release supersedes.
//
// # The status ladder
//
// EIA writes the status as free text with the code embedded in a parenthesised
// prefix:
//
//	(P) Planned for installation, but regulatory approvals not initiated
//
// [ParseStatus] pulls the code out of that prefix and [StatusCode.Rank] places
// it on an ordered construction-progress ladder, P → L → T → U → V → TS → OP.
// This is strictly more granular than an ERCOT queue position, which has no
// notion of percent complete: (U) and (V) split "under construction" at the 50%
// line. Exposing it as an ordered enum is what lets a consumer say "this project
// moved forward this month" without hardcoding string comparisons.
//
// # Coverage boundaries, carried in the data
//
// Every emitted record carries [Coverage] describing what EIA-860M does not
// see, because a downstream consumer cannot recover that from the values:
//
//   - Facilities under 1 MW are excluded from the survey entirely. Absence from
//     this file is therefore not evidence that a small project does not exist.
//   - It is a monthly snapshot as of a report month, not an event log. A status
//     that changed twice between releases shows only its final value.
//   - Only the most recent release is retrievable from the canonical URL; older
//     months redirect away (see [Config.BaseURL]).
//
// # Usage
//
//	c := eia.New(eia.Config{}) // zero value is the verified production config
//	for _, job := range c.Seeds() {
//	        res, err := c.Handle(ctx, job, deps)
//	        ...
//	}
package eia
