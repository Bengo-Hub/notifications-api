package app

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/bengobox/notifications-api/internal/modules/wapool"
	"github.com/bengobox/notifications-api/internal/testdb"
)

// Only a business that sends from the shared number can be given people who write to it.
func TestSharedNumberUsers(t *testing.T) {
	db := testdb.Open(t).Client
	ctx := context.Background()
	seed := func(useCase, status string) uuid.UUID {
		t.Helper()
		id := uuid.New()
		if err := db.Tenant.Create().SetID(id).SetSlug("turn-" + id.String()).SetName("Jane FBO").
			SetStatus(status).SetUseCase(useCase).Exec(ctx); err != nil {
			t.Fatal(err)
		}
		return id
	}
	shares, linked := seed("FBO", "active"), seed("fbo", "active")
	hasOwn := func(_ context.Context, tenantID string) (bool, error) { return tenantID == linked.String(), nil }
	ids := []uuid.UUID{seed("retail", "active"), seed("fbo", "suspended"), linked, shares, uuid.New()}
	cfg := wapool.Config{PhoneNumberID: "1", UseCases: []string{"fbo"}}

	got, err := sharedNumberUsers(ctx, db, hasOwn, cfg, ids)
	if err != nil || len(got) != 1 || got[0] != shares {
		t.Fatalf("got %v %v, want only %v", got, err, shares)
	}
	if got, err := sharedNumberUsers(ctx, db, hasOwn, cfg, nil); err != nil || len(got) != 0 {
		t.Fatalf("no credits anywhere: %v %v", got, err)
	}
}
