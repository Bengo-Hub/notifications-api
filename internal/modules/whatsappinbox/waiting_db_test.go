package whatsappinbox

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/bengobox/notifications-api/internal/testdb"
)

func TestWaitingChatsAreTheUnansweredOnesOnThatNumber(t *testing.T) {
	db := testdb.Open(t)
	pool := db.Pool(t)
	ctx := context.Background()
	svc := NewService(db.Client, nil, nil, nil, eventsCfgZero, zap.NewNop())
	tenant := uuid.New()
	write := func(tenantID uuid.UUID, number, id, from, kind, text string) {
		t.Helper()
		if err := svc.RecordInbound(ctx, tenantID, number, id, from, kind, text, "Mary"); err != nil {
			t.Fatal(err)
		}
	}
	write(tenant, "shared", "w1", "254712000111", "text", "Hello")
	write(tenant, "shared", "w2", "254712000111", "image", "")
	write(tenant, "shared", "w3", "254712000111", "text", "how much is the gel?")
	write(tenant, "shared", "a1", "254712000222", "text", "answered")
	if err := RecordSent(ctx, pool, tenant, "254712000222", "It is KES 2,500.", "out1"); err != nil {
		t.Fatal(err)
	}
	write(tenant, "shared", "v1", "254712000333", "audio", "")
	write(tenant, "own", "o1", "254712000444", "text", "on another number")
	write(uuid.New(), "shared", "x1", "254712000555", "text", "to another business")

	got, err := svc.WaitingChats(ctx, tenant, "shared")
	if err != nil {
		t.Fatal(err)
	}
	want := WaitingChat{MessageID: "w3", From: "254712000111", ContactName: "Mary", Text: "Hello\nhow much is the gel?"}
	if len(got) != 1 || got[0] != want {
		t.Fatalf("waiting = %+v", got)
	}
}
