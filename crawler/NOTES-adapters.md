# Local adapters — implementation notes

Implements the local side of every seam in `internal/core`: object store, queue,
state store, registry, clock and logging.

`internal/core/core.go` was not modified by this work. Two of the concerns
raised from here were subsequently adopted into the contract by the coordinator
— `ObjectStore.Meta` and `StateStore.Unsee` — and both are implemented and
tested below.

| Package | Satisfies | AWS counterpart |
|---|---|---|
| `internal/store/local` | `core.ObjectStore` | S3 |
| `internal/queue/local` | `core.Queue` | SQS |
| `internal/state/sqlite` | `core.StateStore` | DynamoDB |
| `internal/registry` | `core.Registry` | same (process-local) |
| `internal/clock` | `core.Clock` | same |
| `internal/logging` | `core.Logger` | same |

Status: `go build ./...`, `go vet`, and `go test -race` all clean; every
exported symbol is documented; the whole set cross-compiles with
`CGO_ENABLED=0 GOOS=linux GOARCH=arm64`.

## Default paths

| Path | Contents | Why |
|---|---|---|
| `./data` | artifacts and records | the `aws s3 sync` source, per ARCHITECTURE.md |
| `./var/queue` | job spool + dead letters | **deliberately outside `./data`** |
| `./var/state.db` | SQLite state | **deliberately outside `./data`** |

Local runtime state must not live under `./data`, or `aws s3 sync ./data` would
upload the work queue into the artifact bucket. SQS and DynamoDB replace both in
AWS.

## Design decisions

**Path traversal is rejected, never sanitised.** `store/local` refuses keys that
are absolute, contain `.`/`..` elements, contain backslashes or control
characters, have empty path elements, or end in the reserved `.tmp` /
`.meta.json` suffixes. Rewriting a bad key into a safe one would mean the key a
crawler wrote is not the key it reads back, and S3 would then disagree with the
local store about where an artifact lives. Defence in depth: all file access
goes through `os.Root` (Go 1.24+), so even a validation bypass cannot resolve
outside the root — there is a test planting a symlink to prove it.

**Atomic writes everywhere.** Both the object store and the queue spool write to
`<name>.<random>.tmp`, fsync, then rename. A crashed Lambda leaves the previous
state or nothing — never a truncated artifact a later run would treat as a
complete capture. The `.tmp` suffix matches the documented
`--exclude '*.tmp'`, so a half-written file cannot reach S3 either.

**`Seen` is one statement.** `INSERT … ON CONFLICT DO UPDATE … WHERE
seen.expires_at <= ? RETURNING 1`. A returned row means the caller claimed the
key; `sql.ErrNoRows` means a live marker already exists. There is a test
(`seen_atomicity_test.go`) that implements the naive read-then-write version and
*fails if that version passes the race* — measured, it hands out 10 claims where
the answer is 1. That keeps the concurrency test from silently becoming
vacuous.

**Duplicate crawler registration panics.** Silent shadowing would look exactly
like a source that quietly stopped producing data.

**The queue is a lazy timer wheel, not a goroutine.** Lease expiry is evaluated
inside `Receive`/`Delete`/`Extend`/`Stats` against the injected clock. No
background sweeper, no wall-clock sleeps in tests, deterministic under `-race`.

## Behavioural parity checklist for the AWS adapters

Things the SQS/S3/DynamoDB implementations must match, or must consciously
diverge from with the divergence written down.

### ObjectStore / S3

1. **Key layout is byte-identical.** Keys map 1:1 to relative paths. Do not add,
   strip or normalise a leading slash in the S3 adapter.
2. **Metadata.** Local persists the `meta` map as a JSON sidecar
   `<key>.meta.json` (S3 objects carry metadata natively; a POSIX file does
   not). The sidecar is written *before* the object, so an existing object
   always has final metadata. **The S3 adapter must map `meta` onto S3 object
   metadata and must not create sidecar objects** — otherwise `List` results
   diverge. Note S3 metadata keys are case-insensitive and values must be
   ASCII; the local store has no such limits, so prefer lowercase ASCII keys.
3. **`List` is a string prefix, not a directory walk.** `raw/ercot` matches
   `raw/ercotx/...` too — this is S3 semantics, implemented deliberately.
   Sidecars and `.tmp` files are excluded from listings.
4. **`Exists` on a prefix is false.** A directory is not an object.
5. **Empty `meta` clears prior metadata.** Re-`Put` with no metadata must not
   leave the old metadata behind (S3 `PutObject` already replaces).
6. **`local.ErrPrefixConflict`** has no S3 equivalent: S3 will happily hold both
   `raw/a` and `raw/a/b`, a filesystem cannot. The documented key layout never
   produces such a pair. If a crawler ever does, it works in AWS and fails
   locally — which is the safer direction, and the error names the problem.
7. `Get` returns an error wrapping `ErrNotFound` (which itself wraps
   `fs.ErrNotExist`). Map `NoSuchKey` to the same sentinel so callers can use
   one `errors.Is`.

### Queue / SQS

8. **`Job.Attempt` is the delivery count**, 1 on first delivery. Local sets it
   on `Receive`. The Lambda handler must copy SQS's
   `ApproximateReceiveCount` attribute into `Job.Attempt`, or crawlers that
   widen backoff on retry will never see a retry in AWS.
9. **Priority.** Local honours `Job.Priority` (higher first, ties FIFO). **SQS
   ignores it** — the AWS equivalent is one queue per priority class with its
   own reserved concurrency, which is also how ARCHITECTURE.md separates
   rate-limit domains. Treat priority as a local scheduling hint; nothing may
   depend on strict ordering for correctness.
10. **Deduplication is off by default — nothing to match.** The local queue
    admits duplicate `Job.ID`s and delivers them twice, because standard SQS
    does. An earlier revision deduplicated by default; that was overruled on
    fidelity grounds and the reasoning is worth keeping: if the local queue
    collapses duplicates and SQS does not, a crawler whose `Handle` is not
    genuinely idempotent passes every local test and fails only in production,
    where at-least-once delivery is guaranteed rather than incidental. Local
    runs should exercise the same duplicate paths AWS will.

    `Options.DedupeOnEnqueue` re-enables collapsing as a local development
    convenience (a repeated discovery fan-out bloating the spool). It has **no
    SQS equivalent** — do not try to emulate it. The nearest AWS analogue is a
    FIFO queue with content-based deduplication, which also brings ordering and
    throughput constraints this system does not want.

    A job enqueued with an empty ID still gets a deterministic one
    (`local.DeriveID`: sha256 over source, kind and sorted params), so a job is
    always identifiable for logs, the run manifest and dedupe when enabled.
11. **Handle lifetime matches SQS receipt handles.** A handle stays valid until
    the job is *redelivered*, not merely until the lease expires — so a worker
    that overran but finished before anyone else picked the job up can still
    `Delete`. After redelivery, `Delete` returns `ErrUnknownHandle`, and that is
    a real signal: another worker has the job and the caller's result may be a
    duplicate. `Extend`, unlike `Delete`, refuses a lapsed lease.
12. **`Extend(m, 0)`** returns the job immediately, matching
    `ChangeMessageVisibility(0)`.
13. **Dead letters.** After `MaxAttempts` (default 5) deliveries the job moves
    to `./var/queue/dead/`. The SQS equivalent is a redrive policy with
    `maxReceiveCount = 5`; set it, or poison messages loop until the retention
    period expires. Negative `MaxAttempts` disables dead-lettering.
14. **`Receive`/`Delete` are unused in AWS** (Lambda is push-driven), as
    ARCHITECTURE.md says. The SQS adapter still needs `Enqueue`;
    `Extend` maps to `ChangeMessageVisibility` and matters for deadline-aware
    workers.

### StateStore / DynamoDB

15. **`Seen` must be atomic in DynamoDB too** — use a conditional
    `PutItem` with `attribute_not_exists(pk) OR expires_at <= :now` and treat
    `ConditionalCheckFailedException` as "already seen". A read-then-write will
    duplicate a day of records the first time two Lambdas get the same message.
16. **`Unsee` must be a conditional delete.** It releases a claim so a failed
    worker's retry actually redoes the work instead of skipping it. Local is a
    plain `DELETE FROM seen WHERE key = ?`; DynamoDB should be a `DeleteItem`.
    Absence is **not** an error on either side — `Unsee` runs on failure paths,
    and a cleanup that fails when there is nothing to clean up turns one handled
    error into two. So do not add `attribute_exists(pk)` and surface the
    resulting `ConditionalCheckFailedException`.

    Known limitation, identical on both sides and inherent to the signature:
    `Unsee(ctx, key)` releases *the* claim on a key, not *the caller's* claim.
    If a worker's claim lapses by TTL and another worker re-claims the key
    before the first calls `Unsee`, the release discards the second worker's
    live claim. Distinguishing them needs a claim token that
    `core.StateStore.Unsee` has no parameter for. Keep dedupe TTLs comfortably
    longer than the job timeout and the window does not open. If this ever
    bites, the fix is a signature change in `core.go`, not a divergent adapter.
17. **TTL.** Local stores `expires_at` as Unix **nanoseconds**; DynamoDB TTL
    requires Unix **seconds**. Convert, and remember DynamoDB TTL deletion is
    lazy (up to 48h late), so the adapter must still compare `expires_at`
    explicitly rather than trusting the item's absence.
18. **`ttl <= 0` means never expires.** Local stores `math.MaxInt64`; DynamoDB
    should simply omit the TTL attribute.
19. **Checkpoints are opaque bytes.** Never parsed or validated. An empty
    checkpoint reads back as `nil` and is indistinguishable from an absent one —
    treat "no checkpoint" and "empty checkpoint" as the same state on both
    sides.
20. **A zero `Validator.FetchedAt` is filled from the clock** on write. Match
    this, or conditional-request logic sees a zero timestamp.
21. Timestamps round-trip as UTC.

## Concerns about `core.go`

### Resolved in the contract

1. ~~**`ObjectStore` has no way to read metadata.**~~ `Meta(ctx, key)
   (map[string]string, error)` was added to the interface. `(*store/local).Meta`
   already matched the signature; the compile-time assertion now enforces it.
   A missing key returns an error wrapping `ErrNotFound` (and so
   `fs.ErrNotExist`); an object with no metadata returns `nil, nil`.
2. ~~**`StateStore.Seen` has no un-mark.**~~ `Unsee(ctx, key) error` was added
   and is implemented as a plain conditional-free `DELETE`. See parity item 16
   for the DynamoDB requirement and the one limitation the signature cannot
   express.

### Still open

3. **`ObjectStore` has no `Delete`.** Fine for an append-only archive, but
   nothing can clean up a bad capture.
4. **`Clock` has no `Sleep`/`After`/`NewTimer`.** Anything needing to wait —
   rate limiting, backoff — cannot do so deterministically through this seam and
   will reach for `time` directly, which makes its tests wall-clock dependent.
   Relevant to `internal/fetch`.
5. **`Queue.Receive` cannot block.** No long-poll equivalent, so the local
   runner must poll. Only a local-efficiency concern.
6. **`Unsee` has no claim token.** Recorded under parity item 16: a release
   cannot distinguish the caller's claim from a successor's. Only worth a
   signature change if the narrow TTL-lapse window is ever observed in practice.

## Testing notes

Tests are deterministic: fake clock, no sleeps in passing runs, no network, and
every test gets its own `t.TempDir()`. `go test -race -count=3` on the queue and
state packages is clean. Only two timers exist anywhere and both fire on failure
paths only, to convert a would-be deadlock into a fast, legible failure.
