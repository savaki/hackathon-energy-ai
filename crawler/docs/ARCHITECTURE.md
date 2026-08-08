# Energy Crawler — Architecture

Go crawlers that fetch US energy-project public data locally, in a layout that
transfers to AWS with `aws s3 sync` and no transformation step. Designed
queue-first: Lambda functions are the workers, SQS is the work list.

## Why queue-first

A single long-running scraper cannot use Lambda well: it hits the 15-minute
ceiling, retries lose all progress, and one slow host stalls every other source.
So work is split into three job kinds:

| Kind | Cost | Emits | Typical trigger |
|---|---|---|---|
| `discover` | cheap, seconds | many `fetch` jobs | EventBridge schedule |
| `fetch` | one artifact, verbatim to store | maybe `parse` jobs | SQS |
| `parse` | pure function over stored bytes | records | SQS |

Separating `fetch` from `parse` is the important one. Government sites are slow,
rate-limited and sometimes hostile; parsers are buggy. Capturing raw bytes first
means a parser fix is replayable against what we already hold, with zero
additional load on the source. It also means the raw capture is the audit trail
for every claim the product makes.

## The seam

`internal/core` defines interfaces only. It imports no AWS SDK and no storage
engine. Everything else plugs in behind it:

| Interface | Local | AWS |
|---|---|---|
| `Queue` | durable on-disk JSONL spool | SQS (push → Lambda) |
| `ObjectStore` | rooted filesystem | S3 |
| `StateStore` | SQLite (pure-Go driver, no cgo) | DynamoDB |
| `HTTPClient` | same implementation both sides | same |

`HTTPClient` is deliberately not swappable: politeness (rate limiting,
conditional requests, robots enforcement, User-Agent) must be impossible to
forget per-source, so it lives in one place and crawlers receive it injected.

## Object key layout — identical local and S3

```
raw/{source}/{dataset}/{yyyy}/{mm}/{dd}/{sha256[:12]}-{filename}
records/{source}/{dataset}/dt={yyyy-mm-dd}/part-{disc}-{nnnn}.jsonl.gz
manifest/{source}/{run_id}.json
```

`records/` uses Hive-style `dt=` partitioning so an AWS Glue crawler infers
partitions with no extra work and Athena can query it directly. `raw/` is
content-addressed by hash prefix, so re-fetching an unchanged artifact is a
no-op rather than a duplicate.

`{disc}` is 12 hex characters of the SHA-256 of the artifact key the parse job
read, and `{nnnn}` is that job's own part counter starting at `0000`. The
counter alone is not unique: a partition normally holds several parse jobs — a
paginated crawl fans out one job per page, and the four FERC ownership exports
all write `ownership_edge` — and without `{disc}` each of them would emit
`part-0000` and overwrite the last, silently, because an object-store `Put` is
an unconditional overwrite. The discriminator is derived from the artifact and
never from a counter, a timestamp or the clock, so a replayed job rewrites its
own parts in place and the replay stays idempotent. It is omitted (leaving
`part-{nnnn}.jsonl.gz`) only where a partition can hold just one writer.

Hive partitioning keys on the directory path and ignores filenames within it,
so `{disc}` is invisible to Glue and Athena and needs no schema or crawler
change.

Local root is `./data`, which means:

```bash
aws s3 sync ./data s3://energy-crawler-prod --exclude '*.tmp'
```

is the entire migration.

## Idempotency

Every `Job.ID` is a deterministic hash of source + kind + params. Every
`Envelope.RecordID` is a deterministic hash of source + dataset + natural key.
Re-running a job must upsert, never duplicate. `StateStore.Seen` is atomic
because two Lambdas will race on the same message — SQS standard queues are
at-least-once by design.

## Politeness and legal posture

Not optional, and not only ethics — several sources in scope actively block
automation, and one names AI crawlers explicitly.

- Descriptive `User-Agent` with contact email on every request. SEC EDGAR
  returns 403 without one.
- Per-host token bucket, conservative defaults.
- `If-None-Match` / `If-Modified-Since` on every repeat fetch; a `304` is a
  successful no-op and is recorded as `NotModified`, never silently dropped.
- `robots.txt` is fetched, cached and **enforced**. Fetching a disallowed path
  requires setting `Request.AllowRobotsDisallowed` explicitly at the call site,
  so it can never happen by accident and is greppable in review.
- Sources known to disallow our crawler class are marked in the source registry
  and excluded from default runs.

## Adding a source

1. Implement `core.Crawler` in `internal/sources/{name}/`.
2. Register it in the registry.
3. Nothing else changes — the CLI, the Lambda handler and the scheduler all
   resolve through the registry.

## Layout

```
cmd/crawlctl/       local CLI: seed, run, worker, sync, inspect
cmd/lambda-worker/  Lambda entrypoint (SQS event → registry dispatch)
internal/core/      interfaces only — the contract
internal/fetch/     polite HTTP client
internal/parse/     xlsx / CSV / pipe-delimited / HTML table / JSON-LD helpers
internal/queue/     local spool + SQS
internal/store/     local FS + S3
internal/state/     SQLite + DynamoDB
internal/sources/   one package per source
deploy/             Terraform
```

## Lambda specifics

- `provided.al2023`, `GOOS=linux GOARCH=arm64` (Graviton).
- Handler returns `SQSBatchResponse.BatchItemFailures` so one poison message
  does not fail the whole batch.
- Deadline-aware: if the remaining context time drops below a threshold
  mid-job, the worker re-enqueues the remainder rather than dying at the
  timeout.
- One queue per rate-limit domain, not one queue for everything — a slow host
  must not starve fast ones. Reserved concurrency per queue is the throttle.
