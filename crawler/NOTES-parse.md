# NOTES — `internal/parse`

Reusable parsers for the formats US energy regulators actually publish. Six
packages, no changes anywhere else in the tree.

```
internal/parse/doc.go        package overview, no code
internal/parse/field/        text -> Go values, incl. the 1-1-1900 null sentinel
internal/parse/records/      core.Envelope construction + gzipped JSONL batches
internal/parse/xlsx/         Excel, header row found by marker scan
internal/parse/delimited/    pipe / CSV / TSV, ragged-row tolerant + speakers
internal/parse/htmltable/    <table> -> rows, colspan/rowspan expanded
internal/parse/jsonld/       application/ld+json blocks out of an HTML page
```

Status: `go build ./...` and `go vet ./...` clean; `go test -race
./internal/parse/...` passing; statement coverage 89-97% per package; seven fuzz
targets run clean.

---

## The one rule that matters

**Be lenient with input, strict about output.** These are government
publications. They contain merged header cells, fields padded to fixed widths,
unbalanced parentheses, and enum fields left as the empty string. A parser that
rejects the file loses the other 2,000 good rows, so malformed input is reported
as a typed warning attached to the row that caused it and parsing continues.
The corollary: nothing here ever guesses. When a required column is missing you
get a typed error naming the column and listing the header that was actually
found, not an empty result set.

Second rule: **stream**. Default APIs are iterators. `ReadAll` exists but is
documented as a test/small-file convenience.

---

## API shape for source implementers

### The whole flow, end to end

```go
wb, err := xlsx.OpenReader(bytes.NewReader(resp.Body))
if err != nil { return core.Result{}, err }
defer wb.Close()

it, err := wb.Rows("Project Details - Large Gen", xlsx.WithHeaderMarker("INR"))
if err != nil { return core.Result{}, err }
defer it.Close()

b := records.Builder{
    Source: "ercot", Dataset: "gis_large_gen",
    SourceURL: url, ArtifactKey: key,
    FetchedAt: resp.FetchedAt, SchemaVersion: 1,
}
w, err := records.NewBatchWriter(deps.Store, records.BatchConfig{
    Source: b.Source, Dataset: b.Dataset, Partition: resp.FetchedAt,
})
if err != nil { return core.Result{}, err }
defer w.Close(ctx)

for it.Next() {
    row := it.Row()
    cod, err := row.Date("Projected COD")   // "1-1-1900" -> zero time
    if err != nil {
        deps.Log.Warn("bad COD", "row", row.Number(), "err", err)
    }
    mw, _ := row.Float("Capacity (MW)")     // may legitimately be <= 0
    env, err := b.Envelope([]string{row.Get("INR")}, reportDate, project{...})
    if err != nil { return core.Result{}, err }
    if err := w.Write(ctx, env); err != nil { return core.Result{}, err }
}
if err := it.Err(); err != nil { return core.Result{}, err }
if err := w.Close(ctx); err != nil { return core.Result{}, err }

return core.Result{RecordKeys: w.Keys(), RecordCount: w.Count()}, nil
```

### `field` — use it for every cell conversion

| Call | Behaviour worth knowing |
|---|---|
| `field.Date(s)` | Missing date (empty, `N/A`, `1-1-1900`, Excel serial 0/1) returns **zero time, nil error**. Test `t.IsZero()`, never `t.Year() == 1900`. |
| `field.DateIn(s, loc)` | Same, for zone-less wall-clock sources. A value carrying its own offset is normalised to UTC and `loc` is ignored. |
| `field.Float(s)` | Strips `$ , %` and unit suffixes; handles `(1,234.5)` accounting negatives. **Zero and negative are real data.** |
| `field.Int(s)` | Refuses to truncate a genuine fraction. |
| `field.Bool(s)` | Yes/No, Y/N, 1/0, on/off, bare `X`. |
| `field.Norm(s)` / `field.Key(s)` | Whitespace and non-breaking-space normalisation; `Key` also lowercases, for lenient column lookup. |

Errors are `*field.ConvError` and wrap `field.ErrUnparseable`, so
`errors.Is(err, field.ErrUnparseable)` catches any conversion failure and
`errors.As` gets you the `Kind` and the offending text.

### `xlsx` — never hardcode a header row

```go
headerRow, err := wb.FindHeaderRow(sheet, "INR")   // scans for the marker
it, err := wb.Rows(sheet, xlsx.WithHeaderRow(headerRow), xlsx.RequireColumn("INR"))
// or the one-liner that does both:
it, err := wb.Rows(sheet, xlsx.WithHeaderMarker("INR"))
```

`RequireColumn` is how the sub-header block between the header and the first
data row is skipped. It is more robust than `WithDataStartRow` because it
survives the publisher inserting another units row.

`Row` accessors: `Get`, `Raw`, `At`, `Map`, `Has`, `Clone`, `Number`, `Sheet`,
`Date`, `Float`, `Int`, `Bool`. Absent columns read `""` rather than panicking;
use `Has` to tell absent from blank. Conversion errors name sheet, column and
row number.

### `delimited`

`NewPipeReader` (TCEQ), `NewCSVReader`, `NewTSVReader`, or `NewReader(r, Config{})`.
Loop `Next`/`Record`, then check `Err()` — which only ever holds a genuine I/O
failure — and drain `Warnings()` / `WarningCount()` for the ragged rows.
`delimited.ParseSpeakers(s)` handles the `Name(Company, Inc.)` column.

### `htmltable`

`Parse` returns every table including nested ones. Select with
`FindByHeaders(tables, "Control Number", "Filed Date")`, not by index — result
pages grow layout tables between releases and a positional selector breaks
silently while a header-based one fails loudly. Then `RowMaps()` or `Column()`.

### `jsonld`

`Extract` for objects, `ExtractBlocks` when per-block decode failures need
reporting, `FilterType(objs, "Person")` to narrow. Read fields through the
accessors (`String`, `Strings`, `SameAs`, `Object`, `Objects`) rather than
`Decode` — the accessors are what absorb the union types and empty enums.
`PersonFrom` / `EventFrom` build the two common shapes.

### `records`

`RecordID(source, dataset, key...)` → hex SHA-256, deterministic, key parts
whitespace-normalised and joined with an ASCII unit separator so `("AB","C")`
and `("A","BC")` cannot collide. `ContentHash(payload)` for change detection.
`Builder.Envelope` validates provenance at construction. `BatchWriter` writes
`records/{source}/{dataset}/dt=YYYY-MM-DD/part-{disc}-NNNN.jsonl.gz`, where
`{disc}` is `DiscriminatorFromKey(artifactKey)` — see "Part-key collisions"
below.

---

## Format quirks found beyond the brief

Everything in the original list is implemented and has a named test. These are
the additional ones that surfaced while building against the real shapes, all of
which will bite a source implementer who does not know about them.

1. **Duplicate header names silently destroy a column.** ERCOT repeats `Status`
   (once per study phase), and PUCT repeats a group label under a `colspan`.
   Keying a map by raw header text collapses them and you lose one, with no
   error. `xlsx`, `delimited` and `htmltable` all de-duplicate identically:
   `Status`, `Status (2)`. Blank header cells become `Column C` / `Column 2`
   rather than `""`, for the same reason.

2. **A merged header cell only stores its value in the top-left cell.** Every
   other column the merge covers reads back empty from the XML. The fix needs
   the merge map, not just the row: `xlsx.resolveHeader` fills across the range,
   including a merge anchored one row *above* the header that spans down into it
   (`I30:J31`), which is what "stacked header" means in practice.

3. **`excelize.MergeCell`'s accessors panic on a malformed workbook.**
   `GetCellValue` indexes `[1]` and `GetEndAxis` indexes `[1]` of a `strings.Split`
   on `":"`, neither checked. We download these files from third-party websites,
   so `xlsx.mergeBounds` decodes the underlying slice defensively instead.

4. **A bare year in a date column parses as an Excel serial.** `2024` as a serial
   is 1905-06-16. `field.parseAny` therefore only accepts serials in
   `[0,1] ∪ [1910-01-01, 9999-12-31]` — the low pair being the null placeholder.
   Anything between is rejected as a date rather than silently becoming 1905.

5. **The null-date sentinel has more spellings than `1-1-1900`.** Live data also
   carries `1/1/1900`, `01-01-1900`, `1900-01-01`, `1-1-1900 0:00` and Excel
   serial `1`. Matching the literal string is not enough, so `field` parses first
   and then collapses anything resolving to 1900-01-01 or earlier. There is no
   real pre-1901 date anywhere in this domain.

6. **RFC3339 values with a non-`Z` offset break content hashing.** Go returns
   them in a fixed-offset location, `encoding/json` then serialises that offset,
   and the same instant hashes two different ways — a spurious "changed" on every
   re-fetch. `field.Date` normalises to UTC.

7. **A rowspan must repeat its value, not blank the rows below.** PUCT puts the
   control number in a `rowspan=3` cell covering three filings. Blanking two of
   them drops the natural key from those records and produces output that looks
   plausible enough to ship. `htmltable` repeats.

8. **`&nbsp;`-only table cells are empty data, not a space.** Generated result
   pages use them as padding. `field.Norm` maps U+00A0, U+2007 and U+202F to
   ordinary spaces and then trims, so the cell reads `""`.

9. **`<br>` inside a cell must become a space.** `Line1<br>Line2` naively
   flattens to `Line1Line2`, silently welding two values together.

10. **JSON-LD blocks arrive wrapped.** Beyond `@graph` and top-level arrays, live
    pages wrap the JSON in `//<![CDATA[ ... //]]>` or HTML comment fences left
    over from XHTML templates, and declare
    `type="application/ld+json; charset=utf-8"`. All are handled; an exact
    `type` string comparison would miss the last one entirely.

11. **A `@type` may be an array, and may be a full URL.** `["Person","Author"]`
    and `"https://schema.org/Person"` both occur. `HasType` strips the URL
    prefix and ignores case.

12. **Values documented as arrays arrive as bare strings and vice versa.**
    `sameAs` is sometimes one string; `worksFor` is sometimes a one-element
    array. Every `jsonld` accessor takes both.

13. **A speaker company can contain nested parentheses**, e.g.
    `A(Big Corp (Europe), Ltd.)`. Splitting on the first `)` is as wrong as
    splitting on the comma; `ParseSpeakers` tracks paren depth and clamps it at
    zero so a stray `)` cannot desynchronise the rest of the string. Some sites
    use `;` rather than `,` between entries.

14. **CSV line numbers lie if you count them yourself.** A quoted field
    containing a newline moves every subsequent line. `delimited` uses
    `csv.Reader.FieldPos` so a warning points at the line a human would find.

15. **A `@graph` wrapper is sometimes also a record.** Most are a bare
    `{"@context":…, "@graph":[…]}` container and only the members matter, but
    some publishers hang the graph off a typed `WebPage` node. `jsonld` returns
    the wrapper alongside its members when it declares its own `@type`, and only
    the members when it does not.

16. **A spacer `<tr></tr>` must not consume a rowspan's budget.** Legacy
    table-based government markup is full of cell-less divider rows. Counting
    them against the span makes the spanned value disappear from the row it was
    meant to cover — verified data loss, caught in review. `htmltable` drops
    cell-less rows and leaves the countdown alone.

17. **A colspan must not overwrite a column a rowspan already owns.** In
    `<td rowspan=2>A</td><td>X</td><td rowspan=2>C</td>` followed by
    `<td colspan=2>D</td>`, naively claiming both columns of the colspan
    destroys `C`. `htmltable` stops the span at the first occupied column.

18. **`rowspan="0"` is not "1" in a browser** — HTML5 defines it as "to the end
    of the table section". `htmltable` deliberately treats it as 1 and says so,
    because honouring it would let one attribute on a hostile page claim every
    remaining row. No source in scope emits it.

19. **`bufio.Reader.ReadString` has no size ceiling.** It grows an internal
    buffer until it finds the delimiter, so a line-length check afterwards is
    too late — a 64 MiB line with no newline allocated 128 MiB in a direct
    measurement, against a 4 KiB configured cap. `delimited` reads through
    `ReadSlice` and discards the excess as it arrives. There is a test that
    measures allocation and would have failed the old code by 8x.

20. **`html.Parse` builds the whole DOM before any extraction limit applies**,
    and a DOM costs roughly 15-20x its source bytes. Grid and block caps do not
    protect memory; only a cap on the input does. Both HTML packages wrap the
    reader in an `io.LimitReader` at 16 MiB and document the amplification, which
    is the number that matters when sizing Lambda memory.

21. **Truncating a log sample by byte index corrupts UTF-8.** Company names in
    these files are UTF-8; slicing at byte 120 lands mid-rune and puts invalid
    UTF-8 into a log line or error string. `delimited` and `jsonld` truncate by
    rune. There is a test asserting `utf8.ValidString` on a truncated warning.

---

## Deliberate decisions worth knowing before you build on this

- **`BatchWriter.Partition` is required, not defaulted to `time.Now`.** A
  redelivered SQS message that straddles UTC midnight would otherwise write the
  same logical run into two `dt=` partitions, duplicating records the
  architecture requires to upsert. Pass the artifact's fetch time — it is fixed
  per artifact and therefore identical on every replay.
- **`BatchWriter` output is byte-identical run to run** for the same input: no
  gzip mtime or filename in the header, canonical JSON, deterministic part
  numbering. A re-parse of an unchanged artifact is detectable as a no-op. There
  is a test asserting this.
- **`records.MaxRecordBytes` (16 MiB) is enforced on both sides.** A hostile cell
  could otherwise produce a part that `ReadBatch` cannot decode, turning one bad
  input row into an unreadable object discovered days later.
- **Every parser clamps its untrusted inputs**: `htmltable` clamps colspan and
  rowspan (`MaxSpan`, `MaxColumns`, `MaxRows`), `jsonld` bounds block size and
  `@graph` recursion depth, `delimited` bounds line length and warning count, and
  `xlsx` bounds the header scan window.
- **`RowIter.Skipped()` counts rows dropped because their cells would not
  decode.** Non-zero means real data loss and should be logged; it deliberately
  does not count rows skipped on purpose by `RequireColumn` or `SkipEmptyRows`.
- **`jsonld.ExtractOne` distinguishes "no JSON-LD" from "all blocks broken".**
  The first is `ErrNoBlocks`; the second returns the joined `BlockError`s,
  because a publisher that starts emitting invalid JSON-LD is a regression worth
  alerting on rather than a silent drop to zero records.
- **`EventFrom` carries `eventAttendanceMode` through verbatim**, URL and all,
  so it still compares equal to the schema.org constant. Normalising it to a
  bare lowercase name would quietly break every caller's comparison.
- **`field.Float("45%")` returns 45, not 0.45.** Dividing would be a guess about
  what the column means. Documented on the function.
- **`gzip.NoCompression` cannot be requested** through `BatchConfig`, because it
  collides with the zero value used as "unset". Intentional: an uncompressed
  object under a `.jsonl.gz` key would break every downstream reader.

## Concerns for the owner of `internal/core`

None blocking — `core.go` was not modified by this workstream.

1. **Resolved during the build.** I had flagged that `Envelope.Payload` being
   `any` makes `ContentHash` depend on the concrete Go type, so a payload
   marshalled once as a struct and once as a `map[string]any` hashes differently
   and produces spurious "changed" records on replay. `core.go` has since been
   updated by its owner with a `Payload` doc comment stating exactly that rule
   ("A source MUST use exactly one concrete payload type per dataset"). Nothing
   further needed; `records.Builder` already nudges callers that way.
2. `records` declares its own one-method `ObjectPutter` rather than depending on
   `core.ObjectStore`, so the package stays independent of the store
   implementations and a test double is three lines. `core.ObjectStore`
   satisfies it as-is; no change needed.

---

## Part-key collisions — a silent data-loss bug, found and fixed

`BatchWriter` named its parts `part-NNNN.jsonl.gz` where `NNNN` is a *per-writer*
counter starting at `0000`. Every parse job constructs its own `BatchWriter`, so
every job started at `part-0000`. Whenever two jobs wrote into one
`(source, dataset, dt=)` partition the second silently destroyed the first: an
object-store `Put` is an unconditional overwrite — correctly so, that is what
makes a replay idempotent — and neither store signals that a key already
existed.

Nothing in the return values could see it. Each writer's `Keys()` and `Count()`
described only its own work, so both jobs reported success and the run's total
was the sum of what was *emitted*, not what survived. That is why 164 tests
missed it: they all asserted on return values. A live `tceq.permitsearch` run
paginated across 12 pages, reported 2,232 records emitted, and left 32 on disk.

**The fix.** `BatchConfig.Discriminator` participates in the key:
`part-{disc}-NNNN.jsonl.gz`, or `part-NNNN.jsonl.gz` unchanged when empty, so
keys written before the field existed remain valid. Set it from
`records.DiscriminatorFromKey(artifactKey)` — 12 hex characters of the SHA-256
of the artifact key, validated by `ValidDiscriminator` against `[A-Za-z0-9_-]`
so it cannot carry a slash out of its partition or a dot into a forged
extension.

- **The artifact key is the discriminator's source because a parse job is
  defined by the artifact it reads.** Two jobs sharing a partition necessarily
  read different artifacts; the same job replayed necessarily reads the same
  one. So it separates exactly the writers that would collide while staying
  identical across replays.
- **A counter, timestamp, UUID or anything clock-derived would have been
  wrong**, and not subtly: a replay would land on a *new* key, orphaning the
  original part in the partition and double-counting every record in it. That
  converts silent loss into silent duplication. Determinism is the whole
  property.
- **Hive partitioning ignores filenames within a partition directory**, so
  Athena and Glue are unaffected — no schema change, no crawler re-run.
- **The stores were not changed and were not at fault.** This is a
  key-uniqueness bug. `Put` overwriting is correct and relied upon.

**What was actually losing data**, by inspection rather than assumption:

| Call site | Fan-out | Exposure |
| --- | --- | --- |
| `ferc` → `ownership_edge` | 4 dataset keys share one dataset, fetched in one pass | every run; ~270k rows, partially overlaid |
| `ferc` → `elibrary_document` | one job per docket prefix | every run; one prefix's whole hit list |
| `tceq.permitsearch` | one job per page | every run; 2,200 of 2,232 |
| `puct.docket` | one job per (control number, page) | every run; ~2,545 filings + agreements |
| `ercot` snapshot + diff | one job per edition | archive backfill; ~84 editions share `dt=2020-06-29` |
| `eia` | one job per release | backfill only; partition is the fetch date, not the report month |
| `tceq.nsr` | one job per unit ID | only with a multi-unit config or a windowed backfill |
| `txcomptroller` | one job per table, datasets distinct | not losing data; discriminated defensively |

The nastier failure mode is not plain loss. When two colliding jobs emit
*different numbers* of parts, the survivor's low-numbered parts overlay the
loser's and the loser's high-numbered parts remain, leaving a partition that is
a silent blend of two jobs' rows. FERC's `ownership_edge` — 23 parts of upstream
ownership against 5 of direct — was exactly that shape.

**Guarding it.** `TestBatchWriter_concurrentPartitionWritersDoNotOverwrite`
asserts on the **object store**, never on return values, because return values
were blind to the bug by construction. Verified to have teeth by reverting only
the key-participation of the discriminator, leaving everything else in place:
the test then fails with `store holds 1 objects [...part-0000.jsonl.gz], want 2
— one writer overwrote the other`.
`TestBatchWriter_replayIsByteIdenticalAndSameKeys` pins the other half — a
replay must produce the same key set and byte-identical objects — so a future
change to a clock- or counter-derived discriminator fails immediately.

**Two key-shape assertions had to move in lockstep** with `PartKey`, and are the
places to remember if the layout ever changes again: the regex in
`cmd/crawlctl/e2e_test.go` and its twin in `scripts/e2e_verify.py`. Both now
accept `part-([0-9a-f]{12}-)?NNNN.jsonl.gz`. `splitRecordKey` in
`cmd/crawlctl/stats.go` needed no change — it parses path elements, not the
filename — and now has a discriminated key in its test table to keep it that
way.

**Decisions made during review, with the reasoning:**

- **`ValidDiscriminator` rejects upper case**, though S3 would accept it. The
  local store's key space *is* the host filesystem's, and on a case-insensitive
  volume — APFS, NTFS, so most dev machines — `PageA` and `pagea` are two
  distinct S3 objects but one local file. That is the same silent overwrite the
  field exists to prevent, so the alphabet is `[a-z0-9_-]`, exactly what
  `DiscriminatorFromKey` produces.
- **`DiscriminatorFromKey` trims whitespace before hashing**, which costs a
  little injectivity — `"raw/x/a"` and `"raw/x/a "` are distinct S3 keys that
  map to one discriminator. Kept deliberately: determinism is the
  non-negotiable property, and an artifact key that arrives trimmed on one
  replay and untrimmed on the next would otherwise produce two different keys
  and orphan a part. An unreachable collision is the cheaper risk.
- **`TestDiscriminatorFromKey_matchesFrozenVectors` pins the derivation with
  literal expected values.** Determinism *within* a process was already tested
  and is not the property that matters; determinism *across releases* is. If a
  later edit changed the hash, the truncation length or the trimming, every
  part already on disk would be orphaned on its next replay and silently
  double-counted. Those literals are a data-layout contract, not a convenience.
- **Empty stays legal** rather than becoming an error, because the brief
  requires the old `part-NNNN` layout to remain valid. The residual risk is
  that an exported entry point reached with an empty `ArtifactKey` reverts to
  the buggy layout with no signal. Every production path loads its artifact
  before parsing, so the key is always present; `tceq.WriteLinked` is the one
  exported function that genuinely permits an empty key, and its
  `LinkOptions.ArtifactKey` doc now says what to set if it is ever wired to a
  per-page or per-unit job.
- **Proved the discriminated key can never be rejected by either store.** Both
  validators refuse empty/`.`/`..` path elements, control characters,
  backslashes, absolute paths and reserved suffixes; `[a-z0-9_-]{0,64}` can
  produce none of those, and the longest possible filename is 83 bytes against
  a 255-byte component limit and a 1024-byte key limit. A rejected key would be
  a hard production failure, so this is checked rather than assumed.

**One adjacent, pre-existing issue this fix does not address** (worth a ticket,
not a regression): `puct/daily.go` and `puct/docket.go` resolve `fetchedAt` as
`metaTime(meta, "fetched_at", deps.Clock.Now())`. That fallback feeds
`BatchConfig.Partition`, so an artifact whose metadata lacks `fetched_at` lands
in a different `dt=` on every replay — the exact non-determinism
`BatchConfig.Partition`'s doc warns against. The discriminator neither causes
nor masks it.

### Round two: the call sites were still unguarded

A mutation review of the first fix found something worth recording, because it
is the same failure mode as the original bug one level up. The `records`
package was well covered — sabotaging `DiscriminatorFromKey` to return a
constant failed two tests — but **every one of the eleven call sites could have
its `Discriminator:` argument reverted to `""` with the entire suite staying
green.** The bug lived at the call sites, and the call-site layer had no tests
at all. Passing tests in the package that was *fixed* said nothing about the
layer where the bug actually was.

Two things were done about it.

**Source-level collision tests, one per fan-out shape, each proven by
mutation.** Every one asserts on the object store, never on the returned
`core.Result` — a `Result` reports only its own writer's keys and count, so both
colliding jobs report success:

| Test | Reverting its call site produces |
| --- | --- |
| `tceq: TestParsePermitSearch_pagesOfOneQueryDoNotOverwriteEachOther` | 1 object, want 2 |
| `ferc: TestParse_ownershipExportsShareOneDatasetWithoutOverwriting` | 1 object, want 4 |
| `puct: TestDocketCrawler_twoDocketsInOnePartitionBothSurvive` | 1 object per dataset, want 2; 33 records survived of 66 |
| `puct: TestDailyCrawler_twoDailyPagesInOnePartitionBothSurvive` | as above |
| `tceq: TestParseNSR_twoUnitExportsInOnePartitionBothSurvive` | as above |
| `txcomptroller: TestParseBytes_twoExportsOfOneTableInOnePartitionBothSurvive` | as above |
| `tceq: TestWriteLinked_twoJoinsInOnePartitionBothSurvive` | as above |
| `eia: TestParseWorkbook_twoReleasesInOneFetchPartitionBothSurvive` | as above |
| `ercot: TestParseSnapshot_editionsSharingAPublishDateBothSurvive` | 1 object in each of 5 datasets, want 2; 79 records survived of 156 |

**The two e2e key-shape regexes were tightened rather than loosened.** They had
been changed to `part-([0-9a-f]{12}-)?\d{4}` — an *optional* group, which matches
both the fixed and the broken layout and therefore could not catch anything.
They now require the discriminator:
`part-[0-9a-f]{12}-\d{4}\.jsonl\.gz`. This is the only guard on
`ercot/diffjob.go`, and it is mutation-sensitive: reverting either ERCOT call
site fails `TestEndToEnd_ercotDropDirectory` with
`record key "…/part-0000.jsonl.gz" does not match the layout`. More important
than the ERCOT coverage, it is the backstop for the *next* source: if a twelfth
writer is added and forgets the field, the e2e says so without anyone having
remembered to write a collision test for it.

**`tceq.WriteLinked` now refuses an empty `LinkOptions.ArtifactKey`.** It was
the one place an empty discriminator was still reachable — the field was
documented "optional", `WriteLinked` has no production caller yet, and all four
of its tests exercised only the empty path. A comment asking future callers to
set it is not a guard. `linked_project` is a derived dataset with no single
source artifact, so there is no value the function could invent that is both
stable across replays and distinct per call; refusing is the only correct
option. Its four test call sites were updated to pass a key — they encoded the
collision-prone path, so they were rewritten rather than relaxed.

Three smaller things from the same review: `memStore.Put` in the records tests
read `failOn` outside its mutex, which becomes a real race now that two writers
sharing a partition is a tested configuration; `Keys()` is now asserted to name
the same discriminated objects the store holds, since it is what feeds
`core.Result.RecordKeys`; and the multi-part replay test now pins the four exact
part names rather than just the count, so a counter that reset per part or a
discriminator dropped after part 0 would be caught.
