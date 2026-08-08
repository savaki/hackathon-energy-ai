package sqs

import (
	"context"
	"encoding/json"
	"strconv"
	"sync"
	"time"

	awssqs "github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/aws/aws-sdk-go-v2/service/sqs/types"

	"github.com/matt/energy-crawler/internal/core"
)

// fakeAPI records every call and returns scripted responses. It is the only
// "SQS" any test in this package talks to: no credentials, no network, no
// LocalStack.
type fakeAPI struct {
	mu sync.Mutex

	sendCalls    []*awssqs.SendMessageBatchInput
	receiveCalls []*awssqs.ReceiveMessageInput
	deleteCalls  []*awssqs.DeleteMessageInput
	visCalls     []*awssqs.ChangeMessageVisibilityInput

	// sendFn, when set, produces the response (or error) for the nth
	// SendMessageBatch call.
	sendFn func(n int, in *awssqs.SendMessageBatchInput) (*awssqs.SendMessageBatchOutput, error)
	// receiveOut is returned by ReceiveMessage.
	receiveOut *awssqs.ReceiveMessageOutput
	// receiveErr, deleteErr and visErr are returned verbatim when set.
	receiveErr error
	deleteErr  error
	visErr     error
}

func (f *fakeAPI) SendMessageBatch(_ context.Context, in *awssqs.SendMessageBatchInput, _ ...func(*awssqs.Options)) (*awssqs.SendMessageBatchOutput, error) {
	f.mu.Lock()
	n := len(f.sendCalls)
	f.sendCalls = append(f.sendCalls, in)
	fn := f.sendFn
	f.mu.Unlock()

	if fn != nil {
		return fn(n, in)
	}
	out := &awssqs.SendMessageBatchOutput{}
	for _, e := range in.Entries {
		out.Successful = append(out.Successful, types.SendMessageBatchResultEntry{Id: e.Id})
	}
	return out, nil
}

func (f *fakeAPI) ReceiveMessage(_ context.Context, in *awssqs.ReceiveMessageInput, _ ...func(*awssqs.Options)) (*awssqs.ReceiveMessageOutput, error) {
	f.mu.Lock()
	f.receiveCalls = append(f.receiveCalls, in)
	out, err := f.receiveOut, f.receiveErr
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if out == nil {
		out = &awssqs.ReceiveMessageOutput{}
	}
	return out, nil
}

func (f *fakeAPI) DeleteMessage(_ context.Context, in *awssqs.DeleteMessageInput, _ ...func(*awssqs.Options)) (*awssqs.DeleteMessageOutput, error) {
	f.mu.Lock()
	f.deleteCalls = append(f.deleteCalls, in)
	err := f.deleteErr
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return &awssqs.DeleteMessageOutput{}, nil
}

func (f *fakeAPI) ChangeMessageVisibility(_ context.Context, in *awssqs.ChangeMessageVisibilityInput, _ ...func(*awssqs.Options)) (*awssqs.ChangeMessageVisibilityOutput, error) {
	f.mu.Lock()
	f.visCalls = append(f.visCalls, in)
	err := f.visErr
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return &awssqs.ChangeMessageVisibilityOutput{}, nil
}

// batchSizes returns the entry count of each SendMessageBatch call, in order.
func (f *fakeAPI) batchSizes() []int {
	f.mu.Lock()
	defer f.mu.Unlock()
	sizes := make([]int, len(f.sendCalls))
	for i, c := range f.sendCalls {
		sizes[i] = len(c.Entries)
	}
	return sizes
}

// batchBytes returns the summed body length of each SendMessageBatch call.
func (f *fakeAPI) batchBytes() []int {
	f.mu.Lock()
	defer f.mu.Unlock()
	sizes := make([]int, len(f.sendCalls))
	for i, c := range f.sendCalls {
		for _, e := range c.Entries {
			sizes[i] += len(derefStr(e.MessageBody))
		}
	}
	return sizes
}

// sentJobs decodes every body the fake was asked to send, in call order.
//
// It unmarshals directly rather than going through DecodeJob: DecodeJob fills in
// a missing ID, which would make a test asserting that Enqueue derives IDs pass
// even if Enqueue did not.
func (f *fakeAPI) sentJobs(t testingT) []core.Job {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	var jobs []core.Job
	for _, c := range f.sendCalls {
		for _, e := range c.Entries {
			var job core.Job
			if err := json.Unmarshal([]byte(derefStr(e.MessageBody)), &job); err != nil {
				t.Fatalf("sent body was not valid JSON: %v", err)
			}
			jobs = append(jobs, job)
		}
	}
	return jobs
}

// testingT is the slice of *testing.T the helpers above need.
type testingT interface {
	Helper()
	Fatalf(format string, args ...any)
}

// fixedClock is a core.Clock frozen at a known instant, so EnqueuedAt stamping
// is assertable.
type fixedClock struct{ t time.Time }

func (c fixedClock) Now() time.Time                  { return c.t }
func (c fixedClock) Since(t time.Time) time.Duration { return c.t.Sub(t) }

// message builds a types.Message with an ApproximateReceiveCount attribute.
func message(id, handle, body string, receiveCount int) types.Message {
	m := types.Message{
		MessageId:     strPtr(id),
		ReceiptHandle: strPtr(handle),
		Body:          strPtr(body),
	}
	if receiveCount > 0 {
		m.Attributes = map[string]string{
			string(types.MessageSystemAttributeNameApproximateReceiveCount): strconv.Itoa(receiveCount),
		}
	}
	return m
}
