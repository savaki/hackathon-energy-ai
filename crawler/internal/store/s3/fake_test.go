package s3

import (
	"bytes"
	"context"
	"io"
	"sort"
	"strings"
	"sync"

	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

// fakeS3 is an in-memory stand-in for the parts of S3 this package uses. It
// reproduces the behaviour that matters for parity — flat keys, lowercased
// metadata, 1000-key pagination, NoSuchKey/NotFound errors — and nothing else.
// No test in this package makes a network call.
type fakeS3 struct {
	mu      sync.Mutex
	objects map[string]fakeObject

	// pageSize overrides the number of keys returned per ListObjectsV2 call so
	// pagination is testable without storing 1001 objects.
	pageSize int
	// listCalls counts ListObjectsV2 invocations, to prove pagination happened.
	listCalls int
	// listInputs records every ListObjectsV2 input, so the requested page size
	// and continuation tokens are assertable.
	listInputs []*awss3.ListObjectsV2Input
	// truncatedWithoutToken makes the fake report a truncated listing and then
	// withhold the continuation token, the one condition that could loop forever.
	truncatedWithoutToken bool

	// getReturnsNilBody makes GetObject succeed with no body, a shape the SDK
	// should never produce but which must not be dereferenced blindly.
	getReturnsNilBody bool

	putErr  error
	getErr  error
	headErr error
	listErr error
}

type fakeObject struct {
	body []byte
	meta map[string]string
}

func newFakeS3() *fakeS3 {
	return &fakeS3{objects: map[string]fakeObject{}, pageSize: 1000}
}

// seed stores an object directly, bypassing Put's validation.
func (f *fakeS3) seed(key string, body string, meta map[string]string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	// S3 lowercases user metadata keys on the way out, whatever was sent.
	lowered := map[string]string{}
	for k, v := range meta {
		lowered[strings.ToLower(k)] = v
	}
	f.objects[key] = fakeObject{body: []byte(body), meta: lowered}
}

func (f *fakeS3) PutObject(_ context.Context, in *awss3.PutObjectInput, _ ...func(*awss3.Options)) (*awss3.PutObjectOutput, error) {
	f.mu.Lock()
	err := f.putErr
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if in.Body != nil {
		if _, cErr := io.Copy(&buf, in.Body); cErr != nil {
			return nil, cErr
		}
	}
	// The service treats metadata keys case-insensitively and hands them back
	// lowercased; the fake must too, or a case-folding test would be vacuous.
	lowered := map[string]string{}
	for k, v := range in.Metadata {
		lowered[strings.ToLower(k)] = v
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	// PutObject replaces the object wholesale, metadata included.
	f.objects[*in.Key] = fakeObject{body: buf.Bytes(), meta: lowered}
	return &awss3.PutObjectOutput{}, nil
}

func (f *fakeS3) GetObject(_ context.Context, in *awss3.GetObjectInput, _ ...func(*awss3.Options)) (*awss3.GetObjectOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.getErr != nil {
		return nil, f.getErr
	}
	obj, ok := f.objects[*in.Key]
	if !ok {
		return nil, &types.NoSuchKey{Message: strPtr("The specified key does not exist.")}
	}
	if f.getReturnsNilBody {
		return &awss3.GetObjectOutput{}, nil
	}
	return &awss3.GetObjectOutput{Body: io.NopCloser(bytes.NewReader(obj.body))}, nil
}

func (f *fakeS3) HeadObject(_ context.Context, in *awss3.HeadObjectInput, _ ...func(*awss3.Options)) (*awss3.HeadObjectOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.headErr != nil {
		return nil, f.headErr
	}
	obj, ok := f.objects[*in.Key]
	if !ok {
		// HEAD has no response body, so the SDK cannot decode a specific error
		// shape and returns *types.NotFound. Reproducing that exactly is the
		// point of this branch.
		return nil, &types.NotFound{Message: strPtr("Not Found")}
	}
	out := &awss3.HeadObjectOutput{}
	if len(obj.meta) > 0 {
		out.Metadata = map[string]string{}
		for k, v := range obj.meta {
			out.Metadata[k] = v
		}
	}
	return out, nil
}

func (f *fakeS3) ListObjectsV2(_ context.Context, in *awss3.ListObjectsV2Input, _ ...func(*awss3.Options)) (*awss3.ListObjectsV2Output, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listErr != nil {
		return nil, f.listErr
	}
	f.listCalls++
	// Copy the input: the caller reuses one struct across pages, mutating the
	// continuation token, so retaining the pointer would record the last state
	// N times.
	cp := *in
	f.listInputs = append(f.listInputs, &cp)

	prefix := ""
	if in.Prefix != nil {
		prefix = *in.Prefix
	}
	all := make([]string, 0, len(f.objects))
	for k := range f.objects {
		if strings.HasPrefix(k, prefix) {
			all = append(all, k)
		}
	}
	sort.Strings(all) // S3 lists in lexicographic UTF-8 order

	start := 0
	if in.ContinuationToken != nil {
		// The token is the key to resume after.
		start = sort.SearchStrings(all, *in.ContinuationToken)
	}
	end := min(start+f.pageSize, len(all))

	out := &awss3.ListObjectsV2Output{}
	for _, k := range all[start:end] {
		key := k
		out.Contents = append(out.Contents, types.Object{Key: &key})
	}
	if end < len(all) {
		truncated := true
		out.IsTruncated = &truncated
		if !f.truncatedWithoutToken {
			next := all[end]
			out.NextContinuationToken = &next
		}
	}
	return out, nil
}

func strPtr(s string) *string { return &s }
