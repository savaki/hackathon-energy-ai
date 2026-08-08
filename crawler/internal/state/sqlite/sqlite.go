// Package sqlite implements core.StateStore on modernc.org/sqlite, the pure-Go
// SQLite driver.
//
// Pure Go is a hard requirement, not a preference: the same binary must
// cross-compile for Lambda arm64 with CGO_ENABLED=0, and a cgo driver would
// force a build container into the loop. Nothing in this package may import a
// cgo-linked dependency.
//
// The store holds small, hot metadata only — conditional-request validators,
// dedupe markers and per-source checkpoints. Artifacts belong in the object
// store; this is the DynamoDB-shaped part of the system, so its access patterns
// are deliberately restricted to single-key reads and writes.
package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"github.com/matt/energy-crawler/internal/clock"
	"github.com/matt/energy-crawler/internal/core"

	_ "modernc.org/sqlite" // registers the pure-Go "sqlite" driver
)

// DefaultPath is the database file used when Options.Path is empty.
//
// It sits outside ./data on purpose: ./data is what `aws s3 sync` uploads, and
// local runtime state has no business in the artifact bucket — DynamoDB
// replaces this file in AWS.
const DefaultPath = "./var/state.db"

// DefaultBusyTimeout is how long a statement waits for a competing writer
// before returning SQLITE_BUSY. SQLite serialises writers; the local runner
// runs a handful of goroutines, so a few seconds is generous.
const DefaultBusyTimeout = 5 * time.Second

// schemaVersion is written to PRAGMA user_version. Bump it alongside any
// migration so an old database can be recognised rather than misread.
const schemaVersion = 1

// neverExpires is the sentinel stored for dedupe markers created with a
// non-positive TTL.
const neverExpires int64 = math.MaxInt64

// ErrInvalidKey is returned when a key or source name is empty. An empty key
// would collapse unrelated records onto one row, which is the kind of silent
// cross-source contamination this store exists to prevent.
var ErrInvalidKey = errors.New("state/sqlite: empty key")

// Options configures Open.
type Options struct {
	// Path is the database file. Empty means DefaultPath. Parent directories
	// are created if missing.
	Path string
	// Clock supplies "now" for TTL arithmetic. Nil means the real clock.
	Clock core.Clock
	// BusyTimeout bounds how long a statement waits on a competing writer.
	// Zero means DefaultBusyTimeout.
	BusyTimeout time.Duration
}

// Store is a core.StateStore backed by a single SQLite file. It is safe for
// concurrent use by multiple goroutines.
type Store struct {
	db    *sql.DB
	clk   core.Clock
	path  string
	owned bool
}

// Open opens (creating it if necessary) the SQLite database described by opts
// and applies the schema. The caller must Close it.
//
//	st, err := sqlite.Open(sqlite.Options{Path: "./var/state.db"})
//	defer st.Close()
func Open(opts Options) (*Store, error) {
	path := opts.Path
	if path == "" {
		path = DefaultPath
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("state/sqlite: resolve %q: %w", path, err)
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return nil, fmt.Errorf("state/sqlite: create directory for %q: %w", abs, err)
	}

	busy := opts.BusyTimeout
	if busy <= 0 {
		busy = DefaultBusyTimeout
	}
	db, err := sql.Open("sqlite", dsn(abs, busy))
	if err != nil {
		return nil, fmt.Errorf("state/sqlite: open %q: %w", abs, err)
	}

	// One connection. SQLite serialises writers anyway, and a single connection
	// removes any chance of a lock-convoy or SQLITE_BUSY storm between the
	// runner's goroutines. It costs read parallelism the local runner does not
	// need; DynamoDB has no equivalent restriction.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)

	clk := opts.Clock
	if clk == nil {
		clk = clock.Real()
	}
	s := &Store{db: db, clk: clk, path: abs, owned: true}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("state/sqlite: connect to %q: %w", abs, err)
	}
	if err := s.migrate(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

// dsn builds the connection string. Pragmas are set per connection by the
// driver, so they cannot be forgotten by a later caller.
func dsn(path string, busy time.Duration) string {
	q := url.Values{}
	// WAL keeps readers from blocking the writer across process restarts.
	q.Add("_pragma", "journal_mode(WAL)")
	// NORMAL is the documented safe pairing with WAL: durable across process
	// crashes, which is the failure this store must survive.
	q.Add("_pragma", "synchronous(NORMAL)")
	q.Add("_pragma", fmt.Sprintf("busy_timeout(%d)", busy.Milliseconds()))
	q.Add("_pragma", "foreign_keys(1)")
	return "file:" + path + "?" + q.Encode()
}

// migrate creates the schema. Every statement is idempotent, so opening an
// existing database is a no-op.
func (s *Store) migrate(ctx context.Context) error {
	const stmts = `
CREATE TABLE IF NOT EXISTS validators (
	key           TEXT PRIMARY KEY,
	etag          TEXT NOT NULL DEFAULT '',
	last_modified TEXT NOT NULL DEFAULT '',
	content_hash  TEXT NOT NULL DEFAULT '',
	fetched_at    INTEGER NOT NULL
) STRICT;

CREATE TABLE IF NOT EXISTS seen (
	key           TEXT PRIMARY KEY,
	first_seen_at INTEGER NOT NULL,
	expires_at    INTEGER NOT NULL
) STRICT;

CREATE INDEX IF NOT EXISTS seen_expires_at ON seen (expires_at);

CREATE TABLE IF NOT EXISTS checkpoints (
	source     TEXT PRIMARY KEY,
	data       BLOB NOT NULL,
	updated_at INTEGER NOT NULL
) STRICT;
`
	if _, err := s.db.ExecContext(ctx, stmts); err != nil {
		return fmt.Errorf("state/sqlite: apply schema to %q: %w", s.path, err)
	}
	if _, err := s.db.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", schemaVersion)); err != nil {
		return fmt.Errorf("state/sqlite: set user_version on %q: %w", s.path, err)
	}
	return nil
}

// Close releases the database. It is safe to call more than once.
func (s *Store) Close() error {
	if !s.owned {
		return nil
	}
	s.owned = false
	if err := s.db.Close(); err != nil {
		return fmt.Errorf("state/sqlite: close %q: %w", s.path, err)
	}
	return nil
}

// Path returns the absolute path of the database file.
func (s *Store) Path() string { return s.path }

// GetValidator returns the stored conditional-request validator for key.
// The boolean is false, with no error, when nothing is stored.
func (s *Store) GetValidator(ctx context.Context, key string) (core.Validator, bool, error) {
	if key == "" {
		return core.Validator{}, false, ErrInvalidKey
	}
	var (
		v         core.Validator
		fetchedAt int64
	)
	err := s.db.QueryRowContext(ctx,
		`SELECT etag, last_modified, content_hash, fetched_at FROM validators WHERE key = ?`, key,
	).Scan(&v.ETag, &v.LastModified, &v.ContentHash, &fetchedAt)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return core.Validator{}, false, nil
	case err != nil:
		return core.Validator{}, false, fmt.Errorf("state/sqlite: get validator %q: %w", key, err)
	}
	v.FetchedAt = time.Unix(0, fetchedAt).UTC()
	return v, true, nil
}

// PutValidator stores the conditional-request validator for key, replacing any
// previous value. A zero v.FetchedAt is filled in from the clock, so a caller
// cannot accidentally store an unusable timestamp.
func (s *Store) PutValidator(ctx context.Context, key string, v core.Validator) error {
	if key == "" {
		return ErrInvalidKey
	}
	fetchedAt := v.FetchedAt
	if fetchedAt.IsZero() {
		fetchedAt = s.clk.Now()
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO validators (key, etag, last_modified, content_hash, fetched_at)
VALUES (?, ?, ?, ?, ?)
ON CONFLICT(key) DO UPDATE SET
	etag          = excluded.etag,
	last_modified = excluded.last_modified,
	content_hash  = excluded.content_hash,
	fetched_at    = excluded.fetched_at`,
		key, v.ETag, v.LastModified, v.ContentHash, fetchedAt.UnixNano())
	if err != nil {
		return fmt.Errorf("state/sqlite: put validator %q: %w", key, err)
	}
	return nil
}

// Seen reports whether key has already been marked, and marks it if not.
//
// It is atomic. Two workers handling the same at-least-once SQS delivery will
// both call this with the same key; exactly one receives false and does the
// work. That guarantee comes from performing the test and the claim in a single
// statement — a SELECT followed by an INSERT would interleave and let both
// callers believe they were first.
//
// The statement claims the key when no row exists, or when the existing row has
// expired. If an unexpired row is present the ON CONFLICT clause's WHERE fails,
// no row is written, RETURNING yields nothing, and the caller is told the key
// was already seen.
//
// A ttl of zero or less marks the key permanently.
func (s *Store) Seen(ctx context.Context, key string, ttl time.Duration) (bool, error) {
	if key == "" {
		return false, ErrInvalidKey
	}
	now := s.clk.Now().UnixNano()
	expires := neverExpires
	if ttl > 0 {
		// Saturate rather than wrap: a caller passing an enormous TTL means
		// "forever", not "some instant in the distant past".
		if e := s.clk.Now().Add(ttl); e.UnixNano() > now {
			expires = e.UnixNano()
		}
	}

	var claimed int
	err := s.db.QueryRowContext(ctx, `
INSERT INTO seen (key, first_seen_at, expires_at)
VALUES (?, ?, ?)
ON CONFLICT(key) DO UPDATE SET
	first_seen_at = excluded.first_seen_at,
	expires_at    = excluded.expires_at
WHERE seen.expires_at <= ?
RETURNING 1`, key, now, expires, now).Scan(&claimed)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return true, nil // a live marker exists: someone else got there first
	case err != nil:
		return false, fmt.Errorf("state/sqlite: seen %q: %w", key, err)
	}
	return false, nil
}

// Unsee releases a claim taken by Seen, allowing the key to be claimed again.
//
// Seen marks work as done before it is actually done, which is the only way to
// make the claim atomic against a concurrent worker. The consequence is that a
// worker which claims a key and then fails would silently skip that work until
// the TTL lapsed — losing a record with no error anywhere. Callers must
// therefore Unsee on every error path after a successful claim.
//
// Deleting a key that is absent is not an error: Unsee runs on failure paths,
// and a cleanup that itself fails when there is nothing to clean up is worse
// than useless.
//
// One caveat the interface cannot express: this releases the claim on the key,
// not "the caller's claim" specifically. If a worker's claim lapses by TTL and
// another worker re-claims the key before the first calls Unsee, the release
// discards the second worker's live claim. Distinguishing them would need a
// claim token that core.StateStore.Unsee has no parameter for. In practice the
// window requires an error path slower than the whole TTL, so keep dedupe TTLs
// comfortably longer than the job timeout.
func (s *Store) Unsee(ctx context.Context, key string) error {
	if key == "" {
		return ErrInvalidKey
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM seen WHERE key = ?`, key); err != nil {
		return fmt.Errorf("state/sqlite: unsee %q: %w", key, err)
	}
	return nil
}

// PurgeExpired deletes dedupe markers whose TTL has elapsed and returns how
// many were removed. Expired markers are already ignored by Seen; this only
// reclaims space, and is safe to call at any time.
func (s *Store) PurgeExpired(ctx context.Context) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM seen WHERE expires_at <= ?`, s.clk.Now().UnixNano())
	if err != nil {
		return 0, fmt.Errorf("state/sqlite: purge expired: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("state/sqlite: purge expired: %w", err)
	}
	return n, nil
}

// GetCheckpoint returns the opaque cursor state stored for source, or nil with
// no error when the source has never checkpointed.
//
// An empty checkpoint reads back as nil and is therefore indistinguishable from
// an absent one. Callers must treat "no checkpoint" and "empty checkpoint" as
// the same state — which is also what DynamoDB gives, so the two adapters
// agree.
func (s *Store) GetCheckpoint(ctx context.Context, source string) ([]byte, error) {
	if source == "" {
		return nil, ErrInvalidKey
	}
	var data []byte
	err := s.db.QueryRowContext(ctx, `SELECT data FROM checkpoints WHERE source = ?`, source).Scan(&data)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("state/sqlite: get checkpoint %q: %w", source, err)
	}
	return data, nil
}

// PutCheckpoint replaces the cursor state for source. The payload is opaque:
// this store never parses it, so a crawler may evolve its checkpoint shape
// without a migration here.
func (s *Store) PutCheckpoint(ctx context.Context, source string, data []byte) error {
	if source == "" {
		return ErrInvalidKey
	}
	if data == nil {
		// SQLite distinguishes NULL from an empty blob and the column is NOT
		// NULL; normalising here keeps "no data" and "empty data" the same
		// thing for callers, as they are in DynamoDB.
		data = []byte{}
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO checkpoints (source, data, updated_at)
VALUES (?, ?, ?)
ON CONFLICT(source) DO UPDATE SET
	data       = excluded.data,
	updated_at = excluded.updated_at`,
		source, data, s.clk.Now().UnixNano())
	if err != nil {
		return fmt.Errorf("state/sqlite: put checkpoint %q: %w", source, err)
	}
	return nil
}

// Compile-time proof that the implementation satisfies the contract.
var _ core.StateStore = (*Store)(nil)
