# STATUS

Go crawlers for US energy-project public data. Local-first, queue-native,
Lambda workers. A cold session should be able to resume from this file.

**Project root:** `/Users/matt/projects/hackathon/energy-hackathon/crawler`
**Go:** 1.25.3 · **Module:** `github.com/matt/energy-crawler` · git initialised, no remote

## Read first

| File | What it is |
|---|---|
| `internal/core/core.go` | The contract. Interfaces only, no AWS, no storage engine. **Do not edit while parallel agents are running.** |
| `docs/ARCHITECTURE.md` | Why it's shaped this way — queue-first, local↔AWS seam, key layout |
| `docs/SOURCES.md` | Field-level spec per source: verified endpoints, exact columns, quirks, compliance |
| `NOTES-cli.md` | `crawlctl` command reference, the robots-exclusion rule as implemented, and the e2e runbook |

## Design in one paragraph

Work splits into `discover` → `fetch` → `parse` jobs so Lambda workers consume a
queue instead of one process walking a site serially. `fetch` writes raw bytes
verbatim before anything parses them, so a parser bug is replayable without
re-hitting a government site. Local and AWS differ only behind four interfaces
(`Queue`, `ObjectStore`, `StateStore`, `HTTPClient`); the object key layout is
identical both sides so `aws s3 sync ./data s3://bucket` is the whole migration.

## Progress

| Wave | Scope | State |
|---|---|---|
| 0 | Scaffold, `go.mod`, deps pinned, core contract, architecture + source docs | ✅ Done |
| 1a | `internal/store/local`, `queue/local`, `state/sqlite`, `registry`, `clock`, `logging` | ✅ Done — race-clean. See `NOTES-adapters.md` |
| 1b | `internal/fetch` — polite HTTP (rate limit, retry, conditional, robots, UA) | ✅ Done — 93.5% cov, race-clean. See `NOTES-fetch.md` |
| 1c | `internal/parse` — xlsx / delimited / htmltable / jsonld / records | ✅ Done. See `NOTES-parse.md` |
| 2a | `internal/sources/ercot` — drop-dir ingest + **month-over-month diffing** | ✅ Done — 87.2% cov. See `NOTES-ercot.md` |
| 2b | `internal/sources/tceq` + `puct` | ✅ Done — 88.3% / 87.5% cov. See `NOTES-tx.md` |
| 2c | `internal/sources/ferc` + `txcomptroller` + `eia` | ✅ Done — 88.2% / 81.5% / 85.2% cov. See `NOTES-federal.md`. **FERC fixtures are synthesised, not captured** — `api.data.ferc.gov` needs a free key |
| 3a | AWS adapters (SQS/S3/DynamoDB), `cmd/lambda-worker`, Terraform | ✅ Done — 84.6–96.5% cov, race-clean; arm64 ELF artifact builds; `terraform validate` passes. See `NOTES-aws.md` |
| 3b | `cmd/crawlctl` CLI + `internal/sources/all` + end-to-end local run + S3 sync | ✅ Done — 73.4% / 95.8% cov, race-clean. `make e2e` passes offline. See `NOTES-cli.md` |
| 2d | `internal/sources/conferences` — **Track 2**: `conferences.gastech` + `conferences.clarion` + `conferences.dcw` | ✅ Done — 82.6% cov, race-clean. 18 live requests, fixtures captured. See `NOTES-conferences.md` |

Wave 1 agents each write `NOTES-adapters.md` / `NOTES-fetch.md` / `NOTES-parse.md`
at the repo root on completion — read those before starting Wave 2.

**All eleven crawlers are wired.** `internal/sources/all.Register` constructs
and registers every source, and BOTH `cmd/crawlctl` and `cmd/lambda-worker` call
it, so the local CLI and the deployed worker cannot drift. Registered names:
`conferences.clarion`, `conferences.dcw`, `conferences.gastech`, `eia.860m`,
`ercot.gis`, `ferc`, `puct.daily`, `puct.docket`, `tceq.nsr`,
`tceq.permitsearch`, `txcomptroller`.

Two are excluded from default runs: `tceq.nsr` and `conferences.dcw`.

## Decisions taken without asking

Recorded so they can be reversed deliberately rather than rediscovered.

- **Raw capture is separate from parsing.** Costs a storage round-trip; buys
  replayable parsers and an audit trail for every product claim.
- **`modernc.org/sqlite`, not `mattn/go-sqlite3`.** Pure Go, no cgo, so the same
  source cross-compiles to Lambda arm64 without a build container.
- **arm64 / Graviton, `provided.al2023`.** Cheaper per invocation.
- **robots.txt is enforced, not advisory.** Fetching a disallowed path needs an
  explicit per-call flag, so it is greppable in review. Driven by a real finding:
  `schedule.dcwpower.com` disallows `ClaudeBot` by name.
- **One queue per rate-limit domain**, not one global queue — a slow host must
  not starve fast ones; reserved concurrency per queue is the throttle.
- **Deps pre-pinned via a build-tagged `internal/deps.go`.** Parallel agents were
  racing on `go.mod`; agents are instructed not to run `go mod tidy`. Remove that
  file and tidy once all waves are merged.

- **Local queue does NOT dedupe on enqueue** (`DedupeOnEnqueue`, default false),
  matching standard SQS. Overruled the implementer's default: if local collapses
  duplicates, a crawler whose `Handle` is not genuinely idempotent passes every
  local test and fails only in production, where at-least-once delivery is
  guaranteed rather than incidental.
- **`ObjectStore.Meta` and `StateStore.Unsee` added to the contract** after the
  adapters implementer showed metadata was write-only and that `Seen` marks work
  done *before* it is done, so a mark-then-fail silently lost a record.

- **One Lambda function per rate-limit domain, not one shared function.**
  Reserved concurrency is a per-function setting, so a single shared worker
  could only be throttled globally — which would make the per-domain queue
  design decorative. Paired with a `Router` that sends follow-on jobs to the
  owning domain's queue.
- **`robots.txt` blocks three of the highest-value sources** (ERCOT
  `/misapp` + `/misdownload`, TCEQ `www2` and `www15` blanket). Crawlers are
  built in full but disabled by default; ERCOT's default ingest is a local drop
  directory fed by a monthly human download. See the compliance matrix at the
  top of `docs/SOURCES.md`. (TCEQ Central Registry, `www15`, is documented as
  blocked but has **no crawler** — it was never implemented.)

- **The robots posture is an optional interface in `internal/sources/all`, not
  in `core`.** `core.Crawler` has no method for it and `core` is frozen, so
  `all.RobotsReporter` (`RobotsRestricted() bool`) is type-asserted at the
  wiring layer. Putting it in `core` would oblige every implementation to answer
  a question most of them have no opinion about.
- **ERCOT is robots-restricted AND enabled by default.** The two are not the
  same question. `RobotsRestricted()` describes ERCOT's robots.txt; the
  crawler's *default* mode is drop-directory ingest, which contacts no ERCOT
  host. Excluding it would disable a compliant path for a restriction that path
  never triggers. Only `tceq.nsr` — restricted with no alternative acquisition
  route — is excluded from default runs.
- **`conferences.dcw` has NO robots override, and that is the point.** Every
  other restriction in this repo is a blanket `User-agent: * / Disallow: /`
  that a bulk-data agreement or written authorisation could legitimately lift,
  so `all.Config.AllowRobotsDisallowed` exists for them.
  `schedule.dcwpower.com` instead names nine crawler tokens individually,
  `ClaudeBot` among them. There is no version of "we decided to override it"
  that is not simply ignoring what the publisher said, so the config field
  rejects the name and a test fails if an override-shaped field ever appears on
  `conferences.DCWConfig`. The site's public full-schedule CSV export is
  exactly the temptation being declined.
- **Conference speaker records are personal data, and contact fields are not
  emitted.** `email`, `phone`, `mobile`, `fax`, `poBox`, `postCode`, `city`,
  `state` and `street` were null in **100% of 1,647 speaker rows** measured
  across five Gastech-family events. They are not declared on the wire struct
  at all, so a publisher that starts populating them cannot leak them into a
  record without a deliberate edit. Bios and LinkedIn URLs *are* emitted, with
  mandatory provenance on every row; the legitimate-interest reasoning is in
  the package documentation.
- **Session times carry a `time_basis` field.** Gastech publishes zone-less
  local wall-clock strings and no venue; Clarion publishes real UTC instants.
  Both land in one pair of `time.Time` fields, and the record says which it is
  rather than silently making a Milan 09:00 compare equal to 09:00Z.
- **Overriding a robots exclusion is not a CLI flag.** It is
  `all.Config.AllowRobotsDisallowed`, a single greppable call site, and a test
  asserts no `crawlctl` flag can set it. `--include-restricted` only lifts
  crawlctl's own skip; the crawler still refuses the fetch. Clearing an
  exclusion is written authorisation from the publisher, not an argument.

## ⚠ Before first deploy

1. ~~**Uncomment the source blank-imports in `cmd/lambda-worker/main.go`.**~~
   ✅ **Done in Wave 3b.** Replaced with a call to the shared registry function
   rather than blank imports: no source package self-registers from `init`, so
   blank imports would have registered nothing. `bootstrap` now calls
   `sourcesall.Register(registry.Default(), …)` at cold start, before any AWS
   client is built. The arm64 cross-compile is still green with all
   eleven sources linked in.
2. ~~Delete the build-tagged `internal/deps.go` and run a real `go mod tidy`.~~
   ✅ **Done** after all agents finished. Full gate re-run green afterwards:
   build, vet, all tests, arm64 artifact.
3. Set a genuine contact address in the fetch User-Agent (the default is a
   `.invalid` placeholder). SEC EDGAR 403s without one. **Still outstanding**,
   but no longer silent: `crawlctl run` warns on stderr when the resolved
   User-Agent carries a `.invalid` or missing contact address, and the Lambda
   worker already refuses to start without one. Set `CONTACT_EMAIL`, or
   `--user-agent` locally.
4. ~~`deploy/variables.tf` `discover_jobs` omits `ferc` and `txcomptroller` and
   includes `tceq.nsr`.~~ ✅ **Fixed.** `tceq.nsr` removed from the schedule (a
   blanket `Disallow: /` means every scheduled discover would fail with
   `ErrRobotsRestricted` — a permanent alarm, not a transient one); `ferc` and
   `txcomptroller` added to the federal domain; the FERC rate-limit host
   corrected from the Cloudflare-blocked `www.ferc.gov` to `data.ferc.gov` /
   `api.data.ferc.gov`. All 7 scheduled names now match registered crawler
   names exactly; `terraform validate` passes.
5. **Add `conferences.gastech` and `conferences.clarion` to
   `deploy/variables.tf` `discover_jobs`**, weekly. `conferences.dcw` must NOT
   be scheduled — a permanent refusal on a timer is a permanent alarm, the same
   reason `tceq.nsr` was removed from the schedule. Clarion wants its own
   rate-limit domain: its fan-out is ~240 page fetches per site against four
   sites, two orders of magnitude larger than Gastech's five requests.
6. **Set `FERC_API_KEY`.** Every `api.data.ferc.gov/v1/` path returns
   `403 API_KEY_MISSING` without one, so FERC discover will fail loudly by
   design. The key is free. Until then FERC is the one source whose fixtures are
   synthesised rather than captured — re-verify its column names first.

## Disclosure

Before the robots ruling reached it, the ERCOT implementer set
`AllowRobotsDisallowed: true` and made **6 live requests** to disallowed ERCOT
endpoints (1 archive listing, 5 workbook downloads) to verify the spec and
capture fixtures. It disclosed this when asked. The shipped default is now
compliant — `RobotsRestricted()` returns true unconditionally, drop-directory
ingest is the default, and network mode fails at *construction* without an
explicit override. The three workbook fixtures in `testdata/` originate from
those requests; provenance is labelled in `NOTES-ercot.md` §1.

**Wave 2d (conferences), for contrast:** 18 live content requests, all through
`internal/fetch` with robots enforced and no override anywhere. The two
disallowed hosts — `tcagenda2023.s.cmshelp.dk` and `schedule.dcwpower.com` —
were refused by the fetch layer before a request went out, and neither was
retried under a different user-agent. Every fixture in
`internal/sources/conferences/testdata/` originates from the permitted 18.

## Known open questions

- **`Unsee` releases *the* claim on a key, not *the caller's* claim.** If a
  worker's claim lapses by TTL and another re-claims before the first calls
  `Unsee`, the release discards the second worker's live claim. Not fixable in
  an adapter — `Unsee(ctx, key) error` has no parameter for a claim token. In
  practice the window requires an error path slower than the whole TTL, so
  keeping dedupe TTLs longer than the job timeout closes it. Revisit if that
  ever stops being true; the DynamoDB adapter inherits the same property and
  must NOT "fix" it with a conditional delete (absence must stay non-fatal).

- Do intra-ERCOT-only sellers appear in FERC MBR at all? Determines how much of
  the Texas corporate graph MBR covers. Flag records rather than assuming.
- EPA CAMD field names unretrieved — possibly the only free *explicit*
  plant→parent map.
- ERCOT publishes **no per-project large-load data**; data-center identification
  must be inferred by co-location, and should be labelled as a correlation.
- **`conferences.clarion` is verified live for POWERGEN and DISTRIBUTECH only.**
  DTECH and Infocast are configured on the strength of the shared CMS and their
  robots.txt-declared sitemap; neither was fetched. They carry no `Verified`
  date, so a run that returns nothing for them is a configuration question, not
  a bug.
- **ADIPEC's agenda slug resolves but serves 7 sessions**, for an event that is
  far larger. Either the slug is wrong or the API only holds a fragment.

## Verification commands

```bash
cd /Users/matt/projects/hackathon/energy-hackathon/crawler

make check        # go build ./... && go vet ./... && go test ./...
make race         # go test -race ./...
make lambda       # CGO_ENABLED=0 GOOS=linux GOARCH=arm64 → bin/bootstrap (arm64 ELF)
make e2e          # offline end-to-end: seed → run → assert records on disk → summary
make e2e-test     # the same proof as a Go test, for CI
```

Or by hand:

```bash
go build ./... && go vet ./... && go test ./... && go test -race ./internal/...
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -o /tmp/bootstrap ./cmd/lambda-worker
./scripts/e2e.sh
```

## First local run

```bash
go build -o bin/crawlctl ./cmd/crawlctl
bin/crawlctl sources                        # what exists, and what a default run includes
mkdir -p drop/ercot                         # then drop a monthly GIS workbook in it
bin/crawlctl seed --source=ercot.gis
bin/crawlctl run  --source=ercot.gis --workers=4
bin/crawlctl stats
bin/crawlctl sync --bucket=energy-crawler-prod --dry-run
```

`./data` is the object store (the only thing `sync` uploads); `./var` holds the
queue spool and `state.db`; `./drop` is operator input. The last two are
deliberately outside `./data`.
