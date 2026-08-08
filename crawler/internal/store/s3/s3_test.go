package s3

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"strings"
	"testing"

	"github.com/aws/smithy-go"
	"github.com/google/go-cmp/cmp"

	storelocal "github.com/matt/energy-crawler/internal/store/local"
)

const testBucket = "energy-crawler-test"

func newTestStore(t *testing.T, f *fakeS3) *Store {
	t.Helper()
	st, err := New(Options{Client: f, Bucket: testBucket})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return st
}

func TestNew_missingConfigurationIsRejected(t *testing.T) {
	t.Parallel()
	if _, err := New(Options{Bucket: testBucket}); !errors.Is(err, ErrNoClient) {
		t.Fatalf("New without a client: %v, want ErrNoClient", err)
	}
	if _, err := New(Options{Client: newFakeS3()}); !errors.Is(err, ErrNoBucket) {
		t.Fatalf("New without a bucket: %v, want ErrNoBucket", err)
	}
	if _, err := New(Options{Client: newFakeS3(), Bucket: "  "}); !errors.Is(err, ErrNoBucket) {
		t.Fatalf("New with a blank bucket: %v, want ErrNoBucket", err)
	}
}

// The whole point of the adapter: the key a crawler writes is the key S3 holds.
func TestPut_usesTheKeyVerbatimWithNoTransformation(t *testing.T) {
	t.Parallel()
	f := newFakeS3()
	st := newTestStore(t, f)

	const key = "raw/ercot/gis_large_gen/2026/03/01/9f86d081884c-GIS_Report.xlsx"
	if err := st.Put(context.Background(), key, strings.NewReader("bytes"), nil); err != nil {
		t.Fatalf("Put: %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.objects[key]; !ok {
		got := make([]string, 0, len(f.objects))
		for k := range f.objects {
			got = append(got, k)
		}
		t.Fatalf("object stored under %v, want exactly %q", got, key)
	}
}

func TestPutGet_roundTripsBytes(t *testing.T) {
	t.Parallel()
	f := newFakeS3()
	st := newTestStore(t, f)
	ctx := context.Background()

	const key = "raw/a/b/c.bin"
	want := "the quick brown fox\x00\x01binary"
	if err := st.Put(ctx, key, strings.NewReader(want), nil); err != nil {
		t.Fatalf("Put: %v", err)
	}
	rc, err := st.Get(ctx, key)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	defer rc.Close()
	got, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if string(got) != want {
		t.Fatalf("Get returned %q, want %q", got, want)
	}
}

func TestGet_missingKeyWrapsErrNotFoundAndFsErrNotExist(t *testing.T) {
	t.Parallel()
	st := newTestStore(t, newFakeS3())
	_, err := st.Get(context.Background(), "raw/nope")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get error = %v, want ErrNotFound", err)
	}
	// store/local.ErrNotFound wraps fs.ErrNotExist; callers use one errors.Is
	// across both adapters, so this must hold here too.
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Get error = %v, want it to wrap fs.ErrNotExist", err)
	}
}

func TestPut_nilReaderIsRejected(t *testing.T) {
	t.Parallel()
	f := newFakeS3()
	st := newTestStore(t, f)
	if err := st.Put(context.Background(), "raw/a", nil, nil); err == nil {
		t.Fatalf("Put with a nil reader should fail")
	}
	if len(f.objects) != 0 {
		t.Fatalf("nothing should have been written")
	}
}

// The documented divergence: S3 metadata keys are case-insensitive and come back
// lowercased, where the local store's sidecar preserves case exactly.
func TestMeta_keysAreCaseFoldedToLowercase(t *testing.T) {
	t.Parallel()
	f := newFakeS3()
	st := newTestStore(t, f)
	ctx := context.Background()

	const key = "raw/ercot/gis/2026/03/01/abc-report.xlsx"
	in := map[string]string{
		"Source-URL": "https://www.ercot.com/misapp/GetReports.do?reportTypeId=15933",
		"FetchedAt":  "2026-03-01T12:00:00Z",
		"sha256":     "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08",
	}
	if err := st.Put(ctx, key, strings.NewReader("x"), in); err != nil {
		t.Fatalf("Put: %v", err)
	}
	got, err := st.Meta(ctx, key)
	if err != nil {
		t.Fatalf("Meta: %v", err)
	}
	want := map[string]string{
		"source-url": in["Source-URL"],
		"fetchedat":  in["FetchedAt"],
		"sha256":     in["sha256"],
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Fatalf("Meta mismatch (-want +got):\n%s", diff)
	}
	if _, ok := got["Source-URL"]; ok {
		t.Fatalf("original case must not survive: S3 returns lowercased keys")
	}
}

func TestNormaliseMeta(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		in      map[string]string
		want    map[string]string
		wantErr bool
		errHas  string
	}{
		{name: "nil is nil", in: nil, want: nil},
		{name: "empty is nil", in: map[string]string{}, want: nil},
		{
			name: "keys are lowercased, values untouched",
			in:   map[string]string{"Source-URL": "https://X/Y", "Fetched_At": "2026"},
			want: map[string]string{"source-url": "https://X/Y", "fetched_at": "2026"},
		},
		{
			name: "same key in two cases with the same value collapses cleanly",
			in:   map[string]string{"a": "1", "A": "1"},
			want: map[string]string{"a": "1"},
		},
		{
			name:    "same key in two cases with different values is rejected",
			in:      map[string]string{"a": "1", "A": "2"},
			wantErr: true, errHas: "case-insensitive",
		},
		{name: "empty key is rejected", in: map[string]string{"": "v"}, wantErr: true},
		{name: "space in key is rejected", in: map[string]string{"a b": "v"}, wantErr: true, errHas: "header token"},
		{name: "colon in key is rejected", in: map[string]string{"a:b": "v"}, wantErr: true},
		{name: "non-ascii key is rejected", in: map[string]string{"héader": "v"}, wantErr: true},
		{name: "non-ascii value is rejected", in: map[string]string{"k": "café"}, wantErr: true, errHas: "US-ASCII"},
		{name: "newline in value is rejected", in: map[string]string{"k": "a\nb"}, wantErr: true},
		{name: "tab in value is rejected", in: map[string]string{"k": "a\tb"}, wantErr: true},
		{name: "empty value is allowed", in: map[string]string{"k": ""}, want: map[string]string{"k": ""}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := NormaliseMeta(tc.in)
			if tc.wantErr {
				if !errors.Is(err, ErrInvalidMetadata) {
					t.Fatalf("NormaliseMeta(%v) error = %v, want ErrInvalidMetadata", tc.in, err)
				}
				if tc.errHas != "" && !strings.Contains(err.Error(), tc.errHas) {
					t.Fatalf("error %q should mention %q", err, tc.errHas)
				}
				return
			}
			if err != nil {
				t.Fatalf("NormaliseMeta(%v): %v", tc.in, err)
			}
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Fatalf("mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestPut_unrepresentableMetadataIsRejectedBeforeAnythingIsWritten(t *testing.T) {
	t.Parallel()
	f := newFakeS3()
	st := newTestStore(t, f)
	err := st.Put(context.Background(), "raw/a", strings.NewReader("x"), map[string]string{"note": "café"})
	if !errors.Is(err, ErrInvalidMetadata) {
		t.Fatalf("Put error = %v, want ErrInvalidMetadata", err)
	}
	if len(f.objects) != 0 {
		t.Fatalf("no object should have been written")
	}
}

// Parity item 5: re-Put with no metadata must not leave the old metadata behind.
func TestPut_emptyMetadataClearsPreviousMetadata(t *testing.T) {
	t.Parallel()
	f := newFakeS3()
	st := newTestStore(t, f)
	ctx := context.Background()
	const key = "raw/a/b"

	if err := st.Put(ctx, key, strings.NewReader("1"), map[string]string{"source-url": "https://a"}); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if err := st.Put(ctx, key, strings.NewReader("2"), nil); err != nil {
		t.Fatalf("Put: %v", err)
	}
	got, err := st.Meta(ctx, key)
	if err != nil {
		t.Fatalf("Meta: %v", err)
	}
	if got != nil {
		t.Fatalf("Meta = %v, want nil after a Put with no metadata", got)
	}
}

func TestMeta_objectWithoutMetadataReturnsNilNil(t *testing.T) {
	t.Parallel()
	f := newFakeS3()
	f.seed("raw/a", "body", nil)
	st := newTestStore(t, f)

	got, err := st.Meta(context.Background(), "raw/a")
	if err != nil {
		t.Fatalf("Meta: %v", err)
	}
	if got != nil {
		t.Fatalf("Meta = %v, want nil", got)
	}
}

func TestMeta_missingObjectWrapsErrNotFound(t *testing.T) {
	t.Parallel()
	st := newTestStore(t, newFakeS3())
	if _, err := st.Meta(context.Background(), "raw/nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Meta error = %v, want ErrNotFound", err)
	}
}

func TestExists(t *testing.T) {
	t.Parallel()
	f := newFakeS3()
	f.seed("raw/ercot/2026/01/01/file.xlsx", "x", nil)
	st := newTestStore(t, f)
	ctx := context.Background()

	tests := []struct {
		name string
		key  string
		want bool
	}{
		{"present", "raw/ercot/2026/01/01/file.xlsx", true},
		{"absent", "raw/ercot/2026/01/01/other.xlsx", false},
		{"a prefix is not an object", "raw/ercot", false},
		{"a deeper prefix is not an object", "raw/ercot/2026", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := st.Exists(ctx, tc.key)
			if err != nil {
				t.Fatalf("Exists(%q): %v", tc.key, err)
			}
			if got != tc.want {
				t.Fatalf("Exists(%q) = %t, want %t", tc.key, got, tc.want)
			}
		})
	}
}

func TestExists_serviceErrorIsNotSwallowedAsFalse(t *testing.T) {
	t.Parallel()
	f := newFakeS3()
	f.headErr = errors.New("AccessDenied")
	st := newTestStore(t, f)
	if _, err := st.Exists(context.Background(), "raw/a"); err == nil {
		t.Fatalf("a permissions failure must not be reported as 'does not exist'")
	}
}

// ListObjectsV2 truncates at 1000 keys. A single-call implementation returns a
// silently partial answer for any real dataset.
func TestList_paginatesBeyondOnePage(t *testing.T) {
	t.Parallel()
	f := newFakeS3()
	f.pageSize = 10
	const n = 25
	for i := 0; i < n; i++ {
		f.seed(fmt.Sprintf("raw/ercot/gis/2026/03/%02d/part.bin", i), "x", nil)
	}
	st := newTestStore(t, f)

	got, err := st.List(context.Background(), "raw/ercot/")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(got) != n {
		t.Fatalf("List returned %d keys, want %d — pagination is not working", len(got), n)
	}
	if f.listCalls < 3 {
		t.Fatalf("expected at least 3 ListObjectsV2 calls for %d keys at page size %d, got %d", n, f.pageSize, f.listCalls)
	}
	for i := 1; i < len(got); i++ {
		if got[i-1] >= got[i] {
			t.Fatalf("List is not in lexical order at %d: %q >= %q", i, got[i-1], got[i])
		}
	}
	// Every call after the first must carry the previous page's continuation
	// token, or the "pagination" is really the same page fetched repeatedly.
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listInputs[0].ContinuationToken != nil {
		t.Fatalf("the first page must not send a continuation token")
	}
	for i := 1; i < len(f.listInputs); i++ {
		if f.listInputs[i].ContinuationToken == nil || *f.listInputs[i].ContinuationToken == "" {
			t.Fatalf("call %d sent no continuation token", i)
		}
	}
}

func TestList_requestsTheServiceMaximumPageSize(t *testing.T) {
	t.Parallel()
	f := newFakeS3()
	st := newTestStore(t, f)
	if _, err := st.List(context.Background(), ""); err != nil {
		t.Fatalf("List: %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	got := f.listInputs[0].MaxKeys
	if got == nil || *got != 1000 {
		t.Fatalf("MaxKeys = %v, want the ListObjectsV2 maximum of 1000", got)
	}
}

// HeadObject has no response body, so some paths surface a bare smithy API
// error rather than a typed *types.NotFound. Both must classify as a miss, or
// Exists reports an error where it should report false.
func TestIsNotFound_recognisesBareSmithyErrorCodes(t *testing.T) {
	t.Parallel()
	tests := []struct {
		code string
		want bool
	}{
		{"NoSuchKey", true},
		{"NotFound", true},
		{"404", true},
		{"AccessDenied", false},
		{"SlowDown", false},
	}
	for _, tc := range tests {
		t.Run(tc.code, func(t *testing.T) {
			t.Parallel()
			f := newFakeS3()
			f.headErr = &smithy.GenericAPIError{Code: tc.code, Message: "from a proxy"}
			st := newTestStore(t, f)

			got, err := st.Exists(context.Background(), "raw/a")
			if tc.want {
				if err != nil {
					t.Fatalf("Exists: %v, want a clean false for code %q", err, tc.code)
				}
				if got {
					t.Fatalf("Exists = true, want false for code %q", tc.code)
				}
				return
			}
			if err == nil {
				t.Fatalf("code %q must not be swallowed as 'does not exist'", tc.code)
			}
		})
	}
}

func TestGet_responseWithoutABodyIsAMiss(t *testing.T) {
	t.Parallel()
	f := newFakeS3()
	f.getReturnsNilBody = true
	f.seed("raw/a", "x", nil)
	st := newTestStore(t, f)
	if _, err := st.Get(context.Background(), "raw/a"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get error = %v, want ErrNotFound", err)
	}
}

// Parity item 3: List is a string prefix, not a directory walk.
func TestList_prefixIsAStringPrefixNotADirectoryBoundary(t *testing.T) {
	t.Parallel()
	f := newFakeS3()
	f.seed("raw/ercot/a", "x", nil)
	f.seed("raw/ercotx/b", "x", nil)
	f.seed("raw/other/c", "x", nil)
	st := newTestStore(t, f)

	got, err := st.List(context.Background(), "raw/ercot")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	want := []string{"raw/ercot/a", "raw/ercotx/b"}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Fatalf("List mismatch (-want +got):\n%s", diff)
	}
}

// A bucket populated by `aws s3 sync` from a local store carries its metadata
// sidecars. Listing them would double the apparent object count.
func TestList_excludesLocalStoreSidecarsAndTempFiles(t *testing.T) {
	t.Parallel()
	f := newFakeS3()
	f.seed("raw/a/file.xlsx", "x", nil)
	f.seed("raw/a/file.xlsx"+MetaSuffix, "{}", nil)
	f.seed("raw/a/file.xlsx.ABCDEF"+TempSuffix, "partial", nil)
	st := newTestStore(t, f)

	got, err := st.List(context.Background(), "raw/")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if diff := cmp.Diff([]string{"raw/a/file.xlsx"}, got); diff != "" {
		t.Fatalf("List mismatch (-want +got):\n%s", diff)
	}
}

func TestList_emptyResultIsAnEmptySliceNotNil(t *testing.T) {
	t.Parallel()
	st := newTestStore(t, newFakeS3())
	got, err := st.List(context.Background(), "raw/nothing/")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if got == nil {
		t.Fatalf("List returned nil, want an empty slice (store/local returns []string{})")
	}
	if len(got) != 0 {
		t.Fatalf("List = %v, want empty", got)
	}
}

func TestList_truncatedWithoutAContinuationTokenFailsInsteadOfLooping(t *testing.T) {
	t.Parallel()
	f := newFakeS3()
	f.pageSize = 1
	f.truncatedWithoutToken = true
	f.seed("raw/a", "x", nil)
	f.seed("raw/b", "x", nil)
	st := newTestStore(t, f)

	if _, err := st.List(context.Background(), "raw/"); !errors.Is(err, ErrListNotProgressing) {
		t.Fatalf("List error = %v, want ErrListNotProgressing", err)
	}
}

func TestList_serviceErrorIsWrapped(t *testing.T) {
	t.Parallel()
	sentinel := errors.New("throttled")
	f := newFakeS3()
	f.listErr = sentinel
	st := newTestStore(t, f)
	if _, err := st.List(context.Background(), ""); !errors.Is(err, sentinel) {
		t.Fatalf("List error = %v, want it to wrap %v", err, sentinel)
	}
}

func TestValidateKey(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		key     string
		wantErr bool
	}{
		{"ordinary artifact key", "raw/ercot/gis/2026/03/01/abc123def456-GIS.xlsx", false},
		{"ordinary record key", "records/ercot/gis/dt=2026-03-01/part-0000.jsonl.gz", false},
		{"manifest key", "manifest/ercot/run-123.json", false},
		{"single element", "file", false},
		{"empty", "", true},
		{"leading slash", "/raw/a", true},
		{"trailing slash", "raw/a/", true},
		{"dot element", "raw/./a", true},
		{"dotdot element", "raw/../a", true},
		{"leading dotdot", "../etc/passwd", true},
		{"empty element", "raw//a", true},
		{"backslash", `raw\a`, true},
		{"control character", "raw/a\x01b", true},
		{"del character", "raw/a\x7fb", true},
		{"reserved meta suffix", "raw/a" + MetaSuffix, true},
		{"reserved temp suffix", "raw/a" + TempSuffix, true},
		{"too long", strings.Repeat("a", MaxKeyLen+1), true},
		{"exactly at the limit", strings.Repeat("a", MaxKeyLen), false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := ValidateKey(tc.key)
			if tc.wantErr && !errors.Is(err, ErrInvalidKey) {
				t.Fatalf("ValidateKey(%q) = %v, want ErrInvalidKey", tc.key, err)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("ValidateKey(%q) = %v, want nil", tc.key, err)
			}
		})
	}
}

// The migration guarantee only holds if both adapters agree on which keys are
// legal. This asserts it against the real local store rather than against a
// restatement of its rules.
func TestValidateKey_agreesWithTheLocalStore(t *testing.T) {
	t.Parallel()
	local, err := storelocal.New(t.TempDir())
	if err != nil {
		t.Fatalf("local.New: %v", err)
	}
	t.Cleanup(func() { _ = local.Close() })

	keys := []string{
		"raw/ercot/gis/2026/03/01/abc-GIS.xlsx",
		"records/ercot/gis/dt=2026-03-01/part-0000.jsonl.gz",
		"manifest/ercot/run.json",
		"a",
		"",
		"/leading",
		"trailing/",
		"raw/./a",
		"raw/../a",
		"raw//a",
		`raw\a`,
		"raw/a\x01b",
		"raw/a" + MetaSuffix,
		"raw/a" + TempSuffix,
		strings.Repeat("a", MaxKeyLen+1),
	}
	for _, key := range keys {
		key := key
		t.Run(fmt.Sprintf("%q", key), func(t *testing.T) {
			t.Parallel()
			s3Err := ValidateKey(key)
			// Exists is the cheapest local operation that runs key validation and
			// nothing else.
			_, localErr := local.Exists(context.Background(), key)
			localRejected := errors.Is(localErr, storelocal.ErrInvalidKey)
			s3Rejected := errors.Is(s3Err, ErrInvalidKey)
			if localRejected != s3Rejected {
				t.Fatalf("key %q: local rejected=%t (%v), s3 rejected=%t (%v) — the adapters disagree",
					key, localRejected, localErr, s3Rejected, s3Err)
			}
		})
	}
}

func TestValidatePrefix(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		prefix  string
		wantErr bool
	}{
		{"empty lists everything", "", false},
		{"partial element", "raw/erc", false},
		{"trailing slash is fine for a prefix", "raw/ercot/", false},
		{"dotdot is still refused", "raw/../a", true},
		{"absolute is still refused", "/raw", true},
		{"too long", strings.Repeat("a", MaxKeyLen+1), true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := ValidatePrefix(tc.prefix)
			if tc.wantErr != (err != nil) {
				t.Fatalf("ValidatePrefix(%q) = %v, wantErr=%t", tc.prefix, err, tc.wantErr)
			}
		})
	}
}

func TestOperations_rejectInvalidKeysWithoutCallingTheService(t *testing.T) {
	t.Parallel()
	f := newFakeS3()
	st := newTestStore(t, f)
	ctx := context.Background()
	const bad = "../escape"

	if err := st.Put(ctx, bad, strings.NewReader("x"), nil); !errors.Is(err, ErrInvalidKey) {
		t.Fatalf("Put: %v, want ErrInvalidKey", err)
	}
	if _, err := st.Get(ctx, bad); !errors.Is(err, ErrInvalidKey) {
		t.Fatalf("Get: %v, want ErrInvalidKey", err)
	}
	if _, err := st.Meta(ctx, bad); !errors.Is(err, ErrInvalidKey) {
		t.Fatalf("Meta: %v, want ErrInvalidKey", err)
	}
	if _, err := st.Exists(ctx, bad); !errors.Is(err, ErrInvalidKey) {
		t.Fatalf("Exists: %v, want ErrInvalidKey", err)
	}
	if _, err := st.List(ctx, bad); !errors.Is(err, ErrInvalidKey) {
		t.Fatalf("List: %v, want ErrInvalidKey", err)
	}
	if f.listCalls != 0 || len(f.objects) != 0 {
		t.Fatalf("no service call should have been made")
	}
}

func TestOperations_respectACancelledContext(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	f := newFakeS3()
	st := newTestStore(t, f)

	if err := st.Put(ctx, "raw/a", strings.NewReader("x"), nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("Put: %v, want context.Canceled", err)
	}
	if _, err := st.Get(ctx, "raw/a"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Get: %v, want context.Canceled", err)
	}
	if _, err := st.Meta(ctx, "raw/a"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Meta: %v, want context.Canceled", err)
	}
	if _, err := st.Exists(ctx, "raw/a"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Exists: %v, want context.Canceled", err)
	}
	if _, err := st.List(ctx, "raw/"); !errors.Is(err, context.Canceled) {
		t.Fatalf("List: %v, want context.Canceled", err)
	}
}

// Documented divergence 3: S3 holds both, a filesystem cannot.
func TestPrefixConflict_isAcceptedHereAndRefusedLocally(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	st := newTestStore(t, newFakeS3())
	if err := st.Put(ctx, "raw/a", strings.NewReader("1"), nil); err != nil {
		t.Fatalf("Put raw/a: %v", err)
	}
	if err := st.Put(ctx, "raw/a/b", strings.NewReader("2"), nil); err != nil {
		t.Fatalf("S3 must accept both raw/a and raw/a/b: %v", err)
	}

	local, err := storelocal.New(t.TempDir())
	if err != nil {
		t.Fatalf("local.New: %v", err)
	}
	t.Cleanup(func() { _ = local.Close() })
	if err := local.Put(ctx, "raw/a", strings.NewReader("1"), nil); err != nil {
		t.Fatalf("local Put raw/a: %v", err)
	}
	if err := local.Put(ctx, "raw/a/b", strings.NewReader("2"), nil); !errors.Is(err, storelocal.ErrPrefixConflict) {
		t.Fatalf("local Put raw/a/b = %v, want ErrPrefixConflict — the local store is the stricter validator", err)
	}
}

func TestBucket(t *testing.T) {
	t.Parallel()
	st := newTestStore(t, newFakeS3())
	if st.Bucket() != testBucket {
		t.Fatalf("Bucket() = %q, want %q", st.Bucket(), testBucket)
	}
}
