// Package parse is the root of the reusable format parsers used by every
// source crawler. It contains no code itself; the work lives in sub-packages,
// each of which targets a shape that US energy regulators actually publish:
//
//   - [github.com/matt/energy-crawler/internal/parse/field] — text to Go values
//     (dates, money, capacities) with the sentinels these datasets use.
//   - [github.com/matt/energy-crawler/internal/parse/xlsx] — Excel workbooks
//     whose header row is neither row 1 nor the same on every sheet.
//   - [github.com/matt/energy-crawler/internal/parse/delimited] — pipe, CSV and
//     TSV text, tolerating ragged rows rather than aborting the file.
//   - [github.com/matt/energy-crawler/internal/parse/htmltable] — HTML <table>
//     extraction with colspan/rowspan expansion.
//   - [github.com/matt/energy-crawler/internal/parse/jsonld] — schema.org
//     application/ld+json blocks embedded in HTML pages.
//   - [github.com/matt/energy-crawler/internal/parse/records] — building
//     core.Envelope values and writing gzipped JSONL record batches.
//
// Two rules hold across all of them.
//
// First, be lenient with input and strict about output. These are government
// publications; they contain merged header cells, padded fields, unbalanced
// parentheses and enum fields left as the empty string. A parser that rejects
// the file loses the other 2,000 good rows, so malformed input is reported as a
// typed warning attached to the row that caused it and parsing continues.
//
// Second, stream. These parsers run in a memory-limited Lambda against
// multi-megabyte workbooks, so the default API shape is an iterator, never a
// fully-materialised slice.
package parse
