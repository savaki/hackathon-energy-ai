// Package local implements core.ObjectStore over a rooted directory tree.
//
// The key layout is the contract, not an implementation detail: an object key
// maps 1:1 to a relative path under the root, so
//
//	aws s3 sync ./data s3://energy-crawler-prod --exclude '*.tmp'
//
// is a complete migration with no transformation step. That property is why
// keys are validated rather than sanitised, why temporary files carry a .tmp
// suffix the sync command excludes, and why per-object metadata is persisted as
// a sidecar file instead of being dropped on the floor (S3 objects carry
// metadata; a POSIX file does not).
//
// Concurrency: a Store is safe for concurrent use. Concurrent Puts of the same
// key are last-writer-wins at the granularity of a whole object — never a
// blend of two writers' bytes — because every write lands in a private
// temporary file and is published with a single rename.
package local

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/matt/energy-crawler/internal/core"
)

const (
	// DefaultRoot is the directory used when New is given an empty root. It is
	// the directory named in the deployment docs as the sync source.
	DefaultRoot = "./data"

	// MetaSuffix is appended to an object key to form its metadata sidecar.
	// Keys ending in this suffix are rejected so the two namespaces cannot
	// collide.
	MetaSuffix = ".meta.json"

	// TempSuffix terminates every in-progress write. It matches the
	// `--exclude '*.tmp'` in the documented sync command, so a crash mid-write
	// can never publish a partial artifact to S3.
	TempSuffix = ".tmp"

	// MaxKeyLen mirrors the S3 object-key length limit. Rejecting longer keys
	// locally means a key that works on a laptop cannot fail in AWS.
	MaxKeyLen = 1024

	dirPerm  fs.FileMode = 0o755
	filePerm fs.FileMode = 0o644
)

// ErrInvalidKey is returned for keys that cannot map 1:1 onto a relative path
// under the store root: empty keys, absolute paths, keys containing "." or ".."
// elements, backslashes, control characters, or the reserved .tmp/.meta.json
// suffixes.
//
// Rejecting is deliberate. Silently rewriting "../../etc/passwd" into something
// safe would mean the key a crawler wrote is not the key it reads back, and the
// S3 adapter would then disagree with the local one about where an artifact
// lives.
var ErrInvalidKey = errors.New("invalid object key")

// ErrNotFound is returned by Get and Meta when a key does not exist. It wraps
// fs.ErrNotExist, so both errors.Is(err, local.ErrNotFound) and
// errors.Is(err, fs.ErrNotExist) work.
var ErrNotFound = fmt.Errorf("object not found: %w", fs.ErrNotExist)

// ErrPrefixConflict is returned when a key cannot exist because another key is
// in the way: "raw/a" and "raw/a/b" cannot both be objects on a filesystem,
// since the first is a file and the second needs it to be a directory.
//
// This is the one place the local store is strictly less permissive than S3,
// which has no directories and would happily hold both keys. It is surfaced as
// a distinct error rather than a raw ENOTDIR so the situation is diagnosable
// locally instead of being discovered as a divergence after deployment. The
// documented key layout never produces such a pair.
var ErrPrefixConflict = errors.New("key conflicts with an existing key prefix")

// Store is a core.ObjectStore backed by a directory tree.
type Store struct {
	root *os.Root
	path string
}

// New opens (creating it if necessary) the directory at root and returns a
// Store rooted there. An empty root means DefaultRoot.
//
// The returned Store holds an open handle on the directory; call Close when
// done. All file access goes through that handle, so even if key validation
// were bypassed the operating system would refuse to resolve a path outside the
// root.
func New(root string) (*Store, error) {
	if root == "" {
		root = DefaultRoot
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("store/local: resolve root %q: %w", root, err)
	}
	if err := os.MkdirAll(abs, dirPerm); err != nil {
		return nil, fmt.Errorf("store/local: create root %q: %w", abs, err)
	}
	r, err := os.OpenRoot(abs)
	if err != nil {
		return nil, fmt.Errorf("store/local: open root %q: %w", abs, err)
	}
	return &Store{root: r, path: abs}, nil
}

// Close releases the directory handle. It is safe to call once; subsequent
// operations on the Store will fail.
func (s *Store) Close() error { return s.root.Close() }

// Path returns the absolute path of the store root, e.g. for printing the
// `aws s3 sync` command a user should run.
func (s *Store) Path() string { return s.path }

// Put writes the contents of r to key, replacing any existing object.
//
// The write is atomic: bytes go to a temporary file which is fsynced and then
// renamed into place, so a crashed process leaves either the previous object or
// nothing at all — never a truncated artifact that a later run would treat as a
// complete capture.
//
// meta, when non-empty, is persisted as a JSON object in the sidecar
// key+".meta.json"; when empty, any existing sidecar is removed so stale
// metadata cannot outlive the object it described. The sidecar is written
// before the object, so an object that exists always has its final metadata
// alongside it.
func (s *Store) Put(ctx context.Context, key string, r io.Reader, meta map[string]string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := validateKey(key); err != nil {
		return fmt.Errorf("store/local: put %q: %w", key, err)
	}
	if r == nil {
		return fmt.Errorf("store/local: put %q: nil reader", key)
	}
	if info, err := s.root.Stat(key); err == nil && info.IsDir() {
		return fmt.Errorf("store/local: put %q: %w: it names an existing prefix", key, ErrPrefixConflict)
	}
	if err := s.mkdirFor(key); err != nil {
		return err
	}

	if err := s.writeMeta(ctx, key, meta); err != nil {
		return err
	}
	if err := s.writeAtomic(ctx, key, r); err != nil {
		return fmt.Errorf("store/local: put %q: %w", key, err)
	}
	return nil
}

// Get opens key for reading. The caller must close the returned reader.
// It returns an error wrapping ErrNotFound if the key does not exist.
func (s *Store) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := validateKey(key); err != nil {
		return nil, fmt.Errorf("store/local: get %q: %w", key, err)
	}
	f, err := s.root.Open(key)
	if err != nil {
		if isNotExist(err) {
			return nil, fmt.Errorf("store/local: get %q: %w", key, ErrNotFound)
		}
		return nil, fmt.Errorf("store/local: get %q: %w", key, err)
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("store/local: get %q: %w", key, err)
	}
	if info.IsDir() {
		// A directory is a key prefix, not an object. S3 has no such thing.
		_ = f.Close()
		return nil, fmt.Errorf("store/local: get %q: %w", key, ErrNotFound)
	}
	return f, nil
}

// Exists reports whether key names an existing object. A key that names a
// directory (a prefix) is not an object and reports false, matching S3, where
// prefixes are not addressable objects.
func (s *Store) Exists(ctx context.Context, key string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if err := validateKey(key); err != nil {
		return false, fmt.Errorf("store/local: exists %q: %w", key, err)
	}
	info, err := s.root.Stat(key)
	if err != nil {
		if isNotExist(err) {
			return false, nil
		}
		return false, fmt.Errorf("store/local: exists %q: %w", key, err)
	}
	return !info.IsDir(), nil
}

// List returns every object key beginning with prefix, in lexical order.
//
// prefix is a string prefix, exactly as in S3: it need not end at a path
// boundary, and "raw/ercot" matches both "raw/ercot/..." and "raw/ercotx/...".
// An empty prefix lists the whole store. Metadata sidecars and in-progress
// temporary files are never listed — they are implementation detail, not
// objects. A prefix matching nothing yields an empty slice and no error.
func (s *Store) List(ctx context.Context, prefix string) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := validatePrefix(prefix); err != nil {
		return nil, fmt.Errorf("store/local: list %q: %w", prefix, err)
	}

	// Walk only the subtree that can contain the prefix, not the whole store.
	dir := "."
	if i := strings.LastIndex(prefix, "/"); i >= 0 {
		dir = prefix[:i]
	}

	keys := []string{}
	err := fs.WalkDir(s.root.FS(), dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			// A prefix that does not exist yet is an empty listing, not a
			// failure; anything else is real.
			if isNotExist(err) {
				return fs.SkipAll
			}
			return err
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return nil // symlinks and devices are not objects
		}
		if isReserved(p) {
			return nil
		}
		if strings.HasPrefix(p, prefix) {
			keys = append(keys, p)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("store/local: list %q: %w", prefix, err)
	}
	slices.Sort(keys)
	return keys, nil
}

// Meta returns the metadata stored alongside key by Put. It returns a nil map
// and no error when the object exists but carries no metadata, and an error
// wrapping ErrNotFound when the object itself does not exist.
//
// This has no counterpart on core.ObjectStore: S3 returns metadata from
// HeadObject, and the sidecar exists so that the local store can answer the
// same question. Code shared between the two adapters should not depend on it.
func (s *Store) Meta(ctx context.Context, key string) (map[string]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := validateKey(key); err != nil {
		return nil, fmt.Errorf("store/local: meta %q: %w", key, err)
	}
	if ok, err := s.Exists(ctx, key); err != nil {
		return nil, err
	} else if !ok {
		return nil, fmt.Errorf("store/local: meta %q: %w", key, ErrNotFound)
	}

	b, err := s.root.ReadFile(key + MetaSuffix)
	if err != nil {
		if isNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("store/local: meta %q: %w", key, err)
	}
	var m map[string]string
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("store/local: meta %q: corrupt sidecar: %w", key, err)
	}
	return m, nil
}

// mkdirFor creates the parent directories of key, reporting a prefix conflict
// when an ancestor of the key is already an object.
func (s *Store) mkdirFor(key string) error {
	dir := path.Dir(key)
	if dir == "." {
		return nil
	}
	if err := s.root.MkdirAll(dir, dirPerm); err != nil {
		// MkdirAll succeeds when the directory already exists, so EEXIST here
		// means a non-directory is sitting on the path; ENOTDIR means the same
		// thing one level deeper.
		if errors.Is(err, fs.ErrExist) || errors.Is(err, syscall.ENOTDIR) {
			return fmt.Errorf("store/local: put %q: %w: an ancestor of it is an existing object", key, ErrPrefixConflict)
		}
		return fmt.Errorf("store/local: create %q: %w", dir, err)
	}
	return nil
}

// writeMeta persists (or clears) the sidecar for key.
func (s *Store) writeMeta(ctx context.Context, key string, meta map[string]string) error {
	sidecar := key + MetaSuffix
	if len(meta) == 0 {
		if err := s.root.Remove(sidecar); err != nil && !isNotExist(err) {
			return fmt.Errorf("store/local: clear metadata for %q: %w", key, err)
		}
		return nil
	}
	// encoding/json sorts map keys, so the sidecar is byte-stable across runs
	// and diffs cleanly in a synced bucket.
	b, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return fmt.Errorf("store/local: encode metadata for %q: %w", key, err)
	}
	if err := s.writeAtomic(ctx, sidecar, bytes.NewReader(append(b, '\n'))); err != nil {
		return fmt.Errorf("store/local: write metadata for %q: %w", key, err)
	}
	return nil
}

// writeAtomic streams r into a unique temporary file, fsyncs it, and renames it
// onto name.
func (s *Store) writeAtomic(ctx context.Context, name string, r io.Reader) (err error) {
	tmp := name + "." + rand.Text() + TempSuffix
	f, ferr := s.root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, filePerm)
	if ferr != nil {
		return fmt.Errorf("create temp file: %w", ferr)
	}

	published := false
	defer func() {
		if !published {
			_ = f.Close()
			if rmErr := s.root.Remove(tmp); rmErr != nil && !errors.Is(rmErr, fs.ErrNotExist) && err == nil {
				err = fmt.Errorf("remove temp file: %w", rmErr)
			}
		}
	}()

	if _, err := io.Copy(f, &ctxReader{ctx: ctx, r: r}); err != nil {
		return fmt.Errorf("write temp file: %w", err)
	}
	// fsync before rename: rename is atomic with respect to the directory
	// entry, but without the sync the file's contents may still be in flight
	// when the machine dies, publishing a name that points at zeroes.
	if err := f.Sync(); err != nil {
		return fmt.Errorf("sync temp file: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close temp file: %w", err)
	}
	published = true // f is closed; the deferred cleanup must not touch it again
	if err := s.root.Rename(tmp, name); err != nil {
		_ = s.root.Remove(tmp)
		return fmt.Errorf("publish temp file: %w", err)
	}
	return nil
}

// ctxReader aborts a long copy when the context is cancelled, so a Lambda that
// is out of time stops writing instead of racing its own deadline.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

// Read implements io.Reader, failing fast once the context is done.
func (c *ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// isNotExist reports whether err means "no object here".
//
// ENOTDIR is included because a key whose parent is an existing *file* (say
// "raw/a/b" when "raw/a" is an object) is a perfectly ordinary miss in a flat
// key space: S3 would report NoSuchKey, so this store must not report a
// filesystem error the caller has no way to interpret.
func isNotExist(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}

// isReserved reports whether a path belongs to the store's own bookkeeping
// rather than to the object namespace.
func isReserved(p string) bool {
	return strings.HasSuffix(p, TempSuffix) || strings.HasSuffix(p, MetaSuffix)
}

// validateKey enforces the 1:1 key-to-path mapping. See ErrInvalidKey.
func validateKey(key string) error {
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
		return fmt.Errorf("%w: %q and %q suffixes are reserved by the store", ErrInvalidKey, TempSuffix, MetaSuffix)
	}
	return nil
}

// validatePrefix applies the traversal rules to a List prefix, which unlike a
// key may be empty, may end in a slash, and may end mid-element.
func validatePrefix(prefix string) error {
	if prefix == "" {
		return nil
	}
	if len(prefix) > MaxKeyLen {
		return fmt.Errorf("%w: longer than %d bytes", ErrInvalidKey, MaxKeyLen)
	}
	return validatePathSyntax(prefix)
}

// validatePathSyntax holds the rules common to keys and prefixes.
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

// Compile-time proof that the implementation satisfies the contract.
var _ core.ObjectStore = (*Store)(nil)
