// Package s3 implements core.ObjectStore on Amazon S3: the AWS counterpart of
// internal/store/local.
//
// # The 1:1 key rule
//
// An object key is used verbatim as the S3 key. Nothing is prefixed, stripped,
// normalised or case-folded. That is the entire point of this adapter:
//
//	aws s3 sync ./data s3://energy-crawler-prod --exclude '*.tmp'
//
// is a complete migration precisely because the key a crawler writes locally is
// the key it reads in AWS. Any transformation here — even a "harmless" leading
// slash — would silently break that, so this package has no KeyPrefix option and
// should never grow one. Point a Store at a dedicated bucket instead.
//
// # Divergences from internal/store/local
//
// Recorded here and in NOTES-aws.md.
//
//  1. Metadata keys are case-folded. S3 user metadata keys are HTTP header
//     names: case-insensitive on write and returned lowercased on read. The
//     local store's JSON sidecar preserves case exactly. So Put(meta{"Source-URL":
//     u}) followed by Meta returns {"source-url": u} in AWS and {"Source-URL": u}
//     locally. This adapter lowercases keys on write so the divergence is a
//     single, predictable transformation rather than a surprise, and rejects a
//     meta map whose keys collide once lowercased.
//  2. Metadata values must be printable US-ASCII, and keys must be valid HTTP
//     header tokens. The local sidecar has no such limit. Violations are
//     rejected with ErrInvalidMetadata naming the offending key rather than
//     being mangled into something that would not survive a round trip. Use
//     lowercase ASCII keys and percent-encoded values.
//  3. There is no equivalent of local.ErrPrefixConflict. S3 has no directories
//     and will hold "raw/a" and "raw/a/b" simultaneously; a filesystem cannot.
//     A key that works here may therefore fail locally, which makes the local
//     store the stricter validator and the safer place to catch the mistake.
//     This package still applies local's *syntactic* key rules, so any key it
//     accepts is at least syncable back to a filesystem; the prefix conflict is
//     a property of the stored set, not of the key, and cannot be checked here.
//  4. No sidecar objects are ever written. Metadata rides on the object. A
//     bucket populated by `aws s3 sync` from a local store does contain
//     ".meta.json" sidecars, so List filters them — otherwise a migrated bucket
//     would list twice as many "objects" as the local store it came from.
//
// # Concurrency
//
// A Store holds only configuration and is safe for concurrent use.
package s3

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"

	"github.com/matt/energy-crawler/internal/core"
)

const (
	// MaxKeyLen is the S3 object-key length limit in bytes. store/local enforces
	// the same number for the same reason: a key that works on a laptop must not
	// fail in AWS.
	MaxKeyLen = 1024

	// MetaSuffix is the metadata sidecar suffix used by store/local. Objects
	// ending in it are excluded from List and rejected as keys, because a bucket
	// migrated with `aws s3 sync` carries the local store's sidecars and they are
	// bookkeeping, not objects.
	MetaSuffix = ".meta.json"

	// TempSuffix is store/local's in-progress-write suffix. It is excluded and
	// rejected for the same reason, even though the documented sync command
	// already excludes it.
	TempSuffix = ".tmp"

	// maxListPageSize is the ListObjectsV2 page size. 1000 is the service
	// maximum and also its default; naming it makes the pagination requirement
	// explicit rather than implicit.
	maxListPageSize = 1000
)

var (
	// ErrInvalidKey is returned for keys that cannot map 1:1 onto a relative
	// path under a local store root. It mirrors store/local.ErrInvalidKey: the
	// rules are enforced on this side too so that anything written to S3 can be
	// synced back down without a rename.
	ErrInvalidKey = errors.New("store/s3: invalid object key")

	// ErrNotFound is returned by Get and Meta when a key does not exist. It wraps
	// fs.ErrNotExist exactly as store/local.ErrNotFound does, so a caller can
	// classify a miss with one errors.Is regardless of which adapter it holds.
	ErrNotFound = fmt.Errorf("store/s3: object not found: %w", fs.ErrNotExist)

	// ErrInvalidMetadata is returned by Put when the meta map cannot be
	// represented as S3 user metadata: a non-token key, a non-ASCII or
	// non-printable value, or two keys that collide once lowercased.
	ErrInvalidMetadata = errors.New("store/s3: metadata cannot be represented as S3 object metadata")

	// ErrNoBucket is returned by New when Options.Bucket is empty.
	ErrNoBucket = errors.New("store/s3: Bucket is required")

	// ErrNoClient is returned by New when Options.Client is nil.
	ErrNoClient = errors.New("store/s3: Client is required")

	// ErrListNotProgressing is returned when S3 reports a truncated listing but
	// supplies no continuation token. It cannot happen against a correct service
	// implementation; it is checked because the alternative is an infinite loop
	// in a Lambda that bills by the millisecond.
	ErrListNotProgressing = errors.New("store/s3: truncated listing with no continuation token")
)

// API is the subset of *s3.Client this package uses. Tests supply a fake; no
// test in this repository makes a real AWS call.
type API interface {
	PutObject(ctx context.Context, in *s3.PutObjectInput, optFns ...func(*s3.Options)) (*s3.PutObjectOutput, error)
	GetObject(ctx context.Context, in *s3.GetObjectInput, optFns ...func(*s3.Options)) (*s3.GetObjectOutput, error)
	HeadObject(ctx context.Context, in *s3.HeadObjectInput, optFns ...func(*s3.Options)) (*s3.HeadObjectOutput, error)
	ListObjectsV2(ctx context.Context, in *s3.ListObjectsV2Input, optFns ...func(*s3.Options)) (*s3.ListObjectsV2Output, error)
}

// Compile-time proof that the real client satisfies API.
var _ API = (*s3.Client)(nil)

// Options configures New.
type Options struct {
	// Client is the S3 client. Required.
	Client API
	// Bucket is the target bucket. Required. There is deliberately no key-prefix
	// option — see the package documentation.
	Bucket string
}

// Store is a core.ObjectStore backed by one S3 bucket.
type Store struct {
	client API
	bucket string
}

// New returns a Store addressing opts.Bucket.
//
//	st, err := s3store.New(s3store.Options{
//	        Client: s3.NewFromConfig(awsCfg),
//	        Bucket: os.Getenv("ARTIFACT_BUCKET"),
//	})
func New(opts Options) (*Store, error) {
	if opts.Client == nil {
		return nil, ErrNoClient
	}
	if strings.TrimSpace(opts.Bucket) == "" {
		return nil, ErrNoBucket
	}
	return &Store{client: opts.Client, bucket: opts.Bucket}, nil
}

// Bucket returns the bucket this Store addresses.
func (s *Store) Bucket() string { return s.bucket }

// Put writes r to key, replacing any existing object and its metadata.
//
// The reader is streamed to S3 rather than buffered, so a multi-hundred-megabyte
// bulk artifact does not have to fit in a Lambda's heap twice.
//
// meta becomes S3 user metadata (x-amz-meta-*). Keys are lowercased, because S3
// returns them lowercased whatever was sent and pretending otherwise would make
// Meta's output depend on invisible state. An empty or nil meta clears any
// previous metadata: PutObject replaces the whole object, so there is nothing to
// clear explicitly — this matches store/local, which removes a stale sidecar.
//
// Put is atomic from a reader's point of view: S3 makes an object visible only
// once it is completely written, so a failed Put leaves the previous object or
// nothing, never a truncated capture. That is the same guarantee store/local
// buys with a temp file and a rename.
func (s *Store) Put(ctx context.Context, key string, r io.Reader, meta map[string]string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := ValidateKey(key); err != nil {
		return fmt.Errorf("store/s3: put %q: %w", key, err)
	}
	if r == nil {
		return fmt.Errorf("store/s3: put %q: nil reader", key)
	}
	normalised, err := NormaliseMeta(meta)
	if err != nil {
		return fmt.Errorf("store/s3: put %q: %w", key, err)
	}

	if _, err := s.client.PutObject(ctx, &s3.PutObjectInput{
		Bucket:   &s.bucket,
		Key:      &key,
		Body:     r,
		Metadata: normalised,
	}); err != nil {
		return fmt.Errorf("store/s3: put %q to %s: %w", key, s.bucket, err)
	}
	return nil
}

// Get opens key for reading. The caller must close the returned reader.
// A missing key returns an error wrapping ErrNotFound (and so fs.ErrNotExist).
func (s *Store) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := ValidateKey(key); err != nil {
		return nil, fmt.Errorf("store/s3: get %q: %w", key, err)
	}
	out, err := s.client.GetObject(ctx, &s3.GetObjectInput{Bucket: &s.bucket, Key: &key})
	if err != nil {
		if isNotFound(err) {
			return nil, fmt.Errorf("store/s3: get %q: %w", key, ErrNotFound)
		}
		return nil, fmt.Errorf("store/s3: get %q from %s: %w", key, s.bucket, err)
	}
	if out == nil || out.Body == nil {
		return nil, fmt.Errorf("store/s3: get %q: %w", key, ErrNotFound)
	}
	return out.Body, nil
}

// Meta returns the user metadata stored alongside key by Put.
//
// It returns a nil map and no error when the object exists but carries no
// metadata, and an error wrapping ErrNotFound when the object does not exist —
// the same two outcomes store/local.Meta produces.
//
// Keys come back lowercased. That is S3, not this adapter: user metadata keys
// travel as HTTP headers and headers are case-insensitive. See divergence 1 in
// the package documentation.
func (s *Store) Meta(ctx context.Context, key string) (map[string]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := ValidateKey(key); err != nil {
		return nil, fmt.Errorf("store/s3: meta %q: %w", key, err)
	}
	out, err := s.client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &s.bucket, Key: &key})
	if err != nil {
		if isNotFound(err) {
			return nil, fmt.Errorf("store/s3: meta %q: %w", key, ErrNotFound)
		}
		return nil, fmt.Errorf("store/s3: meta %q from %s: %w", key, s.bucket, err)
	}
	if out == nil || len(out.Metadata) == 0 {
		return nil, nil
	}

	// Copy and lowercase defensively. The service returns lowercase keys, but a
	// caller must not be able to observe a difference between a real response and
	// one that took a different path through a proxy or a test double.
	m := make(map[string]string, len(out.Metadata))
	for k, v := range out.Metadata {
		m[strings.ToLower(k)] = v
	}
	return m, nil
}

// Exists reports whether key names an object.
//
// A key prefix is not an object: Exists("raw/ercot") is false even when
// "raw/ercot/2026/..." exists, matching store/local, where a directory is not an
// object either.
func (s *Store) Exists(ctx context.Context, key string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if err := ValidateKey(key); err != nil {
		return false, fmt.Errorf("store/s3: exists %q: %w", key, err)
	}
	if _, err := s.client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &s.bucket, Key: &key}); err != nil {
		if isNotFound(err) {
			return false, nil
		}
		return false, fmt.Errorf("store/s3: exists %q in %s: %w", key, s.bucket, err)
	}
	return true, nil
}

// List returns every object key beginning with prefix, in lexical order.
//
// prefix is a string prefix, exactly as in S3 and exactly as in store/local:
// it need not end at a "/" boundary, so "raw/ercot" matches "raw/ercotx/..."
// too. An empty prefix lists the whole bucket.
//
// The listing is paginated. ListObjectsV2 truncates at 1000 keys, so a
// single-call implementation would silently return a partial answer for any
// real dataset — the failure mode being a `crawlctl` diff that reports
// thousands of missing artifacts that are in fact present.
//
// Metadata sidecars and temporary files left behind by a `aws s3 sync` from a
// local store are filtered out, so a migrated bucket lists the same keys the
// local store did.
func (s *Store) List(ctx context.Context, prefix string) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := ValidatePrefix(prefix); err != nil {
		return nil, fmt.Errorf("store/s3: list %q: %w", prefix, err)
	}

	in := &s3.ListObjectsV2Input{
		Bucket:  &s.bucket,
		MaxKeys: int32Ptr(maxListPageSize),
	}
	if prefix != "" {
		in.Prefix = &prefix
	}

	keys := []string{}
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		out, err := s.client.ListObjectsV2(ctx, in)
		if err != nil {
			return nil, fmt.Errorf("store/s3: list %q in %s: %w", prefix, s.bucket, err)
		}
		if out == nil {
			break
		}
		for _, obj := range out.Contents {
			if obj.Key == nil || isReserved(*obj.Key) {
				continue
			}
			keys = append(keys, *obj.Key)
		}
		if out.IsTruncated == nil || !*out.IsTruncated {
			break
		}
		if out.NextContinuationToken == nil || *out.NextContinuationToken == "" {
			return nil, fmt.Errorf("store/s3: list %q in %s: %w", prefix, s.bucket, ErrListNotProgressing)
		}
		in.ContinuationToken = out.NextContinuationToken
	}

	// S3 already returns keys in lexicographic UTF-8 order, within and across
	// pages. Sorting anyway costs almost nothing on sorted input and makes the
	// ordering a property of this package rather than of the service.
	slices.Sort(keys)
	return keys, nil
}

// NormaliseMeta lowercases metadata keys and validates that the map can be
// represented as S3 user metadata, returning the map that will be sent.
//
// It is exported so a local-side test or a crawler can check conformance without
// an AWS client: metadata that this function rejects works in store/local and
// fails in S3, which is exactly the class of bug that only shows up in
// production.
//
// A nil or empty map returns nil, which PutObject sends as "no user metadata",
// clearing anything the previous object carried.
func NormaliseMeta(meta map[string]string) (map[string]string, error) {
	if len(meta) == 0 {
		return nil, nil
	}
	out := make(map[string]string, len(meta))
	// Iterate in sorted order so the error reported for a map with several
	// problems is the same one every run.
	for _, k := range slices.Sorted(maps.Keys(meta)) {
		v := meta[k]
		if k == "" {
			return nil, fmt.Errorf("%w: empty metadata key", ErrInvalidMetadata)
		}
		if !isHeaderToken(k) {
			return nil, fmt.Errorf("%w: key %q is not a valid HTTP header token; use lowercase ASCII letters, digits, '-' or '_'", ErrInvalidMetadata, k)
		}
		if err := validateMetaValue(k, v); err != nil {
			return nil, err
		}
		lower := strings.ToLower(k)
		if prev, dup := out[lower]; dup && prev != v {
			// Two distinct keys that differ only in case would silently collapse
			// into one, losing a value. Fail loudly instead.
			return nil, fmt.Errorf("%w: keys %q and its case variant both map to %q with different values; S3 metadata keys are case-insensitive",
				ErrInvalidMetadata, k, lower)
		}
		out[lower] = v
	}
	return out, nil
}

// validateMetaValue enforces the printable-US-ASCII rule on one value.
func validateMetaValue(key, v string) error {
	for i, r := range v {
		if r > 0x7e || r < 0x20 {
			return fmt.Errorf("%w: value of %q contains %#U at byte %d; S3 user metadata must be printable US-ASCII (percent-encode it)",
				ErrInvalidMetadata, key, r, i)
		}
	}
	return nil
}

// isHeaderToken reports whether k is usable as an x-amz-meta-* header name.
// The RFC 9110 token set is wider than this; the restriction to letters,
// digits, hyphen and underscore is deliberate, because the wider characters
// ("$", "|", "^" …) survive S3 but not every downstream tool that reads
// metadata back.
func isHeaderToken(k string) bool {
	for _, r := range k {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
		default:
			return false
		}
	}
	return true
}

// ValidateKey applies store/local's key rules to an S3 key.
//
// S3 itself would accept far more — a leading slash, "..", control characters,
// a trailing slash — but a key S3 accepts and a filesystem does not breaks the
// migration guarantee in both directions. Enforcing the stricter rule here keeps
// `aws s3 sync` reversible.
//
// The one local rule that cannot be checked here is the prefix conflict between
// "raw/a" and "raw/a/b": it is a property of what is already stored, not of the
// key. See divergence 3 in the package documentation.
func ValidateKey(key string) error {
	if key == "" {
		return fmt.Errorf("%w: empty", ErrInvalidKey)
	}
	if len(key) > MaxKeyLen {
		return fmt.Errorf("%w: longer than %d bytes", ErrInvalidKey, MaxKeyLen)
	}
	if err := validatePathSyntax(key); err != nil {
		return err
	}
	if strings.HasSuffix(key, "/") {
		return fmt.Errorf("%w: trailing slash names a prefix, not an object", ErrInvalidKey)
	}
	if isReserved(key) {
		return fmt.Errorf("%w: %q and %q suffixes are reserved by store/local", ErrInvalidKey, TempSuffix, MetaSuffix)
	}
	return nil
}

// ValidatePrefix applies the same rules to a List prefix, which unlike a key may
// be empty, may end in a slash, and may end mid-element.
func ValidatePrefix(prefix string) error {
	if prefix == "" {
		return nil
	}
	if len(prefix) > MaxKeyLen {
		return fmt.Errorf("%w: longer than %d bytes", ErrInvalidKey, MaxKeyLen)
	}
	return validatePathSyntax(prefix)
}

// validatePathSyntax holds the rules common to keys and prefixes. It is a
// deliberate re-statement of store/local's unexported validation rather than a
// shared helper: the two packages are independent implementations of one
// contract, and a parity test asserts they agree on a table of keys.
func validatePathSyntax(s string) error {
	if strings.HasPrefix(s, "/") || filepath.IsAbs(s) || filepath.VolumeName(s) != "" {
		return fmt.Errorf("%w: must be relative", ErrInvalidKey)
	}
	if strings.Contains(s, `\`) {
		return fmt.Errorf("%w: backslash is not a separator; use %q", ErrInvalidKey, "/")
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("%w: contains control character %#U", ErrInvalidKey, r)
		}
	}
	for _, elem := range strings.Split(strings.TrimSuffix(s, "/"), "/") {
		switch elem {
		case "":
			return fmt.Errorf("%w: empty path element", ErrInvalidKey)
		case ".", "..":
			return fmt.Errorf("%w: %q path element", ErrInvalidKey, elem)
		}
	}
	return nil
}

// isReserved reports whether a key belongs to store/local's bookkeeping rather
// than to the object namespace.
func isReserved(k string) bool {
	return strings.HasSuffix(k, TempSuffix) || strings.HasSuffix(k, MetaSuffix)
}

// isNotFound reports whether err means "no such object".
//
// Three shapes have to be recognised: GetObject's *types.NoSuchKey, HeadObject's
// *types.NotFound (HEAD has no response body, so the SDK cannot decode a
// specific error), and the bare smithy API error codes some intermediaries
// return. Missing any one of them would surface a plain 404 as an unclassified
// failure and make Exists report an error where it should report false.
func isNotFound(err error) bool {
	var noSuchKey *types.NoSuchKey
	var notFound *types.NotFound
	if errors.As(err, &noSuchKey) || errors.As(err, &notFound) {
		return true
	}
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) {
		switch apiErr.ErrorCode() {
		case "NoSuchKey", "NotFound", "404":
			return true
		}
	}
	return false
}

func int32Ptr(v int32) *int32 { return &v }

// Compile-time proof that the implementation satisfies the contract.
var _ core.ObjectStore = (*Store)(nil)
