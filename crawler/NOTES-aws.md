# AWS adapters, Lambda worker and Terraform — implementation notes

The AWS half of the seam. Implements `core.Queue` on SQS, `core.ObjectStore` on
S3 and `core.StateStore` on DynamoDB, plus the SQS-triggered worker and the
infrastructure to run it.

`internal/core/core.go` was not modified. Neither was `internal/queue/local`,
`internal/store/local`, `internal/state/sqlite`, `internal/fetch`,
`internal/parse`, `internal/registry` or anything under `internal/sources/`.
`go mod tidy` was not run.

| Package | Satisfies | Local counterpart |
|---|---|---|
| `internal/queue/sqs` | `core.Queue` | `internal/queue/local` |
| `internal/store/s3` | `core.ObjectStore` | `internal/store/local` |
| `internal/state/dynamodb` | `core.StateStore` | `internal/state/sqlite` |
| `cmd/lambda-worker` | SQS event → registry dispatch | `cmd/crawlctl` (not mine) |
| `deploy/` | Terraform | — |

## Status

```
go build ./... && go vet ./...                                    clean
go test -race ./internal/queue/sqs/... ./internal/store/s3/... \
               ./internal/state/dynamodb/... ./cmd/lambda-worker/...   passing
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -o /tmp/bootstrap ./cmd/lambda-worker   ok
terraform fmt -check && terraform validate   (in deploy/)          clean
```

Coverage: queue/sqs 91.4%, store/s3 96.5%, state/dynamodb 92.1%,
cmd/lambda-worker 84.6%. Every exported symbol is documented.

**No test makes a real AWS call.** Each package defines a narrow `API` interface
over the SDK client shape, with a compile-time assertion that the real client
satisfies it (`var _ API = (*sqs.Client)(nil)`), so an SDK signature change
breaks the build rather than the first deploy. Tests run against in-memory
fakes: no credentials, no LocalStack, no network, no sleeps.

## Parity checklist — item by item

Against the twenty-one points in `NOTES-adapters.md`.

| # | Requirement | Status |
|---|---|---|
| 1 | Key layout byte-identical, no slash normalisation | ✅ verified by test, not assumed |
| 2 | `meta` → S3 object metadata, no sidecar objects | ✅ **with two divergences, below** |
| 3 | `List` is a string prefix; sidecars and `.tmp` excluded | ✅ |
| 4 | `Exists` on a prefix is false | ✅ |
| 5 | Empty `meta` clears prior metadata | ✅ |
| 6 | No S3 equivalent of `ErrPrefixConflict` | ✅ **divergence, below** |
| 7 | `NoSuchKey` → a sentinel wrapping `fs.ErrNotExist` | ✅ |
| 8 | `ApproximateReceiveCount` → `Job.Attempt` | ✅ in both `Receive` and the Lambda handler |
| 9 | Priority ignored; one queue per priority/rate-limit domain | ✅ documented and wired in Terraform |
| 10 | No enqueue dedupe, and none emulated | ✅ deliberately absent |
| 11 | Handle lifetime | ✅ SQS receipt-handle semantics are the reference |
| 12 | `Extend(m, 0)` returns the job immediately | ✅ |
| 13 | Dead letters via redrive policy, `maxReceiveCount = 5` | ✅ in Terraform |
| 14 | `Receive`/`Delete` unused in AWS; `Enqueue`/`Extend` matter | ✅ |
| 15 | `Seen` atomic via conditional `PutItem` | ✅ with a contention test |
| 16 | `Unsee` is an unconditional `DeleteItem`; absence is fine | ✅ the fake *fails* if a condition is sent |
| 17 | TTL in unix seconds, compared explicitly | ✅ with a unit-error test |
| 18 | `ttl <= 0` omits the TTL attribute | ✅ |
| 19 | Checkpoints opaque; empty ≡ absent | ✅ |
| 20 | Zero `Validator.FetchedAt` filled from the clock | ✅ |
| 21 | Timestamps round-trip as UTC | ✅ |

## Divergences from the local implementations

Every one is deliberate. Where a divergence could bite, it is called out in the
package documentation too.

### 1. S3 metadata keys are case-folded to lowercase

`store/local` persists `meta` as a JSON sidecar and preserves case exactly. S3
user metadata travels as HTTP headers, which are case-insensitive and returned
lowercased whatever was sent. So:

```go
st.Put(ctx, key, r, map[string]string{"Source-URL": u})
st.Meta(ctx, key)
// local: {"Source-URL": u}
// S3:    {"source-url": u}
```

The adapter lowercases on write so the transformation is one predictable step
rather than a surprise, and rejects a map whose keys collide once lowercased
(`{"a":"1","A":"2"}`) instead of silently losing a value.

**Recommendation for source implementers:** use lowercase ASCII metadata keys
and the two adapters agree exactly.

### 2. S3 metadata values must be printable US-ASCII — and are rejected, not mangled

Keys must be valid HTTP header tokens; values must be printable US-ASCII. The
local sidecar has neither limit. Violations return `s3.ErrInvalidMetadata`
naming the offending key.

This is the one divergence in the *dangerous* direction: metadata that works
locally can fail in AWS, which is exactly the "passes on a laptop, fails in
production" shape the project rejected elsewhere (see the enqueue-dedupe
decision in `STATUS.md`). Two mitigations:

- Rejecting beats mangling. Percent-encoding on write and decoding on read would
  round-trip through this adapter but make the stored metadata disagree with a
  bucket populated by `aws s3 sync` from a local store, and would be unreadable
  in the console.
- `s3.NormaliseMeta(map[string]string) (map[string]string, error)` is exported
  so a local-side test can assert conformance with no AWS client involved. If a
  source starts writing rich metadata, call it from that source's tests.

### 3. `ErrPrefixConflict` has no S3 equivalent

S3 will hold `raw/a` and `raw/a/b` at once; a filesystem cannot. There is a test
asserting both halves of this — S3 accepts the pair, the local store returns
`local.ErrPrefixConflict`. **A key valid in S3 may be invalid locally, so the
local store is the stricter validator and the right place to catch the mistake.**

The S3 adapter does apply local's *syntactic* rules (no leading slash, no `.` or
`..` elements, no backslashes, no control characters, no trailing slash, ≤ 1024
bytes, no reserved `.tmp`/`.meta.json` suffixes), so anything it accepts is at
least syncable back down. `TestValidateKey_agreesWithTheLocalStore` checks that
against the real local store rather than against a restatement of its rules.
The prefix conflict is a property of the stored set, not of the key, so it
cannot be checked at all on the S3 side.

### 4. `Job.Priority` is ignored

No SQS equivalent. The AWS shape is one queue per priority class, which is also
how `docs/ARCHITECTURE.md` separates rate-limit domains — so it is the same
mechanism, wired in `deploy/`. The value still round-trips through the message
body unchanged, so a job that moves back to a local runner is unaltered.

### 5. No enqueue-time deduplication, and none emulated

`queue/local.Options.DedupeOnEnqueue` is a development convenience. Standard SQS
does not deduplicate, and per `STATUS.md` that is the deliberate reference
behaviour: a crawler whose `Handle` is not genuinely idempotent must fail
locally rather than only in production. The nearest AWS analogue — a FIFO queue
with content-based deduplication — brings ordering and throughput constraints
this system does not want.

`Enqueue` does derive missing IDs with `queue/local.DeriveID`, importing the
local package rather than re-deriving, so an ID is byte-identical on both sides.

### 6. DynamoDB TTL is unix **seconds**; SQLite stores nanoseconds

The conversion is in `expiryUnixSeconds`. Getting it wrong puts every expiry
about thirty years out and no dedupe marker is ever reaped — silently. There is
a test asserting the stored value equals `now.Add(ttl).Unix()`, that it is *not*
the `UnixNano()` value, and that it does not resolve past the year 2200.

Rounding is **up**, so a marker never expires earlier than requested. The
comparison instant (`:now`) is floored, for the same reason.

DynamoDB reaps expired items lazily, up to 48 hours late, so `Seen` compares
`expires_at` explicitly in its condition rather than treating absence as expiry.

`ttl <= 0` omits the attribute entirely rather than storing SQLite's
`math.MaxInt64` sentinel: an item with no TTL attribute is never reaped, and the
condition treats a missing `expires_at` as "not expired" — the same meaning.

One cosmetic divergence: SQLite saturates to "never" for a TTL past the year
2262, where its nanosecond representation runs out; DynamoDB has no such limit
and stores a genuine far-future expiry. Both mean permanent.

### 7. DynamoDB reads are strongly consistent

`GetValidator` and `GetCheckpoint` set `ConsistentRead: true`. An eventually
consistent read would let a worker see a stale validator and re-fetch an
artifact another worker already proved unchanged — something SQLite cannot do.
Costs two read units instead of one.

### 8. `Unsee` — inherited limitation, deliberately not "fixed"

A plain `DeleteItem` with **no** condition. Deleting an absent key is not an
error: `Unsee` runs on failure paths, and a cleanup that fails when there is
nothing to clean up turns one handled error into two. The DynamoDB fake in the
tests *returns an error* if a condition expression is ever attached, so a future
change in that direction fails loudly.

The limitation from `STATUS.md` is inherited unchanged: `Unsee(ctx, key)`
releases *the* claim on a key, not *the caller's* claim. If a worker's claim
lapses by TTL and another re-claims before the first calls `Unsee`, the release
discards the second worker's live claim. Fixing it needs a claim token
`core.StateStore.Unsee` has no parameter for — a `core.go` signature change, not
a divergent adapter. Keep dedupe TTLs comfortably longer than the job timeout.

### 9. Three record kinds share one DynamoDB table

Key prefixes `v#`, `s#`, `c#` on a single `pk` partition key. One table to
provision, one TTL configuration, one IAM resource ARN. Only dedupe markers
carry `expires_at`, so the table's TTL can never reap a validator or a
checkpoint. There is a test that a validator, a marker and a checkpoint with the
same name do not collide.

## SQS specifics

**Batch splitting** respects both limits: 10 entries per `SendMessageBatch`, and
256 KiB for the sum of the bodies in one call. Both are tested, the second
against the real constant as well as a lowered one.

**Oversized jobs are rejected explicitly**, before anything is sent, with
`sqs.ErrMessageTooLarge` naming the job, its source and its size — rather than
being left to fail as an opaque service-side `BatchRequestTooLong`. An oversized
job means a crawler is putting a payload in `Params` that belongs in the object
store, and the error says so.

**`Enqueue` is not atomic across batches.** Twenty-five jobs is three calls, and
a failure on the third leaves the first twenty queued. That is inherent to SQS
and is safe because every `Job.ID` is deterministic and every `Handle` is
required to be idempotent. Within a call, per-entry failures come back as
`*sqs.BatchSendError`, which names each failed job and exposes `Retryable()` —
a sender fault will fail identically on retry and needs a human.

**Undecodable messages** are skipped by `Receive` with a warning rather than
failing the whole call. They stay in flight, become visible again, and the
redrive policy retires them. That is why the redrive policy in `deploy/` is not
optional.

## The Lambda worker

### Partial batch failure

The handler returns `events.SQSEventResponse` naming only the messages that must
be redelivered. This requires `function_response_types =
["ReportBatchItemFailures"]` on the event-source mapping — it is set in
`deploy/lambda.tf`, and the two must stay together: Lambda silently ignores the
response otherwise, and one poison message then fails and redelivers a batch of
ten every time.

`Handle` never returns a non-nil error. Returning one marks the whole batch
failed and discards the per-message result just computed.

### Poison-message policy — `Classify`

Explicit and unit-tested rather than implicit at the call site, because getting
it wrong is expensive both ways.

| Disposition | Meaning | SQS effect |
|---|---|---|
| `Succeeded` | job completed | acknowledged by omission |
| `Retry` | may clear on its own | reported in `BatchItemFailures`; redrive retires it after 5 |
| `Dropped` | retrying cannot help | acknowledged anyway, logged at Error with the full body |

`Dropped` covers: an unknown source (`ErrUnknownSource` — the registry is fixed
at build time, so redelivery cannot help until a deploy changes the binary), an
undecodable body, anything wrapping `ErrPermanent`, `sqs.ErrInvalidJob`,
`sqs.ErrMessageTooLarge`, `s3.ErrInvalidKey`, `fetch.ErrInvalidRequest` and
`fetch.ErrRobotsDisallowed`.

`fetch.ErrRobotsDisallowed` being permanent is the load-bearing one: a
disallowed path is a decision by the site operator, and retrying it four more
times is precisely the behaviour that gets a crawler blocked.

Everything else retries, including `context.DeadlineExceeded` and
`fs.ErrNotExist` — a parse job whose artifact is missing usually means the fetch
that should have written it has not landed yet, and that does clear.

**A dropped message is gone.** It is logged at Error with the whole body, so the
record survives in CloudWatch Logs for `log_retention_days`. **A metric filter on
that log line is the alarm to wire up** — it is not wired here because alarm
routing is an operator decision.

### Deadline awareness

Before each message the handler checks how much invocation time remains. Once
that drops below `DEADLINE_MARGIN` it stops, re-enqueues everything it has not
started, acknowledges those messages and returns normally. Being killed at the
timeout instead discards the batch response, so even the messages that already
succeeded get redelivered.

Each job also runs under a context whose deadline is the invocation deadline
minus the margin, so a crawler blocked on a slow origin is cancelled in time to
be reported rather than terminated mid-write.

Two failure modes are handled:

- **Re-enqueue fails** → every remaining message is reported as a batch item
  failure instead. SQS redelivers them, which is what the re-enqueue was trying
  to arrange.
- **A job that always runs out of time** would loop forever, because a
  re-enqueue creates a new message whose `ApproximateReceiveCount` starts at 1
  and the redrive policy would never see it. A counter in
  `Job.Params["_requeue"]` survives the hop; past `MAX_REQUEUES` the job is
  handed back to SQS so its own delivery count — and therefore the redrive
  policy — takes over.

### Cold start

`bootstrap(getenv)` builds everything once: SDK configuration, the three service
clients, the S3/DynamoDB/SQS adapters, the queue router and the fetch client.
Building any of it per invocation would re-resolve credentials, re-open TLS
connections, and — worse — reset the politeness budget, because the per-host
rate limiters and the robots.txt cache live on the fetch client. One client per
process is a requirement of `internal/fetch`, not a preference.

Configuration failures exit non-zero at cold start with every problem listed at
once. Reporting one problem per restart turns four missing variables into four
deploy cycles.

### Queue routing

`Router` (a `core.Queue`) sends each job to the queue its source belongs on,
matching by exact source then by dotted prefix (`ercot` matches `ercot.gis`).
Without it, everything a worker enqueues goes back to the queue that invoked it,
and the one-queue-per-rate-limit-domain design is decorative: a discover job on
the ERCOT queue that fans out into fetches against another host would put that
host's work behind ERCOT's concurrency limit.

### Registering sources

`cmd/lambda-worker/main.go` has a commented import block for the source
packages. **A source that is not blank-imported is not registered, and the
worker drops its jobs as an unknown source.** Uncomment them as
`internal/sources/*` lands — that is the only change this binary needs.

They are left commented on purpose: three agents are actively building those
packages, and importing a package mid-edit would couple this binary's build (and
the arm64 cross-compile that must stay green) to their in-flight state. This is
the one deliberate loose end.

The same applies to the `discover_jobs` source names in `deploy/variables.tf`.
They track the registry as it stands — `ercot.gis`, `tceq.nsr`,
`tceq.permitsearch`, `puct.daily`, `puct.docket`, `eia.860m` — and FERC and
Texas Comptroller are omitted because their names are not final yet. **A
`discover_jobs` entry that names an unregistered source is dropped, logged at
Error, and never retried**, so re-check these against `registry.Names()` (which
the worker logs at cold start under `sources`) before the first scheduled run.

## Environment variables

| Variable | Required | Default | Meaning |
|---|---|---|---|
| `ARTIFACT_BUCKET` | yes | — | S3 bucket for `raw/`, `records/`, `manifest/` |
| `STATE_TABLE` | yes | — | DynamoDB state table |
| `QUEUE_URL` | yes | — | default queue for follow-on jobs |
| `CONTACT_EMAIL` | yes¹ | — | monitored address for the User-Agent |
| `CONTACT_URL` | no | project URL | project URL for the User-Agent |
| `USER_AGENT` | no | built from the two above | full override |
| `QUEUE_ROUTES` | no | none | `source=queue-url` pairs, comma-separated |
| `HOST_RATES` | no | 0.5 req/s per host | `host=rps[:burst]` pairs, comma-separated |
| `DEADLINE_MARGIN` | no | `20s` | invocation time held back for finishing cleanly |
| `MAX_REQUEUES` | no | `3` | deadline-driven re-enqueues before handing back to SQS |
| `LOG_LEVEL` | no | `info` | `debug`, `info`, `warn`, `error` |

¹ unless `USER_AGENT` is set. Either way the worker **refuses to start** on a
contact address that is empty, not an address, or on the RFC 2606 `.invalid`
TLD. Politeness here is a legal posture, not a courtesy: SEC EDGAR returns 403
without a declared contact, and at least one in-scope target
(`schedule.dcwpower.com`) disallows AI-crawler tokens by name.

## Terraform (`deploy/`)

`terraform fmt -check` and `terraform validate` are clean. **`terraform apply`
has not been run and no credentials were configured.**

| Resource | Notes |
|---|---|
| S3 bucket | versioning on, all public access blocked, ACLs disabled (`BucketOwnerEnforced`), SSE-S3 with a bucket key, `prevent_destroy` |
| S3 lifecycle | `raw/` → STANDARD_IA at 90d → GLACIER_IR at 365d; noncurrent versions expire at 90d; incomplete multipart uploads aborted at 7d |
| DynamoDB | on-demand, `pk` hash key, **TTL enabled on `expires_at`**, PITR on, `prevent_destroy` |
| SQS | one work queue + one DLQ per domain, `maxReceiveCount = 5`, `visibility_timeout = lambda_timeout × 6`, 20s long polling, redrive-allow policy so the DLQ can be redriven back |
| Lambda | `provided.al2023`, **`arm64`**, handler `bootstrap`, one function per domain |
| Event-source mapping | **`function_response_types = ["ReportBatchItemFailures"]`**, plus `scaling_config.maximum_concurrency` |
| EventBridge Scheduler | one schedule per (domain, discover job), targeting SQS directly with the job JSON as the message body |
| IAM | one role per domain worker; one per scheduler |

**Why one Lambda function per domain.** Reserved concurrency is a property of a
function, not of an event-source mapping. A single shared function could only be
throttled globally — which is the exact thing the one-queue-per-rate-limit-domain
design exists to avoid. All the functions run the same binary and differ only in
configuration. `reserved_concurrent_executions` *is* the politeness throttle: it
is the number that decides how hard a domain gets hit, whatever the backlog, and
it caps the blast radius of a runaway discovery fan-out.

**IAM least privilege.** No `dynamodb:Query` or `:Scan` — `state/dynamodb` only
ever addresses items by exact key. No `s3:DeleteObject` — `core.ObjectStore` has
no `Delete` and the archive is append-only. Logs are scoped to the function's own
log group. **Receive is scoped to a function's own queue; send is granted across
all queues**, which is what makes cross-domain fan-out work and is the one
deliberate widening.

**The visibility timeout is six times the function timeout.** Anything shorter
and SQS redelivers a message to a second worker while the first is still
processing it, turning at-least-once into reliably-twice.

The EventBridge schedules deliberately omit `id` from the job body, so the worker
derives the deterministic ID exactly as the local queue does — a scheduled job
and a hand-seeded one are the same job.

## Deploy runbook

### 1. Build

```bash
cd /Users/matt/projects/hackathon/energy-hackathon/crawler
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags='-s -w' \
    -o build/bootstrap ./cmd/lambda-worker
```

`CGO_ENABLED=0` is not optional: the runtime is `provided.al2023` on Graviton and
the binary must be static. It is also why `modernc.org/sqlite` was chosen over
`mattn/go-sqlite3` — a cgo dependency anywhere in the tree breaks this build.

Verify:

```bash
file build/bootstrap   # ELF 64-bit LSB executable, ARM aarch64, statically linked
```

### 2. Package

```bash
cd build && zip -j bootstrap.zip bootstrap && cd ..
```

The executable must be named exactly `bootstrap` at the root of the zip; that is
the custom-runtime contract. `-j` strips the directory prefix.

### 3. Apply

```bash
cd deploy
cp terraform.tfvars.example terraform.tfvars
$EDITOR terraform.tfvars          # contact_email is mandatory and has no default
terraform init
terraform plan  -out=tf.plan
terraform apply tf.plan
```

Expect roughly 40 resources for the four default domains. Note the outputs:
`bucket`, `state_table`, `queue_urls`, `dead_letter_queue_urls`,
`worker_function_names`, `log_groups`.

### 4. Seed

Either wait for the EventBridge schedules, or push a discover job by hand. `id`
is omitted deliberately — the worker derives it:

```bash
QUEUE_URL=$(terraform -chdir=deploy output -json queue_urls | jq -r .ercot)

aws sqs send-message \
  --queue-url "$QUEUE_URL" \
  --message-body '{"source":"ercot.gis","kind":"discover","params":{}}'
```

Watch it run:

```bash
aws logs tail "$(terraform -chdir=deploy output -json log_groups | jq -r .ercot)" --follow
```

### 5. Migrate existing local data (optional)

```bash
aws s3 sync ./data "s3://$(terraform -chdir=deploy output -raw bucket)" --exclude '*.tmp'
```

This is the whole migration — the key layout is identical, which is verified by
test rather than assumed. `./var` (the local queue spool and `state.db`) is
deliberately outside `./data` and must not be synced: SQS and DynamoDB replace
both.

Metadata sidecars (`*.meta.json`) do get uploaded by this command. That is
harmless — `store/s3.List` filters them — but objects synced this way carry their
metadata only in the sidecar, not as S3 object metadata, so `Meta` returns nil
for them. Artifacts written by the AWS worker carry it natively. If a parse job
ever needs provenance from a migrated artifact, re-fetch it rather than teaching
the S3 adapter to read sidecars.

### Rollback

```bash
aws lambda update-function-code \
  --function-name energy-crawler-prod-ercot-worker \
  --s3-bucket <artifact-bucket> --s3-key <previous>.zip
```

Or re-apply with the previous `lambda_zip_path`. Queues drain on their own; the
DLQ retains for 14 days and can be redriven with
`aws sqs start-message-move-task`.

## Operational notes

- **Alarm on `Approximate­NumberOfMessagesVisible` on each DLQ.** A job there
  needs a human by definition: retrying did not help.
- **Alarm on the dropped-message log line.** `lambda-worker: dropping` at Error
  level is the only record of a permanently-failed message.
- **The reserved concurrency numbers in `variables.tf` are the politeness dial.**
  Turning one up is the fastest way to get this crawler blocked by a state
  agency. Change `requests_per_second` first.
- Raw artifacts age into GLACIER_IR at 365 days. A parse replay against an
  archived object needs a restore first, which is minutes for Instant Retrieval —
  but the object is not readable by a Lambda that has not waited for it.

## Concerns about the contract

`internal/core/core.go` was not modified. Three observations, all minor and none
blocking:

1. **`Queue.Enqueue` cannot report partial success.** SQS's `SendMessageBatch`
   returns per-entry failures within an HTTP 200, and 25 jobs is three calls
   either way. The adapter surfaces the detail through `*sqs.BatchSendError`, but
   a caller holding a `core.Queue` sees only `error` and cannot tell which jobs
   were queued. Safe today only because `Handle` is required to be idempotent.

2. **`ObjectStore.Put` takes an `io.Reader` with no size.** Fine for S3, which
   streams with a trailing checksum. Any future adapter needing `Content-Length`
   up front would have to buffer.

3. **`Clock` has no `Sleep`/`After`** — already noted in `NOTES-adapters.md`. It
   bit here too: the deadline logic reads `ctx.Deadline()` and compares against
   `Clock.Now()`, which works and is testable with a fake clock, but the two
   sources of time have to be kept consistent by hand in the tests.

## Testing approach

Table-driven throughout, `t.Parallel()` where there is no shared state, `-race`
clean at `-count=2`.

Notable tests:

- `queue/sqs`: splitting at 10 and at a real 256 KiB payload; an oversized job
  rejected before anything is sent; `ApproximateReceiveCount` → `Attempt`
  including the absent/malformed cases; per-entry batch failures attributed back
  to jobs; `Extend` rounding and clamping; ID derivation matching
  `queue/local.DeriveID` exactly.
- `store/s3`: keys used verbatim; metadata case-folding; `NormaliseMeta`
  rejections; empty meta clearing; paginated `List` asserting both the key count
  and that continuation tokens actually advance; a truncated listing with no
  token failing rather than looping; **`ValidateKey` cross-checked against the
  real local store**; the prefix conflict demonstrated on both sides.
- `state/dynamodb`: TTL in seconds with an explicit "this is not nanoseconds"
  assertion; `Unsee` on an absent key; the fake rejecting any conditional delete;
  contention with 2, 10 and 50 concurrent claimants yielding exactly one winner —
  **plus a naive read-then-write implementation asserted to hand out more than
  one claim against the same fake**, so the contention test cannot quietly become
  vacuous (this mirrors `state/sqlite/seen_atomicity_test.go`).
- `cmd/lambda-worker`: a mixed batch reporting only its failures; unknown sources
  and undecodable bodies dropped rather than retried; `Classify` over sixteen
  cases; deadline-triggered deferral with re-enqueue; the requeue budget falling
  back to SQS redelivery; a failed re-enqueue falling back to SQS redelivery; the
  per-job context deadline leaving the margin.

The DynamoDB fake evaluates the condition expression by **exact string match**
and errors on anything else, so changing the adapter's condition breaks the
atomicity tests loudly instead of silently disabling them.
