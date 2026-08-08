package dynamodb

import (
	"context"
	"fmt"
	"maps"
	"strconv"
	"sync"

	awsddb "github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

// fakeDDB is an in-memory stand-in for the parts of DynamoDB this package uses.
//
// The property that matters is that a conditional PutItem is evaluated and
// applied under one lock, exactly as the service does. That is what lets the
// contention test be a real test rather than a coincidence: if the adapter ever
// stopped sending a condition, or sent one this fake does not recognise, the
// test fails rather than passing by luck.
//
// No test in this package makes a network call.
type fakeDDB struct {
	mu    sync.Mutex
	items map[string]map[string]types.AttributeValue

	getCalls    int
	putCalls    int
	deleteCalls int

	// lastDelete records the most recent DeleteItemInput so a test can assert
	// that Unsee sends no condition expression.
	lastDelete *awsddb.DeleteItemInput
	// lastPut records the most recent PutItemInput.
	lastPut *awsddb.PutItemInput

	getErr    error
	putErr    error
	deleteErr error

	// beforePut runs inside PutItem before the lock is taken, so a test can
	// interleave callers deliberately.
	beforePut func()
}

func newFakeDDB() *fakeDDB {
	return &fakeDDB{items: map[string]map[string]types.AttributeValue{}}
}

// pkOf extracts the partition-key string from a key or item map.
func pkOf(m map[string]types.AttributeValue) (string, error) {
	av, ok := m[AttrPK]
	if !ok {
		return "", fmt.Errorf("item has no %s attribute", AttrPK)
	}
	s, ok := av.(*types.AttributeValueMemberS)
	if !ok {
		return "", fmt.Errorf("%s is not a string attribute", AttrPK)
	}
	return s.Value, nil
}

func (f *fakeDDB) GetItem(_ context.Context, in *awsddb.GetItemInput, _ ...func(*awsddb.Options)) (*awsddb.GetItemOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.getCalls++
	if f.getErr != nil {
		return nil, f.getErr
	}
	pk, err := pkOf(in.Key)
	if err != nil {
		return nil, err
	}
	item, ok := f.items[pk]
	if !ok {
		return &awsddb.GetItemOutput{}, nil
	}
	return &awsddb.GetItemOutput{Item: maps.Clone(item)}, nil
}

func (f *fakeDDB) PutItem(_ context.Context, in *awsddb.PutItemInput, _ ...func(*awsddb.Options)) (*awsddb.PutItemOutput, error) {
	if f.beforePut != nil {
		f.beforePut()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.putCalls++
	f.lastPut = in
	if f.putErr != nil {
		return nil, f.putErr
	}
	pk, err := pkOf(in.Item)
	if err != nil {
		return nil, err
	}

	if in.ConditionExpression != nil {
		ok, err := f.evalSeenCondition(*in.ConditionExpression, f.items[pk], in.ExpressionAttributeValues)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, &types.ConditionalCheckFailedException{
				Message: strPtr("The conditional request failed"),
			}
		}
	}
	f.items[pk] = maps.Clone(in.Item)
	return &awsddb.PutItemOutput{}, nil
}

// evalSeenCondition evaluates the one condition expression this package emits.
//
// It matches the expression by exact string. Anything else is an error rather
// than a silent pass, so a change to the adapter's condition cannot quietly
// turn the atomicity tests into no-ops.
func (f *fakeDDB) evalSeenCondition(expr string, existing, values map[string]types.AttributeValue) (bool, error) {
	if expr != seenCondition {
		return false, fmt.Errorf("fakeDDB: unrecognised condition expression %q", expr)
	}
	if existing == nil {
		return true, nil // attribute_not_exists(pk)
	}
	nowAV, ok := values[":now"].(*types.AttributeValueMemberN)
	if !ok {
		return false, fmt.Errorf("fakeDDB: condition is missing a numeric :now")
	}
	now, err := strconv.ParseInt(nowAV.Value, 10, 64)
	if err != nil {
		return false, fmt.Errorf("fakeDDB: :now = %q: %w", nowAV.Value, err)
	}
	expAV, ok := existing[AttrExpiresAt].(*types.AttributeValueMemberN)
	if !ok {
		// No TTL attribute: DynamoDB's comparison against a missing attribute is
		// false, so the marker is permanent.
		return false, nil
	}
	exp, err := strconv.ParseInt(expAV.Value, 10, 64)
	if err != nil {
		return false, fmt.Errorf("fakeDDB: %s = %q: %w", AttrExpiresAt, expAV.Value, err)
	}
	return exp <= now, nil
}

func (f *fakeDDB) DeleteItem(_ context.Context, in *awsddb.DeleteItemInput, _ ...func(*awsddb.Options)) (*awsddb.DeleteItemOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleteCalls++
	f.lastDelete = in
	if f.deleteErr != nil {
		return nil, f.deleteErr
	}
	if in.ConditionExpression != nil {
		// The contract requires Unsee to be unconditional; a conditional delete
		// here would be the bug the parity notes warn about.
		return nil, fmt.Errorf("fakeDDB: DeleteItem must not carry a condition expression, got %q", *in.ConditionExpression)
	}
	pk, err := pkOf(in.Key)
	if err != nil {
		return nil, err
	}
	delete(f.items, pk)
	return &awsddb.DeleteItemOutput{}, nil
}

// item returns a stored item by partition key, for assertions.
func (f *fakeDDB) item(pk string) (map[string]types.AttributeValue, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	it, ok := f.items[pk]
	if !ok {
		return nil, false
	}
	return maps.Clone(it), true
}

// numberOf reads a stored N attribute as an int64, for assertions.
func numberOf(t interface{ Fatalf(string, ...any) }, item map[string]types.AttributeValue, name string) int64 {
	av, ok := item[name]
	if !ok {
		t.Fatalf("item has no %s attribute", name)
	}
	n, ok := av.(*types.AttributeValueMemberN)
	if !ok {
		t.Fatalf("%s is not a number attribute", name)
	}
	v, err := strconv.ParseInt(n.Value, 10, 64)
	if err != nil {
		t.Fatalf("%s = %q: %v", name, n.Value, err)
	}
	return v
}
