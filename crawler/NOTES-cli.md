# NOTES-cli — `cmd/crawlctl` and the shared source registry

Wave 3b. What was built, how to drive it, and the decisions that are not
obvious from the code.

**Scope of this wave:** `cmd/crawlctl` (the local CLI), `internal/sources/all`
(the shared registry construction both binaries use), the one-line source
wiring change in `cmd/lambda-worker/main.go`, and `make e2e`.

---

## 1. The shared registry — `internal/sources/all`

Both `cmd/crawlctl` and `cmd/lambda-worker` call `all.Register(reg, cfg)`. That
is the whole point: a source added there reaches the local CLI and the deployed
worker in the same commit, so "works locally, unknown source in production"
stops being reachable.

```go
reg, err := all.New(all.Config{})            // fresh registry
err := all.Register(registry.Default(), cfg) // or into the process registry
```

Eight crawlers, from six packages:

| Registry name | Constructor | robots | default run |
|---|---|---|---|
| `eia.860m` | `eia.New` | allowed | enabled |
| `ercot.gis` | `ercot.New` | **restricted** | **enabled** (see §3) |
| `ferc` | `ferc.New` | allowed | enabled |
| `puct.daily` | `puct.NewDailyFilings` | allowed | enabled |
| `puct.docket` | `puct.NewDocket` | allowed | enabled |
| `tceq.nsr` | `tceq.NewNSR` | **restricted** | **excluded** |
| `tceq.permitsearch` | `tceq.NewPermitSearch` | allowed | enabled |
| `txcomptroller` | `txcomptroller.New` | allowed | enabled |

`all.Config`:

| Field | Source | Meaning |
|---|---|---|
| `ERCOTDropDir` | `--drop-dir`, `ERCOT_DROP_DIR` | where a human drops monthly GIS workbooks |
| `FERCAPIKey` | `FERC_API_KEY` (`all.EnvFERCAPIKey`) | without it FERC discovery works and every fetch fails with `ferc.ErrAPIKeyRequired` |
| `FERCDownloadPathTemplate` | — | the default download route is a best guess; correctable in config once a key exists |
| `AllowRobotsDisallowed` | **no CLI flag** | see §3 |

### The optional robots interface

`core.Crawler` has no way to declare a compliance posture and `core` is frozen,
so `internal/sources/all` defines the optional interface and type-asserts it:

```go
type RobotsReporter interface{ RobotsRestricted() bool }

func IsRobotsRestricted(c core.Crawler) bool {
        r, ok := c.(RobotsReporter)
        return ok && r.RobotsRestricted()
}
```

A crawler that does not implement it is unrestricted — the right default for
the six hosts that serve no exclusion, and it means adding a source never
silently acquires a restriction.

`all.Describe(c)` turns that into a `Descriptor{Name, Restricted,
DefaultEnabled, Note}`. `DefaultEnabled` is `!Restricted` with one documented
exception (§3).

---

## 2. Command reference

Global flags. They work **before or after** the subcommand — the root FlagSet
parses first and its values become the subcommand's defaults.

| Flag | Default | Meaning |
|---|---|---|
| `--data-dir` | `./data` | object-store root; **the only directory `sync` uploads** |
| `--queue-dir` | `./var/queue` | local queue spool |
| `--state-db` | `./var/state.db` | SQLite state store |
| `--drop-dir` | `./drop/ercot` | ERCOT drop directory |
| `--backend` | `local` | `local` or `aws` |
| `--user-agent` | from env | HTTP User-Agent; must carry a real contact address |
| `--log-level` | `info` | `debug`, `info`, `warn`, `error` |
| `--json` | off | machine-readable output on stdout (logs stay on stderr) |

Environment, deliberately the same names `cmd/lambda-worker` uses:
`ARTIFACT_BUCKET`, `STATE_TABLE`, `QUEUE_URL` (required for `--backend=aws`),
`USER_AGENT` / `CONTACT_EMAIL` / `CONTACT_URL`, `FERC_API_KEY`,
`ERCOT_DROP_DIR`.

### `crawlctl sources`

Lists every registered crawler with its robots posture, whether a default run
includes it, and how many seed jobs it contributes. Needs no backend — it works
before any directory exists and with no AWS credentials.

```
SOURCE             ROBOTS      DEFAULT RUN  SEEDS
ercot.gis          restricted  enabled      1
tceq.nsr           restricted  excluded     1
...
Notes:
  ercot.gis
    robots-restricted endpoints, but the DEFAULT ingest mode is the local drop
    directory ./drop/ercot, which contacts no ERCOT host …
```

### `crawlctl seed [--source=X] [--include-restricted] [--dry-run]`

Enqueues each selected source's seed jobs — the local equivalent of the
EventBridge schedules. `--dry-run` prints the plan and writes nothing at all,
not even a spool directory.

### `crawlctl run [--source=X] [--workers=N] [--max-jobs=N] [--grace=D] [--include-restricted]`

Drains the queue with a worker pool until it is empty or `--max-jobs` is hit.
The local equivalent of Lambda consuming SQS.

- Follow-on jobs are enqueued **before** the parent is acknowledged. The other
  order can lose a whole fan-out: ack, crash, and the discovery that produced a
  hundred fetch jobs is gone.
- A failed job is **not** acknowledged. Its lease expires, the queue redelivers
  it, and it dead-letters after `MaxAttempts` — the same at-least-once
  behaviour SQS gives the Lambda worker. `run` exits non-zero when anything
  failed.
- `--source=X` does not discard other sources' jobs. They are held under their
  lease for the run and released the moment it ends, so the next run sees them
  immediately rather than waiting out a visibility timeout.
- Exit codes: `0` success, `1` run failure, `2` usage error.

**SIGINT.** The dispatcher stops leasing new work; jobs already in flight keep a
context derived with `context.WithoutCancel` and get up to `--grace` (default
20s) to finish and be acknowledged, so a fetch that already hit a government
site is not thrown away. Past the grace period their context is cancelled; the
lease then expires and the queue redelivers, which is exactly what a worker
crash looks like. That is why the grace default is shorter than the queue's 30s
visibility timeout. A **second** interrupt kills the process — `run` restores
the default signal disposition once shutdown starts, because
`signal.NotifyContext` otherwise swallows every signal after the first.

### `crawlctl ls --prefix=P [--limit=N]` / `crawlctl inspect --key=K [--limit=N] [--raw]`

`ls` takes a **string** prefix, matching S3 semantics on both backends.

`inspect` decodes a `.jsonl.gz` record part into envelopes, shows a textual
object as text, and refuses to spray a binary artifact at a terminal — `--raw`
streams the bytes verbatim instead. Object metadata is printed when available;
an artifact migrated by `aws s3 sync` carries its metadata only in a sidecar the
S3 adapter does not read, so a missing map is a known state, not a fault.

### `crawlctl stats [--count-records=false]`

Queue depth, dead-letter count (with a per-source breakdown), artifacts under
`raw/`, and records emitted per source/dataset.

Record counts are exact: every part is decoded. `--count-records=false` reports
part counts only, which is much faster on a large store. On `--backend=aws` the
queue section reports **unavailable with a reason** rather than zeros — depth is
a CloudWatch metric and dead letters are a separate queue, neither of which
`core.Queue` exposes, and printing zeros there would be a lie shaped like data.

### `crawlctl sync --bucket=B [--dry-run]`

Prints or runs:

```
aws s3 sync ./data s3://B --exclude '*.tmp'
```

It shells out rather than reimplementing sync: the AWS CLI already does parallel
transfer, multipart upload, resume and change detection. If `aws` is not on
PATH, `sync` says so by name and prints the command to run elsewhere, rather
than surfacing an opaque exec failure. `--dry-run` works with no AWS CLI
installed at all — printing the command is most of its purpose.

Only `--data-dir` is synced. `./var` (queue spool, state DB) and `./drop`
(operator input) sit outside it on purpose.

---

## 3. Robots-restricted sources — the rule as implemented

Two sources declare a restriction. They are treated differently, and the
difference is the single most important thing in this wave.

**`tceq.nsr` — restricted, excluded from default runs.**
`www2.tceq.texas.gov` serves `User-agent: * / Disallow: /` and there is no
alternative acquisition path. `seed` and `run` skip it unless the operator
passes **both** `--include-restricted` **and** `--source=tceq.nsr`. Either half
alone leaves it out — with a message naming the missing half.

**`ercot.gis` — restricted, but enabled by default.**
`(*ercot.Crawler).RobotsRestricted()` returns `true` unconditionally because it
describes ERCOT's robots.txt, not this crawler's behaviour. Its **default**
ingest mode is the local drop directory, which contacts no ERCOT host and is
therefore compliant; only the network fetch mode is gated, and that fails at
*construction*, not at first fetch. Excluding ERCOT from default runs would
disable a compliant path for a restriction that path never triggers. So it is
restricted **and** default-enabled, `sources` shows both facts, and the
descriptor carries a note explaining why.

**Nothing is skipped quietly.** Every skip prints to stderr, naming the source
and the exact flags that would include it. A silent skip is indistinguishable
from a source that had no new work, and this project treats that ambiguity as a
defect. The same rule applies inside `run`: jobs left in the queue are reported
while the run is happening, not only in the summary.

**Deliberately including one is also announced** — a warning naming the source
and its compliance note, so the decision appears in the run's own transcript.

### The override is not a CLI flag

`all.Config.AllowRobotsDisallowed` is the single greppable call site for
actually overriding a publisher's exclusion, and **no `crawlctl` flag sets it**
(there is a test asserting that). Clearing one of these exclusions is written
authorisation or a bulk-data agreement with the publisher, not a command-line
argument; an override has to survive code review. Naming a source that is not
robots-restricted is a configuration error, so a stale entry cannot linger after
a publisher relaxes its rules.

`--include-restricted` only lifts *crawlctl's own* skip. Running `tceq.nsr` that
way still fails at the fetch leg with `tceq.ErrRobotsRestricted`, before any
request is made — which is the correct, loud outcome.

---

## 4. The e2e runbook

```bash
make e2e            # offline, ~2s, writes to ./.e2e
E2E_KEEP=1 make e2e # keep the workspace to poke at
make e2e-test       # the same proof as a Go test, for CI
```

`scripts/e2e.sh` + `scripts/e2e_verify.py`. It:

1. builds `crawlctl` with `CGO_ENABLED=0`;
2. stages the two committed real ERCOT editions into a drop directory as
   `GIS_Report_Jun2026.xlsx` and `GIS_Report_July2026.xlsx` — the names matter,
   because the report month is parsed out of the FriendlyName and the publish
   date is derived deterministically from it, never from mtime;
3. `seed` → `run`;
4. asserts: 6 jobs ran (1 discover + 2 fetch + 2 snapshot parse + **1 diff**),
   no failures, every key matches
   `records/{source}/{dataset}/dt=YYYY-MM-DD/part-{disc}-NNNN.jsonl.gz`, the
   `gis_change` dataset exists and is non-empty, it diffed 2026-06 → 2026-07,
   and every provenance field on a change record is populated;
5. re-runs `seed` and `run` and asserts the key set is **identical** —
   idempotency, not just success;
6. asserts `tceq.nsr` is skipped, loudly, with the remedy named;
7. prints the `aws s3 sync` command and a `stats` summary.

**No network.** ERCOT's drop path never touches `deps.HTTP` — discovery reads a
directory, fetch reads a file. Everything downstream (parse, diff, record
emission) is the same code the deployed worker runs.

Current output: 195 records across 6 datasets, of which **39 are month-over-month
changes** (`appeared`, `capacity_revision`, `cod_slip`, `field_change`,
`milestone_reached`, `status_advance`, `vanished`).

---

## 5. Decisions worth knowing

- **`--source` holds rather than returns ineligible jobs.** Returning them
  immediately makes them visible again at once and the dispatcher leases them
  forever. Holding keeps their leases for the run and releases them all at the
  end, on a context derived with `context.WithoutCancel` so a grace-period
  cancellation cannot strand them.
- **`--max-jobs` parks the rest of its batch.** Messages leased in the batch
  where the limit landed are handed straight back, not left invisible until
  their lease lapses.
- **One `fetch.Client` per process**, as `internal/fetch` requires: it owns the
  per-host token buckets and the robots.txt cache, so two clients would mean two
  politeness budgets against one origin.
- **The `.invalid` User-Agent is a warning, not a refusal.** The Lambda worker
  refuses to start without a contact address; `crawlctl` warns, and only on the
  commands that can make requests. Refusing to run `inspect` because no contact
  address is configured would be theatre — and `make e2e` must work offline
  with no configuration at all.
- **`--json` output is one document on stdout; logs go to stderr.** So
  `crawlctl --json stats | jq` works without stream handling.

## 6. Known gaps

- `--backend=aws` is wired and compiles but has not been exercised against real
  AWS — no deployment exists yet. `stats` deliberately reports its queue section
  as unavailable there.
- `run --source=X` on the AWS backend releases ineligible messages with
  `ChangeMessageVisibility(0)`, which is correct but noisier than the local
  spool; with one queue per rate-limit domain in production the filter is mostly
  redundant anyway.
- `stats` decodes every record part to count envelopes. Exact, and fine at the
  current scale; `--count-records=false` is the escape hatch on a large store.
- Nothing consumes `ercot.SummarizeCODSlips` yet — the COD-slip summary the
  ERCOT author exposed for the CLI would make a good `crawlctl report`.
