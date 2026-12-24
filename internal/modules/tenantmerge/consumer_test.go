package tenantmerge

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/google/uuid"
	"go.uber.org/zap"
)

type fakeSteps struct {
	err    error
	failed []string
}

func (f *fakeSteps) Handle(context.Context, Request) (Result, error) { return Result{}, f.err }
func (f *fakeSteps) Fail(_ context.Context, _ Request, reason string) error {
	f.failed = append(f.failed, reason)
	return nil
}

func TestConsumerRetriesThenAnswersFailed(t *testing.T) {
	raw, _ := json.Marshal(map[string]any{"payload": map[string]any{
		"merge_id": uuid.New(), "source_tenant_id": uuid.New(), "target_tenant_id": uuid.New(),
		"steps": []map[string]any{{"service": StepName}},
	}})
	ctx := context.Background()

	busy := &fakeSteps{err: errors.New("database busy")}
	c := NewConsumer(zap.NewNop(), busy)
	if err := c.handle(ctx, raw, 1); err == nil || len(busy.failed) != 0 {
		t.Fatalf("first delivery: %v, failed %v; want a retry", err, busy.failed)
	}
	if err := c.handle(ctx, raw, maxDeliver); err != nil || len(busy.failed) != 1 {
		t.Fatalf("last delivery: %v, failed %v; want answered failed", err, busy.failed)
	}

	owner := &fakeSteps{err: ErrCannotMerge}
	if err := NewConsumer(zap.NewNop(), owner).handle(ctx, raw, 1); err != nil || len(owner.failed) != 1 {
		t.Fatalf("cannot merge: %v, failed %v; want answered failed at once", err, owner.failed)
	}

	if err := c.handle(ctx, []byte("not json"), 1); err != nil {
		t.Fatalf("a malformed request is dropped, got %v", err)
	}
}
