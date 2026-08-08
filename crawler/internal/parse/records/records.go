// Package records builds and persists [core.Envelope] values.
//
// It owns three things every source crawler needs and none of them should
// re-implement:
//
//   - [RecordID] — a deterministic identifier from (source, dataset, natural
//     key), so a replay upserts instead of duplicating.
//   - [ContentHash] — a SHA-256 of the payload, so change detection is a string
//     comparison rather than a structural diff.
//   - [BatchWriter] — a gzipped-JSONL writer that produces the
//     records/{source}/{dataset}/dt=YYYY-MM-DD/part-{disc}-NNNN.jsonl.gz layout
//     described in docs/ARCHITECTURE.md.
//
// # Part keys and the discriminator
//
// A part is named part-{disc}-NNNN.jsonl.gz, where NNNN is a per-writer counter
// starting at 0000 and {disc} is [BatchConfig.Discriminator]. When the
// discriminator is empty the name collapses to the original part-NNNN.jsonl.gz,
// so keys written before the field existed are still the keys this package
// produces.
//
// The discriminator exists because the counter is per-writer and every parse
// job builds its own writer. Two jobs writing into one
// (source, dataset, dt=) partition therefore both emit part-0000, and because
// an object-store Put is an unconditional overwrite — deliberately so; it is
// what makes replaying a job idempotent — the second job destroys the first
// one's records and reports success. Partitions with several writers are the
// normal case, not an edge case: a paginated crawl fans out one parse job per
// page and every page lands in the same partition.
//
// Pass [DiscriminatorFromKey] of the artifact key the job is parsing. It is
// stable across replays, which is what keeps the replay an overwrite of the
// same key rather than a second copy under a new one.
//
// Usage:
//
//	b := records.Builder{
//	        Source:        "ercot",
//	        Dataset:       "gis_large_gen",
//	        SourceURL:     artifactURL,
//	        ArtifactKey:   artifactKey,
//	        FetchedAt:     resp.FetchedAt,
//	        SchemaVersion: 1,
//	}
//	w, err := records.NewBatchWriter(deps.Store, records.BatchConfig{
//	        Source:        b.Source,
//	        Dataset:       b.Dataset,
//	        Partition:     resp.FetchedAt,
//	        Discriminator: records.DiscriminatorFromKey(artifactKey),
//	})
//	if err != nil {
//	        return core.Result{}, err
//	}
//	defer w.Close(ctx) // safe to call twice; Close is what finalises the part
//
//	for it.Next() {
//	        row := it.Row()
//	        env, err := b.Envelope([]string{row.Get("INR")}, reportDate, projectFrom(row))
//	        if err != nil {
//	                return core.Result{}, err
//	        }
//	        if err := w.Write(ctx, env); err != nil {
//	                return core.Result{}, err
//	        }
//	}
//	if err := w.Close(ctx); err != nil {
//	        return core.Result{}, err
//	}
//	return core.Result{RecordKeys: w.Keys(), RecordCount: w.Count()}, nil
package records

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/matt/energy-crawler/internal/core"
)

// keySep separates natural-key parts before hashing. It is ASCII unit separator
// (0x1F), which cannot occur in the text of a government publication, so
// ("AB","C") and ("A","BC") can never hash to the same RecordID.
const keySep = "\x1f"

// RecordID returns the deterministic identifier for a record: the hex SHA-256
// of source, dataset and the natural-key parts joined by a separator that
// cannot appear in the parts themselves.
//
// The same inputs always produce the same ID, across processes and across
// releases, which is what makes a re-run of a parse job an upsert rather than a
// duplicate. Key parts are whitespace-normalised (so a padded fixed-width field
// and its trimmed twin agree) but not case-folded, because case is meaningful in
// docket and agreement numbers.
//
// Callers must pass a natural key that is actually unique within the dataset —
// the interconnection request number, or (docket, filing item), not the project
// name.
func RecordID(source, dataset string, naturalKey ...string) string {
	h := sha256.New()
	// Stream the parts straight into the hasher: this runs once per emitted
	// record, so joining into a throwaway string first would allocate once per
	// row across the whole dataset.
	_, _ = io.WriteString(h, normKeyPart(source))
	_, _ = io.WriteString(h, keySep)
	_, _ = io.WriteString(h, normKeyPart(dataset))
	for _, k := range naturalKey {
		_, _ = io.WriteString(h, keySep)
		_, _ = io.WriteString(h, normKeyPart(k))
	}
	return hex.EncodeToString(h.Sum(nil))
}

func normKeyPart(s string) string {
	// Collapse internal whitespace and trim; strip any separator the source
	// somehow smuggled in so it cannot be used to shift part boundaries.
	s = strings.ReplaceAll(s, keySep, "")
	return strings.Join(strings.Fields(s), " ")
}

// ContentHash returns the hex SHA-256 of the canonical JSON encoding of v.
//
// Encoding is deterministic for a given Go value: map keys are sorted by
// encoding/json and struct fields follow declaration order. HTML escaping is
// disabled so that a payload containing "&" or "<" hashes the same as its
// human-readable form.
//
// The hash is over the payload only, never the envelope, so re-fetching the
// same artifact at a different time does not look like a change.
func ContentHash(v any) (string, error) {
	b, err := CanonicalJSON(v)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

// HashBytes returns the hex SHA-256 of raw bytes. Use it for artifact-level
// change detection, where the unit is the downloaded file rather than a record.
func HashBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// CanonicalJSON encodes v as JSON without HTML escaping and without the
// trailing newline encoding/json appends. It is the exact byte sequence that
// [ContentHash] digests and that [BatchWriter] writes.
func CanonicalJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, fmt.Errorf("records: encode payload: %w", err)
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// ErrInvalidEnvelope is wrapped by every validation failure from [Validate].
var ErrInvalidEnvelope = errors.New("records: invalid envelope")

// Validate checks that an envelope carries the provenance the product claim
// depends on. A record that cannot name its source URL and fetch time is not
// shippable, so this is enforced at construction rather than left to review.
func Validate(e core.Envelope) error {
	var missing []string
	if e.RecordID == "" {
		missing = append(missing, "record_id")
	}
	if e.Source == "" {
		missing = append(missing, "source")
	}
	if e.Dataset == "" {
		missing = append(missing, "dataset")
	}
	if e.SourceURL == "" {
		missing = append(missing, "source_url")
	}
	if e.FetchedAt.IsZero() {
		missing = append(missing, "fetched_at")
	}
	if e.ContentHash == "" {
		missing = append(missing, "content_hash")
	}
	if len(missing) > 0 {
		return fmt.Errorf("%w: missing %s", ErrInvalidEnvelope, strings.Join(missing, ", "))
	}
	return nil
}

// Builder holds the per-artifact provenance that is constant across every
// record parsed out of one fetched file, so the per-row call site only supplies
// what actually varies.
//
// A zero SchemaVersion is treated as 1: parsers that never version their output
// still produce records that a later migration can identify.
type Builder struct {
	// Source is the publisher key, e.g. "ercot".
	Source string
	// Dataset is the table within the source, e.g. "gis_large_gen".
	Dataset string
	// SourceURL is the URL the artifact was fetched from.
	SourceURL string
	// ArtifactKey is the object-store key of the raw bytes these records were
	// parsed from. Optional but strongly recommended: it is what makes a parser
	// fix replayable.
	ArtifactKey string
	// FetchedAt is when we retrieved the artifact.
	FetchedAt time.Time
	// SchemaVersion is the payload schema version. Zero means 1.
	SchemaVersion int
}

// Envelope builds a validated envelope. observedAt is the source's own notion
// of when the fact was true — the report's publish date or the filing date —
// not the fetch time; pass the zero time when the source publishes none.
//
// The returned envelope's RecordID and ContentHash are deterministic, so
// calling Envelope twice with equal inputs yields equal envelopes apart from
// nothing at all.
func (b Builder) Envelope(naturalKey []string, observedAt time.Time, payload any) (core.Envelope, error) {
	hash, err := ContentHash(payload)
	if err != nil {
		return core.Envelope{}, err
	}
	version := b.SchemaVersion
	if version == 0 {
		version = 1
	}
	e := core.Envelope{
		RecordID:      RecordID(b.Source, b.Dataset, naturalKey...),
		Source:        b.Source,
		Dataset:       b.Dataset,
		SourceURL:     b.SourceURL,
		ArtifactKey:   b.ArtifactKey,
		FetchedAt:     b.FetchedAt.UTC(),
		ObservedAt:    observedAt.UTC(),
		ContentHash:   hash,
		SchemaVersion: version,
		Payload:       payload,
	}
	if err := Validate(e); err != nil {
		return core.Envelope{}, err
	}
	return e, nil
}

// ObjectPutter is the slice of [core.ObjectStore] that [BatchWriter] needs.
// Declaring the narrow interface here keeps this package independent of the
// store implementations and makes an in-memory test double a three-line type.
type ObjectPutter interface {
	Put(ctx context.Context, key string, r io.Reader, meta map[string]string) error
}

// DiscriminatorLen is the number of hex characters [DiscriminatorFromKey]
// returns.
//
// Twelve hex characters is 48 bits. By the birthday bound a partition would
// need on the order of 2^24 — roughly 17 million — distinct source artifacts
// before a collision became an even-odds bet, against a realistic ceiling of a
// few thousand parse jobs per partition, so the residual risk is negligible
// while the key stays short enough to read in a bucket listing.
const DiscriminatorLen = 12

// MaxDiscriminatorLen bounds a caller-supplied [BatchConfig.Discriminator].
//
// S3 allows 1024 bytes of key and most filesystems allow 255 bytes of
// component; the rest of the part name is fixed and short, so this leaves
// ample headroom while keeping a key that a human can still scan.
const MaxDiscriminatorLen = 64

// ErrInvalidDiscriminator is returned by [NewBatchWriter] for a discriminator
// that is too long or contains a character that is not safe in an object key.
var ErrInvalidDiscriminator = errors.New("records: invalid discriminator")

// DiscriminatorFromKey derives a short, stable, filesystem-safe discriminator
// from the object-store key of the artifact a parse job reads.
//
// The artifact key is the natural choice because a parse job is *defined* by
// the artifact it parses: two jobs that write into one partition necessarily
// read different artifacts, and the same job replayed necessarily reads the
// same one. So the derived value separates the writers that would otherwise
// collide while staying identical across replays, which is what keeps a replay
// an overwrite-in-place rather than an orphaned duplicate.
//
// The result is the first [DiscriminatorLen] hex characters of the SHA-256 of
// the key. Hashing rather than sanitising the key itself is deliberate: keys
// contain slashes and are long and unbounded, and any escaping scheme that
// mapped them into a filename would either be lossy — silently reintroducing
// the collision it exists to prevent — or produce unwieldy names.
//
// An empty or whitespace-only key yields "", which [BatchWriter] renders as the
// original undiscriminated part-NNNN layout. Callers that have an artifact key
// should always pass it.
//
//	cfg := records.BatchConfig{
//	        Source:        "tceq",
//	        Dataset:       "permitsearch",
//	        Partition:     fetchedAt,
//	        Discriminator: records.DiscriminatorFromKey(artifactKey),
//	}
func DiscriminatorFromKey(artifactKey string) string {
	k := strings.TrimSpace(artifactKey)
	if k == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(k))
	// Encode the whole digest and slice the string, rather than encoding
	// sum[:DiscriminatorLen/2]: the latter is correct only while
	// DiscriminatorLen is even, and would silently return a short
	// discriminator if anyone changed it to an odd number. This runs once per
	// parse job, so the extra 64-byte allocation is not worth a trap.
	return hex.EncodeToString(sum[:])[:DiscriminatorLen]
}

// ValidDiscriminator reports whether s is acceptable as a
// [BatchConfig.Discriminator].
//
// The empty string is valid and means "no discriminator". A non-empty value
// must be at most [MaxDiscriminatorLen] characters drawn from [a-z0-9_-]:
// no dot, so it cannot forge an extension or a ".." path element; no slash, so
// it cannot escape its partition; ASCII only, so the key is byte-identical
// however the filesystem normalises Unicode.
//
// Upper case is rejected even though S3 would accept it, because the local
// store's key space is the host filesystem's: on a case-insensitive volume —
// APFS and NTFS, which includes most dev machines — "PageA" and "pagea" are two
// distinct S3 objects but a single local file. That is the same silent
// overwrite this field exists to prevent, so the one producer here
// ([DiscriminatorFromKey], which emits lower-case hex) is also the only
// alphabet allowed.
func ValidDiscriminator(s string) bool {
	if len(s) > MaxDiscriminatorLen {
		return false
	}
	// Indexed by byte rather than ranged by rune: a multi-byte rune must be
	// rejected, and iterating bytes is what makes every non-ASCII input fail.
	for i := range len(s) {
		switch c := s[i]; {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '_', c == '-':
		default:
			return false
		}
	}
	return true
}

// Default batch limits. They bound peak memory in a 512 MB Lambda: the writer
// buffers one part at a time, so worst-case live bytes are roughly
// MaxUncompressedBytes plus the gzip window.
const (
	DefaultMaxRecordsPerPart = 10_000
	DefaultMaxBytesPerPart   = 32 << 20 // 32 MiB uncompressed
	// DefaultPrefix is the top-level object-store prefix from
	// docs/ARCHITECTURE.md.
	DefaultPrefix = "records"
)

// BatchConfig configures a [BatchWriter].
type BatchConfig struct {
	// Source and Dataset select the key prefix and must be non-empty.
	Source, Dataset string
	// Partition selects the Hive-style dt= partition, truncated to a UTC date.
	// Required.
	//
	// It is deliberately not defaulted to time.Now: a redelivered SQS message
	// that straddles UTC midnight would then write the same logical run into two
	// partitions, duplicating records that the architecture requires to upsert.
	// Pass the artifact's fetch time, which is fixed for a given artifact and
	// therefore identical on every replay. core.Clock exists so nothing in this
	// codebase reads the wall clock directly.
	Partition time.Time
	// Discriminator disambiguates writers that share a
	// (Source, Dataset, Partition) triple, and is the only thing standing
	// between two such writers and silent data loss.
	//
	// The part counter is per-writer and starts at zero, so without a
	// discriminator every parse job writing into one partition emits
	// part-0000, and the last job to finish overwrites all the others with no
	// error anywhere — the store's Put is an unconditional overwrite, which is
	// correct and is what makes a replay idempotent. That is not hypothetical:
	// a paginated crawl fans out one parse job per page, and all the pages land
	// in the same partition.
	//
	// Empty is allowed and reproduces the original part-NNNN layout, so keys
	// written before this field existed remain valid. Non-empty must match
	// [ValidDiscriminator]: at most [MaxDiscriminatorLen] characters from
	// [A-Za-z0-9_-], which is safe in both an S3 key and a local filename.
	//
	// It must be derived from something immutable about the job — use
	// [DiscriminatorFromKey] on the source artifact key. A counter, a
	// timestamp, a UUID or anything else drawn from the wall clock would give a
	// replay a different key from the run it replays, leaving the original part
	// orphaned in the partition and double-counting every record in it.
	Discriminator string
	// MaxRecordsPerPart rolls to a new part after this many records.
	// Zero means [DefaultMaxRecordsPerPart].
	MaxRecordsPerPart int
	// MaxUncompressedBytes rolls to a new part once the uncompressed JSONL for
	// the current part exceeds this. Zero means [DefaultMaxBytesPerPart].
	MaxUncompressedBytes int64
	// Prefix overrides [DefaultPrefix]. Rarely needed.
	Prefix string
	// Meta is attached to every part object (S3 user metadata locally ignored).
	Meta map[string]string
	// CompressionLevel is a compress/gzip level. Zero means
	// gzip.DefaultCompression; output is deterministic at any fixed level.
	//
	// Note that gzip.NoCompression is also 0 and therefore cannot be requested
	// through this field. That is intentional: an uncompressed object under a
	// .jsonl.gz key would break every downstream reader, and Athena scan cost is
	// the reason the layout specifies gzip at all.
	CompressionLevel int
}

// BatchWriter accumulates envelopes and writes them as gzipped JSONL parts.
//
// Determinism: for an identical sequence of envelopes and an identical config,
// the emitted keys and the compressed bytes are identical, run to run. The gzip
// header carries no modification time and no original filename, and JSON
// encoding is canonical, so a re-parse of an unchanged artifact produces
// byte-identical objects and is detectable as a no-op.
//
// Concurrency: a BatchWriter is intended to be driven by one goroutine. It
// guards its state with a mutex so that concurrent misuse is a serialisation,
// not a data race, but record ordering across goroutines is then unspecified —
// which defeats the determinism guarantee above. Use one writer per goroutine.
type BatchWriter struct {
	store ObjectPutter
	cfg   BatchConfig

	mu sync.Mutex
	// buf holds the compressed bytes of the part being built.
	buf bytes.Buffer
	gz  *gzip.Writer
	bw  *bufio.Writer

	partIndex    int
	partRecords  int
	partRawBytes int64
	total        int
	keys         []string
	closed       bool
}

// NewBatchWriter returns a writer that emits parts under
// {prefix}/{source}/{dataset}/dt={YYYY-MM-DD}/part-{disc}-NNNN.jsonl.gz, or
// .../part-NNNN.jsonl.gz when [BatchConfig.Discriminator] is empty.
//
// Whenever another writer might share the same (Source, Dataset, Partition),
// set Discriminator — see [DiscriminatorFromKey]. Leaving it empty in that case
// loses records silently.
func NewBatchWriter(store ObjectPutter, cfg BatchConfig) (*BatchWriter, error) {
	if store == nil {
		return nil, errors.New("records: NewBatchWriter: nil store")
	}
	if cfg.Source == "" || cfg.Dataset == "" {
		return nil, errors.New("records: NewBatchWriter: Source and Dataset are required")
	}
	if cfg.MaxRecordsPerPart <= 0 {
		cfg.MaxRecordsPerPart = DefaultMaxRecordsPerPart
	}
	if cfg.MaxUncompressedBytes <= 0 {
		cfg.MaxUncompressedBytes = DefaultMaxBytesPerPart
	}
	if cfg.Prefix == "" {
		cfg.Prefix = DefaultPrefix
	}
	if cfg.Partition.IsZero() {
		return nil, errors.New("records: NewBatchWriter: Partition is required (pass the artifact's fetch time, not time.Now)")
	}
	if !ValidDiscriminator(cfg.Discriminator) {
		return nil, fmt.Errorf("%w: %q: want at most %d characters from [A-Za-z0-9_-] (use DiscriminatorFromKey)",
			ErrInvalidDiscriminator, cfg.Discriminator, MaxDiscriminatorLen)
	}
	if cfg.CompressionLevel == 0 {
		cfg.CompressionLevel = gzip.DefaultCompression
	}
	w := &BatchWriter{store: store, cfg: cfg}
	if err := w.reset(); err != nil {
		return nil, err
	}
	return w, nil
}

// reset starts a fresh, empty part. Caller holds mu (or is the constructor).
func (w *BatchWriter) reset() error {
	w.buf.Reset()
	gz, err := gzip.NewWriterLevel(&w.buf, w.cfg.CompressionLevel)
	if err != nil {
		return fmt.Errorf("records: gzip level %d: %w", w.cfg.CompressionLevel, err)
	}
	// Leave Header.Name and Header.ModTime zero: including either would make
	// otherwise-identical output differ between runs.
	w.gz = gz
	if w.bw == nil {
		w.bw = bufio.NewWriterSize(gz, 64<<10)
	} else {
		w.bw.Reset(gz)
	}
	w.partRecords = 0
	w.partRawBytes = 0
	return nil
}

// PartKey returns the object key for a part index, without writing anything.
// Exposed so a caller can predict or verify keys in tests and manifests.
//
// The name is part-NNNN.jsonl.gz when [BatchConfig.Discriminator] is empty and
// part-{disc}-NNNN.jsonl.gz otherwise. Both forms live directly under the
// dt= directory: Hive-style partitioning keys on the directory path and ignores
// filenames within it, so adding the discriminator is invisible to Athena and
// Glue and needs no crawler or schema change.
func (w *BatchWriter) PartKey(index int) string {
	dir := fmt.Sprintf("%s/%s/%s/dt=%s",
		strings.Trim(w.cfg.Prefix, "/"),
		w.cfg.Source,
		w.cfg.Dataset,
		w.cfg.Partition.UTC().Format("2006-01-02"),
	)
	if w.cfg.Discriminator == "" {
		return fmt.Sprintf("%s/part-%04d.jsonl.gz", dir, index)
	}
	return fmt.Sprintf("%s/part-%s-%04d.jsonl.gz", dir, w.cfg.Discriminator, index)
}

// ErrClosed is returned by [BatchWriter.Write] after the writer is closed.
var ErrClosed = errors.New("records: batch writer is closed")

// Write appends one envelope as a JSON line, flushing the current part to the
// object store first if it is already at its record or byte limit.
//
// The envelope is validated: a record missing provenance is rejected here
// rather than discovered in the warehouse.
func (w *BatchWriter) Write(ctx context.Context, e core.Envelope) error {
	if err := Validate(e); err != nil {
		return err
	}
	line, err := CanonicalJSON(e)
	if err != nil {
		return err
	}
	if len(line) > MaxRecordBytes {
		return fmt.Errorf("%w: record %s is %d bytes (limit %d)",
			ErrRecordTooLarge, e.RecordID, len(line), MaxRecordBytes)
	}

	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return ErrClosed
	}
	// Roll before writing, so a part never exceeds its limits and an empty part
	// is never emitted.
	if w.partRecords >= w.cfg.MaxRecordsPerPart ||
		(w.partRecords > 0 && w.partRawBytes+int64(len(line))+1 > w.cfg.MaxUncompressedBytes) {
		if err := w.flushLocked(ctx); err != nil {
			return err
		}
	}
	if _, err := w.bw.Write(line); err != nil {
		return fmt.Errorf("records: write record: %w", err)
	}
	if err := w.bw.WriteByte('\n'); err != nil {
		return fmt.Errorf("records: write record: %w", err)
	}
	w.partRecords++
	w.partRawBytes += int64(len(line)) + 1
	w.total++
	return nil
}

// Flush finalises the current part and uploads it. It is a no-op when the
// current part is empty, so calling it on a cadence never produces empty
// objects. After Flush the writer accepts more records into a new part.
func (w *BatchWriter) Flush(ctx context.Context) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return nil
	}
	return w.flushLocked(ctx)
}

func (w *BatchWriter) flushLocked(ctx context.Context) error {
	if w.partRecords == 0 {
		return nil
	}
	if err := w.bw.Flush(); err != nil {
		return fmt.Errorf("records: flush buffer: %w", err)
	}
	if err := w.gz.Close(); err != nil {
		return fmt.Errorf("records: close gzip: %w", err)
	}
	key := w.PartKey(w.partIndex)
	meta := map[string]string{
		"source":           w.cfg.Source,
		"dataset":          w.cfg.Dataset,
		"record-count":     fmt.Sprintf("%d", w.partRecords),
		"content-type":     "application/x-ndjson",
		"content-encoding": "gzip",
	}
	for k, v := range w.cfg.Meta {
		meta[k] = v
	}
	// Copy the buffer: Put implementations may read lazily and reset() is about
	// to reuse the backing array.
	body := make([]byte, w.buf.Len())
	copy(body, w.buf.Bytes())
	if err := w.store.Put(ctx, key, bytes.NewReader(body), meta); err != nil {
		return fmt.Errorf("records: put %s: %w", key, err)
	}
	w.keys = append(w.keys, key)
	w.partIndex++
	return w.reset()
}

// Close flushes any pending part and marks the writer done. It is idempotent,
// so `defer w.Close(ctx)` alongside an explicit Close on the success path is
// safe and is the recommended pattern.
func (w *BatchWriter) Close(ctx context.Context) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return nil
	}
	if err := w.flushLocked(ctx); err != nil {
		return err
	}
	w.closed = true
	// Release the gzip writer's window; a Lambda may hold the writer in a
	// package-level cache between invocations.
	_ = w.gz.Close()
	w.buf = bytes.Buffer{}
	return nil
}

// Keys returns the object keys written so far, in order. A part that has not
// been flushed yet is not listed.
func (w *BatchWriter) Keys() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make([]string, len(w.keys))
	copy(out, w.keys)
	return out
}

// Count returns the number of envelopes accepted by Write, including any still
// buffered in the current part.
func (w *BatchWriter) Count() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.total
}

// Pending reports how many records are buffered in the not-yet-flushed part.
func (w *BatchWriter) Pending() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.partRecords
}

// MaxRecordBytes bounds one JSONL line in both directions: [BatchWriter.Write]
// refuses a larger record and [ReadBatch] refuses to buffer one.
//
// The two must agree. A hostile or corrupt source file can produce a single
// enormous cell; without a write-side limit the writer would happily emit a
// part that ReadBatch then cannot decode, turning a bad input row into an
// unreadable object discovered days later.
const MaxRecordBytes = 16 << 20 // 16 MiB

// ErrRecordTooLarge is returned by [BatchWriter.Write] for a record whose
// encoded JSON exceeds [MaxRecordBytes].
var ErrRecordTooLarge = errors.New("records: record exceeds MaxRecordBytes")

// ReadBatch decodes a gzipped JSONL part back into envelopes. It is the inverse
// of [BatchWriter] and exists for replay, verification and tests; production
// consumers read these files through Athena, not through this function.
//
// Payloads decode into the generic any shapes encoding/json produces
// (map[string]any, float64); re-decode Payload into a concrete type if needed.
func ReadBatch(r io.Reader) ([]core.Envelope, error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return nil, fmt.Errorf("records: open gzip: %w", err)
	}
	defer func() { _ = gz.Close() }()

	var out []core.Envelope
	sc := bufio.NewScanner(gz)
	sc.Buffer(make([]byte, 0, 64<<10), MaxRecordBytes)
	line := 0
	for sc.Scan() {
		line++
		b := bytes.TrimSpace(sc.Bytes())
		if len(b) == 0 {
			continue
		}
		var e core.Envelope
		if err := json.Unmarshal(b, &e); err != nil {
			return out, fmt.Errorf("records: line %d: %w", line, err)
		}
		out = append(out, e)
	}
	if err := sc.Err(); err != nil {
		return out, fmt.Errorf("records: read batch: %w", err)
	}
	return out, nil
}
