package local_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/matt/energy-crawler/internal/store/local"
)

func newStore(t *testing.T) (*local.Store, string) {
	t.Helper()
	root := t.TempDir()
	s, err := local.New(root)
	if err != nil {
		t.Fatalf("New(%q) = %v", root, err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Errorf("Close() = %v", err)
		}
	})
	return s, root
}

func put(t *testing.T, s *local.Store, key, body string, meta map[string]string) {
	t.Helper()
	if err := s.Put(t.Context(), key, strings.NewReader(body), meta); err != nil {
		t.Fatalf("Put(%q) = %v", key, err)
	}
}

func get(t *testing.T, s *local.Store, key string) string {
	t.Helper()
	rc, err := s.Get(t.Context(), key)
	if err != nil {
		t.Fatalf("Get(%q) = %v", key, err)
	}
	defer rc.Close()
	b, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("ReadAll(%q) = %v", key, err)
	}
	return string(b)
}

func TestNew_emptyRootUsesDefault(t *testing.T) {
	// Not parallel: changes the process working directory.
	dir := t.TempDir()
	t.Chdir(dir)

	s, err := local.New("")
	if err != nil {
		t.Fatalf("New(\"\") = %v", err)
	}
	defer s.Close()

	want, err := filepath.Abs(filepath.Join(dir, "data"))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := filepath.EvalSymlinks(s.Path()); err != nil {
		t.Fatal(err)
	} else if wantEval, _ := filepath.EvalSymlinks(want); got != wantEval {
		t.Fatalf("Path() = %q, want %q", got, want)
	}
	if _, err := os.Stat(want); err != nil {
		t.Fatalf("default root was not created: %v", err)
	}
}

func TestNew_createsMissingRoot(t *testing.T) {
	t.Parallel()

	root := filepath.Join(t.TempDir(), "nested", "data")
	s, err := local.New(root)
	if err != nil {
		t.Fatalf("New(%q) = %v", root, err)
	}
	defer s.Close()

	if fi, err := os.Stat(root); err != nil || !fi.IsDir() {
		t.Fatalf("root %q not created as a directory: %v", root, err)
	}
}

func TestPutGet_roundTripsBytesVerbatim(t *testing.T) {
	t.Parallel()

	s, _ := newStore(t)
	tests := []struct {
		name string
		key  string
		body string
	}{
		{"top level", "manifest.json", `{"run":1}`},
		{"nested archive layout", "raw/ercot/gis_large_gen/2024/03/01/abc123def456-report.xlsx", "PK\x03\x04binary\x00bytes"},
		{"hive partitioned records", "records/ercot/gis/dt=2024-03-01/part-0000.jsonl.gz", "\x1f\x8bgzip"},
		{"empty object", "raw/empty", ""},
		{"key with spaces and unicode", "raw/tceq/permit application — 2024.pdf", "pdf"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			put(t, s, tc.key, tc.body, nil)
			if got := get(t, s, tc.key); got != tc.body {
				t.Fatalf("Get(%q) = %q, want %q", tc.key, got, tc.body)
			}
		})
	}
}

// The whole migration story depends on this: key -> relative path, unmodified.
func TestPut_keyMapsOneToOneOntoRelativePath(t *testing.T) {
	t.Parallel()

	s, root := newStore(t)
	const key = "raw/ercot/gis/2024/03/01/deadbeef-report.xlsx"
	put(t, s, key, "body", nil)

	onDisk := filepath.Join(root, filepath.FromSlash(key))
	b, err := os.ReadFile(onDisk)
	if err != nil {
		t.Fatalf("expected file at %q: %v", onDisk, err)
	}
	if string(b) != "body" {
		t.Fatalf("on-disk contents = %q, want %q", b, "body")
	}
}

func TestPut_overwriteReplacesContentAtomically(t *testing.T) {
	t.Parallel()

	s, _ := newStore(t)
	put(t, s, "raw/a", "first", nil)
	put(t, s, "raw/a", "second", nil)

	if got := get(t, s, "raw/a"); got != "second" {
		t.Fatalf("Get after overwrite = %q, want %q", got, "second")
	}
}

func TestPut_leavesNoTempFilesBehind(t *testing.T) {
	t.Parallel()

	s, root := newStore(t)
	put(t, s, "raw/a/b/c", "x", map[string]string{"k": "v"})

	var temps []string
	if err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && strings.HasSuffix(p, local.TempSuffix) {
			temps = append(temps, p)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(temps) != 0 {
		t.Fatalf("temp files left behind: %v", temps)
	}
}

// A failing reader models a crashed or aborted fetch: the object must not
// appear at all, and no temp file may be left for the sync command to trip on.
func TestPut_readerErrorPublishesNothing(t *testing.T) {
	t.Parallel()

	s, root := newStore(t)
	wantErr := errors.New("connection reset")
	err := s.Put(t.Context(), "raw/partial", &failingReader{after: 4, err: wantErr}, nil)
	if !errors.Is(err, wantErr) {
		t.Fatalf("Put error = %v, want it to wrap %v", err, wantErr)
	}

	if ok, err := s.Exists(t.Context(), "raw/partial"); err != nil || ok {
		t.Fatalf("Exists after failed Put = %v, %v; want false, nil", ok, err)
	}
	entries, err := os.ReadDir(filepath.Join(root, "raw"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		t.Fatalf("failed Put left %q behind", e.Name())
	}
}

func TestPut_existingObjectSurvivesAFailedOverwrite(t *testing.T) {
	t.Parallel()

	s, _ := newStore(t)
	put(t, s, "raw/a", "good", nil)

	if err := s.Put(t.Context(), "raw/a", &failingReader{after: 2, err: errors.New("boom")}, nil); err == nil {
		t.Fatal("Put with a failing reader returned nil error")
	}
	if got := get(t, s, "raw/a"); got != "good" {
		t.Fatalf("previous object was damaged: got %q, want %q", got, "good")
	}
}

func TestPut_cancelledContextIsRefused(t *testing.T) {
	t.Parallel()

	s, _ := newStore(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if err := s.Put(ctx, "raw/a", strings.NewReader("x"), nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("Put with cancelled context = %v, want context.Canceled", err)
	}
	if ok, _ := s.Exists(t.Context(), "raw/a"); ok {
		t.Fatal("cancelled Put created an object")
	}
}

func TestPut_nilReaderIsAnError(t *testing.T) {
	t.Parallel()

	s, _ := newStore(t)
	if err := s.Put(t.Context(), "raw/a", nil, nil); err == nil {
		t.Fatal("Put with a nil reader returned nil error")
	}
}

// Path traversal is a security boundary. Every one of these must be rejected,
// not rewritten into something safe.
func TestKeyValidation_rejectsTraversalAndReservedKeys(t *testing.T) {
	t.Parallel()

	badKeys := []struct {
		name string
		key  string
	}{
		{"parent escape", "../secrets.txt"},
		{"parent escape mid-path", "raw/../../etc/passwd"},
		{"parent escape trailing", "raw/ercot/.."},
		{"lone dot element", "raw/./a"},
		{"lone dot", "."},
		{"absolute unix path", "/etc/passwd"},
		{"absolute root", "/"},
		{"double slash", "raw//a"},
		{"trailing slash is a prefix", "raw/ercot/"},
		{"backslash separator", `raw\ercot\a`},
		{"windows drive", `C:\windows\system32`},
		{"empty key", ""},
		{"nul byte", "raw/a\x00b"},
		{"newline", "raw/a\nb"},
		{"reserved temp suffix", "raw/a" + local.TempSuffix},
		{"reserved meta suffix", "raw/a" + local.MetaSuffix},
		{"over length", strings.Repeat("a", local.MaxKeyLen+1)},
	}

	for _, tc := range badKeys {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s, root := newStore(t)
			ctx := t.Context()

			if err := s.Put(ctx, tc.key, strings.NewReader("pwned"), nil); !errors.Is(err, local.ErrInvalidKey) {
				t.Errorf("Put(%q) = %v, want ErrInvalidKey", tc.key, err)
			}
			if _, err := s.Get(ctx, tc.key); !errors.Is(err, local.ErrInvalidKey) {
				t.Errorf("Get(%q) = %v, want ErrInvalidKey", tc.key, err)
			}
			if _, err := s.Exists(ctx, tc.key); !errors.Is(err, local.ErrInvalidKey) {
				t.Errorf("Exists(%q) = %v, want ErrInvalidKey", tc.key, err)
			}
			if _, err := s.Meta(ctx, tc.key); !errors.Is(err, local.ErrInvalidKey) {
				t.Errorf("Meta(%q) = %v, want ErrInvalidKey", tc.key, err)
			}

			// Nothing may have been written anywhere under the root, and in
			// particular nothing outside it.
			entries, err := os.ReadDir(root)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 0 {
				t.Errorf("rejected key %q still created %d entries under the root", tc.key, len(entries))
			}
		})
	}
}

func TestListValidation_rejectsTraversalPrefixes(t *testing.T) {
	t.Parallel()

	s, _ := newStore(t)
	for _, prefix := range []string{"../", "raw/../..", "/raw", `raw\x`, "raw//"} {
		if _, err := s.List(t.Context(), prefix); !errors.Is(err, local.ErrInvalidKey) {
			t.Errorf("List(%q) = %v, want ErrInvalidKey", prefix, err)
		}
	}
}

// A symlink planted inside the root must not become a way out of it.
func TestGet_doesNotFollowSymlinkOutOfRoot(t *testing.T) {
	t.Parallel()

	s, root := newStore(t)
	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("classified"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	if _, err := s.Get(t.Context(), "escape"); err == nil {
		t.Fatal("Get followed a symlink pointing outside the store root")
	}
	keys, err := s.List(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 0 {
		t.Fatalf("List returned %v, want no keys (a symlink is not an object)", keys)
	}
}

// S3 would hold both "raw/a" and "raw/a/b"; a filesystem cannot. The
// divergence must be a named, diagnosable error rather than a raw errno.
func TestPut_prefixConflictIsReportedExplicitly(t *testing.T) {
	t.Parallel()

	t.Run("ancestor is an existing object", func(t *testing.T) {
		t.Parallel()

		s, _ := newStore(t)
		put(t, s, "raw/a", "x", nil)

		err := s.Put(t.Context(), "raw/a/b", strings.NewReader("y"), nil)
		if !errors.Is(err, local.ErrPrefixConflict) {
			t.Fatalf("Put = %v, want ErrPrefixConflict", err)
		}
		if got := get(t, s, "raw/a"); got != "x" {
			t.Fatalf("existing object damaged: %q", got)
		}
	})

	t.Run("key names an existing prefix", func(t *testing.T) {
		t.Parallel()

		s, _ := newStore(t)
		put(t, s, "raw/a/b", "x", nil)

		err := s.Put(t.Context(), "raw/a", strings.NewReader("y"), nil)
		if !errors.Is(err, local.ErrPrefixConflict) {
			t.Fatalf("Put = %v, want ErrPrefixConflict", err)
		}
		if got := get(t, s, "raw/a/b"); got != "x" {
			t.Fatalf("existing object damaged: %q", got)
		}
	})
}

func TestGet_missingKeyReportsNotFound(t *testing.T) {
	t.Parallel()

	s, _ := newStore(t)
	_, err := s.Get(t.Context(), "raw/missing")
	if !errors.Is(err, local.ErrNotFound) {
		t.Fatalf("Get(missing) = %v, want ErrNotFound", err)
	}
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Get(missing) = %v, want it to also match fs.ErrNotExist", err)
	}
}

func TestGet_directoryIsNotAnObject(t *testing.T) {
	t.Parallel()

	s, _ := newStore(t)
	put(t, s, "raw/ercot/a", "x", nil)

	if _, err := s.Get(t.Context(), "raw/ercot"); !errors.Is(err, local.ErrNotFound) {
		t.Fatalf("Get(directory) = %v, want ErrNotFound", err)
	}
	if ok, err := s.Exists(t.Context(), "raw/ercot"); err != nil || ok {
		t.Fatalf("Exists(directory) = %v, %v; want false, nil", ok, err)
	}
}

func TestExists(t *testing.T) {
	t.Parallel()

	s, _ := newStore(t)
	put(t, s, "raw/present", "x", nil)

	tests := []struct {
		key  string
		want bool
	}{
		{"raw/present", true},
		{"raw/absent", false},
		{"raw/present/deeper", false},
	}
	for _, tc := range tests {
		got, err := s.Exists(t.Context(), tc.key)
		if err != nil {
			t.Errorf("Exists(%q) = _, %v", tc.key, err)
			continue
		}
		if got != tc.want {
			t.Errorf("Exists(%q) = %v, want %v", tc.key, got, tc.want)
		}
	}
}

func TestList(t *testing.T) {
	t.Parallel()

	s, _ := newStore(t)
	keys := []string{
		"raw/ercot/gis/2024/03/01/a.xlsx",
		"raw/ercot/gis/2024/03/02/b.xlsx",
		"raw/ercotx/other.xlsx",
		"raw/puct/filings/c.json",
		"records/ercot/gis/dt=2024-03-01/part-0000.jsonl.gz",
		"manifest.json",
	}
	for _, k := range keys {
		put(t, s, k, "x", map[string]string{"source_url": "https://example.test/" + k})
	}

	tests := []struct {
		name   string
		prefix string
		want   []string
	}{
		{
			name:   "empty prefix lists everything",
			prefix: "",
			want: []string{
				"manifest.json",
				"raw/ercot/gis/2024/03/01/a.xlsx",
				"raw/ercot/gis/2024/03/02/b.xlsx",
				"raw/ercotx/other.xlsx",
				"raw/puct/filings/c.json",
				"records/ercot/gis/dt=2024-03-01/part-0000.jsonl.gz",
			},
		},
		{
			name:   "directory prefix",
			prefix: "raw/ercot/",
			want: []string{
				"raw/ercot/gis/2024/03/01/a.xlsx",
				"raw/ercot/gis/2024/03/02/b.xlsx",
			},
		},
		{
			name:   "string prefix crosses a name boundary like S3",
			prefix: "raw/ercot",
			want: []string{
				"raw/ercot/gis/2024/03/01/a.xlsx",
				"raw/ercot/gis/2024/03/02/b.xlsx",
				"raw/ercotx/other.xlsx",
			},
		},
		{
			name:   "partial file name",
			prefix: "records/ercot/gis/dt=2024-03-01/part-",
			want:   []string{"records/ercot/gis/dt=2024-03-01/part-0000.jsonl.gz"},
		},
		{name: "no matches", prefix: "raw/nonesuch", want: []string{}},
		{name: "missing top level directory", prefix: "nope/at/all", want: []string{}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := s.List(t.Context(), tc.prefix)
			if err != nil {
				t.Fatalf("List(%q) = %v", tc.prefix, err)
			}
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Fatalf("List(%q) mismatch (-want +got):\n%s", tc.prefix, diff)
			}
		})
	}
}

func TestList_emptyStoreReturnsEmptySliceNotNil(t *testing.T) {
	t.Parallel()

	s, _ := newStore(t)
	got, err := s.List(t.Context(), "")
	if err != nil {
		t.Fatalf("List = %v", err)
	}
	if got == nil {
		t.Fatal("List returned nil, want an empty slice")
	}
	if len(got) != 0 {
		t.Fatalf("List = %v, want empty", got)
	}
}

func TestList_ignoresStrayTempFiles(t *testing.T) {
	t.Parallel()

	s, root := newStore(t)
	put(t, s, "raw/a", "x", nil)
	// Simulate a crash mid-write by a previous process.
	if err := os.WriteFile(filepath.Join(root, "raw", "b.ABCDEF"+local.TempSuffix), []byte("half"), 0o644); err != nil {
		t.Fatal(err)
	}

	got, err := s.List(t.Context(), "")
	if err != nil {
		t.Fatalf("List = %v", err)
	}
	if diff := cmp.Diff([]string{"raw/a"}, got); diff != "" {
		t.Fatalf("List mismatch (-want +got):\n%s", diff)
	}
}

func TestMeta_roundTripsThroughSidecar(t *testing.T) {
	t.Parallel()

	s, root := newStore(t)
	meta := map[string]string{
		"source_url":   "https://www.ercot.com/misapp/report.xlsx",
		"content_type": "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
		"fetched_at":   "2024-03-01T12:00:00Z",
	}
	put(t, s, "raw/a.xlsx", "body", meta)

	got, err := s.Meta(t.Context(), "raw/a.xlsx")
	if err != nil {
		t.Fatalf("Meta = %v", err)
	}
	if diff := cmp.Diff(meta, got); diff != "" {
		t.Fatalf("Meta mismatch (-want +got):\n%s", diff)
	}

	sidecar := filepath.Join(root, "raw", "a.xlsx"+local.MetaSuffix)
	if _, err := os.Stat(sidecar); err != nil {
		t.Fatalf("sidecar not written at %q: %v", sidecar, err)
	}
	// The sidecar must never appear as an object in its own right.
	keys, err := s.List(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff([]string{"raw/a.xlsx"}, keys); diff != "" {
		t.Fatalf("List mismatch (-want +got):\n%s", diff)
	}
}

func TestMeta_absentWhenNoMetadataWasSupplied(t *testing.T) {
	t.Parallel()

	s, _ := newStore(t)
	put(t, s, "raw/a", "body", nil)

	got, err := s.Meta(t.Context(), "raw/a")
	if err != nil {
		t.Fatalf("Meta = %v", err)
	}
	if got != nil {
		t.Fatalf("Meta = %v, want nil", got)
	}
}

// Stale metadata outliving the object it described would be a silent lie about
// provenance.
func TestPut_overwriteWithoutMetaClearsTheSidecar(t *testing.T) {
	t.Parallel()

	s, root := newStore(t)
	put(t, s, "raw/a", "v1", map[string]string{"etag": "abc"})
	put(t, s, "raw/a", "v2", nil)

	got, err := s.Meta(t.Context(), "raw/a")
	if err != nil {
		t.Fatalf("Meta = %v", err)
	}
	if got != nil {
		t.Fatalf("Meta = %v, want nil after an overwrite with no metadata", got)
	}
	if _, err := os.Stat(filepath.Join(root, "raw", "a"+local.MetaSuffix)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("sidecar still present: %v", err)
	}
}

func TestPut_overwriteReplacesMetadata(t *testing.T) {
	t.Parallel()

	s, _ := newStore(t)
	put(t, s, "raw/a", "v1", map[string]string{"etag": "one", "gone": "yes"})
	put(t, s, "raw/a", "v2", map[string]string{"etag": "two"})

	got, err := s.Meta(t.Context(), "raw/a")
	if err != nil {
		t.Fatalf("Meta = %v", err)
	}
	if diff := cmp.Diff(map[string]string{"etag": "two"}, got); diff != "" {
		t.Fatalf("Meta mismatch (-want +got):\n%s", diff)
	}
}

func TestMeta_missingObjectReportsNotFound(t *testing.T) {
	t.Parallel()

	s, _ := newStore(t)
	if _, err := s.Meta(t.Context(), "raw/missing"); !errors.Is(err, local.ErrNotFound) {
		t.Fatalf("Meta(missing) = %v, want ErrNotFound", err)
	}
}

func TestMeta_corruptSidecarIsReportedNotIgnored(t *testing.T) {
	t.Parallel()

	s, root := newStore(t)
	put(t, s, "raw/a", "body", map[string]string{"k": "v"})
	if err := os.WriteFile(filepath.Join(root, "raw", "a"+local.MetaSuffix), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := s.Meta(t.Context(), "raw/a"); err == nil {
		t.Fatal("Meta on a corrupt sidecar returned nil error")
	}
}

// Two writers racing on the same key must produce one of the two bodies whole,
// never an interleaving of both.
func TestPut_concurrentWritersNeverBlendContent(t *testing.T) {
	t.Parallel()

	s, _ := newStore(t)
	const (
		writers = 8
		size    = 64 * 1024
	)
	bodies := make([]string, writers)
	for i := range bodies {
		bodies[i] = strings.Repeat(string(rune('a'+i)), size)
	}

	var wg sync.WaitGroup
	wg.Add(writers)
	for i := range writers {
		go func() {
			defer wg.Done()
			if err := s.Put(t.Context(), "raw/contended", strings.NewReader(bodies[i]), map[string]string{"writer": bodies[i][:1]}); err != nil {
				t.Errorf("Put from writer %d = %v", i, err)
			}
		}()
	}
	wg.Wait()

	got := get(t, s, "raw/contended")
	if !slicesContains(bodies, got) {
		t.Fatalf("Get returned a body matching no single writer (len %d, first byte %q)", len(got), got[:1])
	}
}

func TestStore_concurrentMixedOperationsAreRaceFree(t *testing.T) {
	t.Parallel()

	s, _ := newStore(t)
	put(t, s, "raw/seed", "x", nil)

	var wg sync.WaitGroup
	wg.Add(24)
	for i := range 8 {
		go func() {
			defer wg.Done()
			key := "raw/w" + string(rune('a'+i))
			for range 10 {
				if err := s.Put(t.Context(), key, bytes.NewReader([]byte("payload")), map[string]string{"i": "1"}); err != nil {
					t.Errorf("Put = %v", err)
					return
				}
			}
		}()
		go func() {
			defer wg.Done()
			for range 10 {
				if _, err := s.List(t.Context(), "raw/"); err != nil {
					t.Errorf("List = %v", err)
					return
				}
			}
		}()
		go func() {
			defer wg.Done()
			for range 10 {
				if _, err := s.Exists(t.Context(), "raw/seed"); err != nil {
					t.Errorf("Exists = %v", err)
					return
				}
			}
		}()
	}
	wg.Wait()
}

func slicesContains(haystack []string, needle string) bool {
	for _, h := range haystack {
		if h == needle {
			return true
		}
	}
	return false
}

// failingReader yields `after` bytes and then fails, modelling a truncated
// download.
type failingReader struct {
	after int
	err   error
	n     int
}

func (f *failingReader) Read(p []byte) (int, error) {
	if f.n >= f.after {
		return 0, f.err
	}
	n := min(len(p), f.after-f.n)
	for i := range n {
		p[i] = 'x'
	}
	f.n += n
	return n, nil
}
