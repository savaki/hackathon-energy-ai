// Package ercot implements core.Crawler for the ERCOT Generator
// Interconnection Status (GIS) report — every planned generation project in
// the Texas interconnection queue, published monthly as one .xlsx workbook.
//
// # Why this source is the spine
//
// The GIS report is the earliest broad signal that a generation project
// exists: a project appears here years before it reaches EIA-860M, and the
// archive holds 98 monthly editions back to December 2018. Parsing one edition
// gives a snapshot; diffing consecutive editions turns a spreadsheet into an
// event stream with a populated history from the first run. See [Diff] and
// [SummarizeCODSlips].
//
// # Compliance: this source has no compliant automated download path
//
// https://www.ercot.com/robots.txt lists, under "User-agent: *":
//
//	Disallow: /misapp
//	Disallow: /misdownload
//
// Those are the archive listing and the artifact download — the only two
// endpoints this report has. docs/SOURCES.md does not mention it; verified
// live on 2026-08-06.
//
// So the DEFAULT acquisition mode is [IngestDrop]: a person downloads the
// monthly workbook from ERCOT's website in a browser — ordinary permitted use
// for a monthly file — and drops it into a directory. Everything after that is
// unchanged: the same object keys, the same parse jobs, the same diff engine.
//
// [IngestNetwork] exists but is refused unless an operator sets
// [Config.AllowRobotsDisallowed], and the refusal happens before any request is
// made. [Crawler.RobotsRestricted] reports true so a registry can exclude this
// source from default network runs. See [SanctionedAutomationNote] for why the
// sanctioned ERCOT Public API does not close the gap.
//
// # Job model
//
// Three job kinds, matching core.JobKind:
//
//	discover  enumerate available editions, emit one fetch job per edition
//	          (drop mode scans a directory; network mode reads the archive JSON)
//	fetch     acquire one edition's .xlsx, store the bytes verbatim, emit a parse job
//	parse     read a stored artifact and emit typed records
//
// The parse kind carries a mode parameter ([ParamMode]) because core.JobKind is
// a closed set of three and diffing is a fourth logical operation:
//
//	mode=snapshot  (default) one edition -> project records
//	mode=diff      two adjacent editions -> ercot.gis.change records
//
// A snapshot parse emits the diff job for its own edition and its immediate
// predecessor, so adding a new edition diffs exactly one new adjacent pair
// rather than re-diffing the archive. Both sides are re-read from the object
// store, so a diff is a pure function of bytes already held and is safe to
// re-run.
//
// # Datasets emitted
//
//	gis_large_gen      one record per large-generator project per edition
//	gis_small_gen      one record per small-generator project per edition
//	gis_inactive       the Inactive Projects sheet
//	gis_cancellation   the Cancellation Update sheet
//	gis_commissioning  the Commissioning Update sheet
//	gis_change         month-over-month field changes (the differentiator)
//
// core.Envelope.ObservedAt is the edition's PublishDate on every snapshot
// record, and the LATER edition's PublishDate on every change record — never
// the fetch time.
//
// # Registration
//
// This package does not self-register. Construct it with [New] and register it
// where the process wires its dependencies, so that the compliance posture is
// an explicit decision at the call site:
//
//	c, err := ercot.New(ercot.Config{DropDir: "./drop/ercot"})
//	if err != nil { return err }
//	reg.Register(c)
package ercot
