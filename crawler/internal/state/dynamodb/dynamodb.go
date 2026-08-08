// Package dynamodb implements core.StateStore on Amazon DynamoDB: the AWS
// counterpart of internal/state/sqlite.
//
// # Table shape
//
// One table, one partition key, no sort key and no indexes. Every item is
// addressed by an exact key, which is the access pattern core.StateStore
// describes and the reason the SQLite implementation restricts itself to
// single-key reads and writes.
//
//	pk (S)          partition key, a type-prefixed identifier
//	expires_at (N)  unix SECONDS, the table's TTL attribute (dedupe markers only)
//	first_seen_at (N)  unix nanoseconds (dedupe markers)
//	etag, last_modified, content_hash (S), fetched_at (N)  (validators)
//	data (B), updated_at (N)  (checkpoints)
//
// The three record kinds share the table under distinct key prefixes
// (ValidatorPrefix, SeenPrefix, CheckpointPrefix) so that there is one table to
// provision, one TTL configuration and one IAM resource ARN to grant. Only
// dedupe markers carry expires_at, so the table's TTL can never reap a validator
// or a checkpoint.
//
// # Divergences from internal/state/sqlite
//
//  1. TTL is stored in unix SECONDS, not nanoseconds. DynamoDB's TTL feature
//     requires seconds; storing the nanosecond value SQLite uses would put every
//     expiry roughly thirty years in the future and dedupe markers would never
//     be reaped. Conversion rounds up, so a marker never expires earlier than
//     asked.
//  2. DynamoDB deletes expired items lazily — up to 48 hours after expiry — so
//     the absence of an item can never be trusted as proof of expiry. Seen
//     therefore compares expires_at explicitly in its condition expression
//     instead of relying on the item having gone.
//  3. A non-positive ttl means "never expires", stored by omitting expires_at
//     entirely rather than by SQLite's math.MaxInt64 sentinel. An item with no
//     TTL attribute is never reaped, and the condition expression treats a
//     missing expires_at as "not expired", which is the same meaning.
//  4. Reads use strongly consistent GetItem. Eventually consistent reads would
//     let a worker see a stale validator and re-fetch an unchanged artifact,
//     which SQLite cannot do. The cost is two read units instead of one.
//
// # Concurrency
//
// A Store holds only configuration and is safe for concurrent use. Seen is
// atomic across processes: see its documentation.
package dynamodb

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/matt/energy-crawler/internal/clock"
	"github.com/matt/energy-crawler/internal/core"
)

// Attribute names. They are exported because deploy/ must configure the table's
// key schema and TTL attribute to match, and a mismatch is silent: a TTL
// pointing at the wrong attribute simply never expires anything.
const (
	// AttrPK is the partition key attribute.
	AttrPK = "pk"
	// AttrExpiresAt is the TTL attribute, in unix SECONDS. This exact string
	// must appear as the table's TimeToLiveSpecification attribute name.
	AttrExpiresAt = "expires_at"
	// AttrFirstSeenAt records when a dedupe marker was first claimed, in unix
	// nanoseconds, matching state/sqlite.
	AttrFirstSeenAt = "first_seen_at"
	// AttrETag holds Validator.ETag.
	AttrETag = "etag"
	// AttrLastModified holds Validator.LastModified.
	AttrLastModified = "last_modified"
	// AttrContentHash holds Validator.ContentHash.
	AttrContentHash = "content_hash"
	// AttrFetchedAt holds Validator.FetchedAt as unix nanoseconds.
	AttrFetchedAt = "fetched_at"
	// AttrData holds a checkpoint's opaque bytes.
	AttrData = "data"
	// AttrUpdatedAt records when a checkpoint was written, in unix nanoseconds.
	AttrUpdatedAt = "updated_at"
)

// Key prefixes separating the three record kinds within one table.
const (
	// ValidatorPrefix prefixes conditional-request validator keys.
	ValidatorPrefix = "v#"
	// SeenPrefix prefixes dedupe marker keys.
	SeenPrefix = "s#"
	// CheckpointPrefix prefixes per-source checkpoint keys.
	CheckpointPrefix = "c#"
)

// seenCondition is the expression that makes Seen atomic.
//
// It claims the key when no item exists, or when the existing item's TTL has
// already elapsed. A live marker fails the condition, DynamoDB rejects the
// write, and the caller is told the key was already seen. There is no read
// anywhere in the operation, which is the whole point: a read-then-write
// interleaves, and the SQLite package has a test measuring the naive version
// handing out ten claims where the answer is one.
//
// A missing expires_at (a marker created with a non-positive ttl) makes the
// second disjunct false, so such a marker is never reclaimed. That is what
// "never expires" means.
const seenCondition = "attribute_not_exists(" + AttrPK + ") OR " + AttrExpiresAt + " <= :now"

var (
	// ErrInvalidKey is returned when a key or source name is empty. An empty key
	// would collapse unrelated records onto one item — the same silent
	// cross-source contamination state/sqlite.ErrInvalidKey guards against.
	ErrInvalidKey = errors.New("state/dynamodb: empty key")

	// ErrCorruptItem is returned when an item exists but cannot be interpreted,
	// e.g. a fetched_at that is not a number. It is separate from a service error
	// because it needs a human, not a retry.
	ErrCorruptItem = errors.New("state/dynamodb: stored item is malformed")

	// ErrNoTable is returned by New when Options.TableName is empty.
	ErrNoTable = errors.New("state/dynamodb: TableName is required")

	// ErrNoClient is returned by New when Options.Client is nil.
	ErrNoClient = errors.New("state/dynamodb: Client is required")
)

// API is the subset of *dynamodb.Client this package uses. Tests supply a fake;
// no test in this repository makes a real AWS call.
type API interface {
	GetItem(ctx context.Context, in *dynamodb.GetItemInput, optFns ...func(*dynamodb.Options)) (*dynamodb.GetItemOutput, error)
	PutItem(ctx context.Context, in *dynamodb.PutItemInput, optFns ...func(*dynamodb.Options)) (*dynamodb.PutItemOutput, error)
	DeleteItem(ctx context.Context, in *dynamodb.DeleteItemInput, optFns ...func(*dynamodb.Options)) (*dynamodb.DeleteItemOutput, error)
}

// Compile-time proof that the real client satisfies API.
var _ API = (*dynamodb.Client)(nil)

// Options configures New.
type Options struct {
	// Client is the DynamoDB client. Required.
	Client API
	// TableName is the state table. Required.
	TableName string
	// Clock supplies "now" for TTL arithmetic. Nil means the real clock.
	Clock core.Clock
}

// Store is a core.StateStore backed by one DynamoDB table.
type Store struct {
	client API
	table  string
	clk    core.Clock
}

// New returns a Store addressing opts.TableName.
//
//	st, err := ddb.New(ddb.Options{
//	        Client:    dynamodb.NewFromConfig(awsCfg),
//	        TableName: os.Getenv("STATE_TABLE"),
//	})
func New(opts Options) (*Store, error) {
	if opts.Client == nil {
		return nil, ErrNoClient
	}
	if strings.TrimSpace(opts.TableName) == "" {
		return nil, ErrNoTable
	}
	clk := opts.Clock
	if clk == nil {
		clk = clock.Real()
	}
	return &Store{client: opts.Client, table: opts.TableName, clk: clk}, nil
}

// TableName returns the table this Store addresses.
func (s *Store) TableName() string { return s.table }

// GetValidator returns the stored conditional-request validator for key.
// The boolean is false, with no error, when nothing is stored.
//
// The read is strongly consistent: a worker that just stored a validator and a
// worker that reads it a millisecond later must agree, or the second re-fetches
// an artifact the first already proved unchanged.
func (s *Store) GetValidator(ctx context.Context, key string) (core.Validator, bool, error) {
	if key == "" {
		return core.Validator{}, false, ErrInvalidKey
	}
	out, err := s.client.GetItem(ctx, &dynamodb.GetItemInput{
		TableName:      &s.table,
		Key:            pkKey(ValidatorPrefix + key),
		ConsistentRead: boolPtr(true),
	})
	if err != nil {
		return core.Validator{}, false, fmt.Errorf("state/dynamodb: get validator %q: %w", key, err)
	}
	if out == nil || len(out.Item) == 0 {
		return core.Validator{}, false, nil
	}

	v := core.Validator{
		ETag:         stringAttr(out.Item, AttrETag),
		LastModified: stringAttr(out.Item, AttrLastModified),
		ContentHash:  stringAttr(out.Item, AttrContentHash),
	}
	nanos, err := numberAttr(out.Item, AttrFetchedAt)
	if err != nil {
		return core.Validator{}, false, fmt.Errorf("state/dynamodb: get validator %q: %w", key, err)
	}
	// UTC, matching state/sqlite: a validator that round-trips through a
	// different zone would compare unequal to itself.
	v.FetchedAt = time.Unix(0, nanos).UTC()
	return v, true, nil
}

// PutValidator stores the conditional-request validator for key, replacing any
// previous value.
//
// A zero v.FetchedAt is filled in from the clock, matching state/sqlite: the
// conditional-request logic reads this timestamp, and a zero value there is
// indistinguishable from 1970.
func (s *Store) PutValidator(ctx context.Context, key string, v core.Validator) error {
	if key == "" {
		return ErrInvalidKey
	}
	fetchedAt := v.FetchedAt
	if fetchedAt.IsZero() {
		fetchedAt = s.clk.Now()
	}
	item := pkKey(ValidatorPrefix + key)
	item[AttrETag] = &types.AttributeValueMemberS{Value: v.ETag}
	item[AttrLastModified] = &types.AttributeValueMemberS{Value: v.LastModified}
	item[AttrContentHash] = &types.AttributeValueMemberS{Value: v.ContentHash}
	item[AttrFetchedAt] = numberValue(fetchedAt.UnixNano())

	if _, err := s.client.PutItem(ctx, &dynamodb.PutItemInput{TableName: &s.table, Item: item}); err != nil {
		return fmt.Errorf("state/dynamodb: put validator %q: %w", key, err)
	}
	return nil
}

// Seen reports whether key has already been marked, and marks it if not.
//
// It is atomic across processes. Two Lambdas handling the same at-least-once SQS
// delivery both call this with the same key; exactly one receives false and does
// the work. The guarantee comes from a single conditional PutItem —
//
//	attribute_not_exists(pk) OR expires_at <= :now
//
// — evaluated by DynamoDB inside the write. A ConditionalCheckFailedException
// means a live marker already exists and is reported as "already seen", not as
// an error. Nothing here reads before writing, because a read-then-write
// interleaves: the SQLite package has a test that implements the naive version
// and measures it handing out ten claims where the answer is one, and this
// package has the equivalent.
//
// A ttl of zero or less marks the key permanently, stored by omitting the TTL
// attribute. Positive TTLs are converted to unix seconds — DynamoDB's TTL unit —
// rounding up, so the marker never expires earlier than requested.
//
// Note that DynamoDB reaps expired items lazily, up to 48 hours late. The
// condition compares expires_at explicitly rather than assuming an expired
// marker has already vanished.
func (s *Store) Seen(ctx context.Context, key string, ttl time.Duration) (bool, error) {
	if key == "" {
		return false, ErrInvalidKey
	}
	now := s.clk.Now()

	item := pkKey(SeenPrefix + key)
	item[AttrFirstSeenAt] = numberValue(now.UnixNano())
	if ttl > 0 {
		item[AttrExpiresAt] = numberValue(expiryUnixSeconds(now, ttl))
	}

	_, err := s.client.PutItem(ctx, &dynamodb.PutItemInput{
		TableName:           &s.table,
		Item:                item,
		ConditionExpression: strPtr(seenCondition),
		ExpressionAttributeValues: map[string]types.AttributeValue{
			// Floor, not round: a marker must never be treated as expired before
			// the instant it was promised for.
			":now": numberValue(now.Unix()),
		},
	})
	if err != nil {
		var failed *types.ConditionalCheckFailedException
		if errors.As(err, &failed) {
			return true, nil // a live marker exists: someone else got there first
		}
		return false, fmt.Errorf("state/dynamodb: seen %q: %w", key, err)
	}
	return false, nil
}

// Unsee releases a claim taken by Seen, allowing the key to be claimed again.
//
// It is a plain DeleteItem with NO condition, deliberately. Seen marks work as
// done before it is actually done — the only way to make the claim atomic — so a
// worker that claims a key and then fails would silently skip that work until
// the TTL lapsed, losing a record with no error anywhere. Callers must therefore
// Unsee on every error path after a successful claim.
//
// Deleting an absent key is not an error. Adding attribute_exists(pk) and
// surfacing the resulting ConditionalCheckFailedException would turn one handled
// error into two on exactly the path that is already failing. That is a contract
// requirement, not a preference; do not "fix" it.
//
// One caveat the interface cannot express, identical to state/sqlite: this
// releases the claim on the key, not "the caller's claim". If a worker's claim
// lapses by TTL and another worker re-claims the key before the first calls
// Unsee, the release discards the second worker's live claim. Distinguishing
// them needs a claim token core.StateStore.Unsee has no parameter for. In
// practice the window requires an error path slower than the whole TTL, so keep
// dedupe TTLs comfortably longer than the job timeout. If it ever bites, the fix
// is a signature change in core.go, not a divergent adapter.
func (s *Store) Unsee(ctx context.Context, key string) error {
	if key == "" {
		return ErrInvalidKey
	}
	if _, err := s.client.DeleteItem(ctx, &dynamodb.DeleteItemInput{
		TableName: &s.table,
		Key:       pkKey(SeenPrefix + key),
	}); err != nil {
		return fmt.Errorf("state/dynamodb: unsee %q: %w", key, err)
	}
	return nil
}

// GetCheckpoint returns the opaque cursor state stored for source, or nil with
// no error when the source has never checkpointed.
//
// An empty checkpoint reads back as nil and is therefore indistinguishable from
// an absent one. Callers must treat "no checkpoint" and "empty checkpoint" as
// the same state — which is also what state/sqlite gives, so the two adapters
// agree.
func (s *Store) GetCheckpoint(ctx context.Context, source string) ([]byte, error) {
	if source == "" {
		return nil, ErrInvalidKey
	}
	out, err := s.client.GetItem(ctx, &dynamodb.GetItemInput{
		TableName:      &s.table,
		Key:            pkKey(CheckpointPrefix + source),
		ConsistentRead: boolPtr(true),
	})
	if err != nil {
		return nil, fmt.Errorf("state/dynamodb: get checkpoint %q: %w", source, err)
	}
	if out == nil || len(out.Item) == 0 {
		return nil, nil
	}
	av, ok := out.Item[AttrData]
	if !ok {
		return nil, nil // written with an empty payload; see PutCheckpoint
	}
	b, ok := av.(*types.AttributeValueMemberB)
	if !ok {
		return nil, fmt.Errorf("state/dynamodb: get checkpoint %q: %w: %s is not binary", source, ErrCorruptItem, AttrData)
	}
	if len(b.Value) == 0 {
		return nil, nil
	}
	return b.Value, nil
}

// PutCheckpoint replaces the cursor state for source. The payload is opaque:
// this store never parses it, so a crawler may evolve its checkpoint shape
// without a migration here.
//
// An empty or nil payload is stored by omitting the data attribute, so it reads
// back as nil — the same collapse state/sqlite performs by normalising nil to an
// empty blob.
func (s *Store) PutCheckpoint(ctx context.Context, source string, data []byte) error {
	if source == "" {
		return ErrInvalidKey
	}
	item := pkKey(CheckpointPrefix + source)
	item[AttrUpdatedAt] = numberValue(s.clk.Now().UnixNano())
	if len(data) > 0 {
		item[AttrData] = &types.AttributeValueMemberB{Value: data}
	}

	if _, err := s.client.PutItem(ctx, &dynamodb.PutItemInput{TableName: &s.table, Item: item}); err != nil {
		return fmt.Errorf("state/dynamodb: put checkpoint %q: %w", source, err)
	}
	return nil
}

// expiryUnixSeconds converts an instant plus a TTL into the unix SECONDS value
// DynamoDB's TTL feature requires.
//
// This is the conversion the parity checklist singles out. state/sqlite stores
// nanoseconds; writing that number here would place every expiry about thirty
// years in the future and no dedupe marker would ever be reaped.
//
// It rounds up, so the marker lives at least as long as asked rather than up to
// a second less.
//
// There is no overflow guard because none is reachable: time.Duration caps at
// about 292 years, and unix seconds do not overflow an int64 until far beyond
// that. state/sqlite does saturate, because its nanosecond representation runs
// out in the year 2262 and it converts the overflow into its "never expires"
// sentinel. Both behaviours mean the same thing for any TTL a caller would
// plausibly pass — permanent — so the divergence is only visible to a test.
func expiryUnixSeconds(now time.Time, ttl time.Duration) int64 {
	expiry := now.Add(ttl)
	secs := expiry.Unix()
	if expiry.Nanosecond() > 0 {
		secs++
	}
	return secs
}

// pkKey builds the one-attribute key map every operation addresses items with.
func pkKey(pk string) map[string]types.AttributeValue {
	return map[string]types.AttributeValue{AttrPK: &types.AttributeValueMemberS{Value: pk}}
}

// numberValue renders an integer as a DynamoDB N attribute. DynamoDB numbers are
// decimal strings on the wire, so an int64 survives exactly — unlike a float,
// which would lose nanosecond precision above 2^53.
func numberValue(n int64) types.AttributeValue {
	return &types.AttributeValueMemberN{Value: strconv.FormatInt(n, 10)}
}

// stringAttr reads an S attribute, returning "" when absent or of another type.
// A validator field that is missing is empty, not an error: that is exactly what
// state/sqlite's NOT NULL DEFAULT ” columns produce.
func stringAttr(item map[string]types.AttributeValue, name string) string {
	if av, ok := item[name].(*types.AttributeValueMemberS); ok {
		return av.Value
	}
	return ""
}

// numberAttr reads an N attribute as an int64. An absent attribute is zero; a
// present but unparseable one is ErrCorruptItem, because silently reading it as
// zero would date a validator to 1970 and disable conditional requests without
// saying so.
func numberAttr(item map[string]types.AttributeValue, name string) (int64, error) {
	av, ok := item[name]
	if !ok {
		return 0, nil
	}
	n, ok := av.(*types.AttributeValueMemberN)
	if !ok {
		return 0, fmt.Errorf("%w: %s is not a number", ErrCorruptItem, name)
	}
	v, err := strconv.ParseInt(n.Value, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%w: %s = %q: %v", ErrCorruptItem, name, n.Value, err)
	}
	return v, nil
}

func strPtr(s string) *string { return &s }
func boolPtr(b bool) *bool    { return &b }

// Compile-time proof that the implementation satisfies the contract.
var _ core.StateStore = (*Store)(nil)
