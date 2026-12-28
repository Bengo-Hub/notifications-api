package whatsappinbox

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/bengobox/notifications-api/internal/ent/whatsappmessage"
	"github.com/bengobox/notifications-api/internal/testdb"
)

func TestAutomaticAnswerIsInTheChatAndIsNotAPersons(t *testing.T) {
	db := testdb.Open(t)
	pool := db.Pool(t)
	ctx := context.Background()
	svc := NewService(db.Client, nil, nil, nil, eventsCfgZero, zap.NewNop())
	tenant, customer := uuid.New(), "254712000111"
	if err := svc.RecordInbound(ctx, tenant, "pn", "wamid.in", customer, "text", "how much is the gel?", "Mary"); err != nil {
		t.Fatal(err)
	}

	for range 2 { // the same send is recorded once
		if err := RecordSent(ctx, pool, tenant, "+254 712 000 111", "It is KES 2,500.", "wamid.out"); err != nil {
			t.Fatal(err)
		}
	}
	// A customer who never wrote gets no chat, and another business sees nothing.
	if err := RecordSent(ctx, pool, tenant, "254733000111", "Happy New Year", "wamid.other"); err != nil {
		t.Fatal(err)
	}
	if err := RecordSent(ctx, pool, uuid.New(), customer, "hi", "wamid.stranger"); err != nil {
		t.Fatal(err)
	}
	out, err := db.Client.WhatsAppMessage.Query().Where(whatsappmessage.DirectionEQ(whatsappmessage.DirectionOutbound)).All(ctx)
	if err != nil || len(out) != 1 || out[0].TenantID != tenant || out[0].SentByUserID != nil || out[0].Status != "sent" {
		t.Fatalf("outbound = %+v, %v", out, err)
	}
	conv, err := db.Client.WhatsAppConversation.Get(ctx, out[0].ConversationID)
	if err != nil || conv.LastMessagePreview != "It is KES 2,500." || conv.UnreadCount != 1 {
		t.Fatalf("conversation = %+v, %v", conv, err)
	}

	if svc.StaffAnswering(ctx, tenant, customer) {
		t.Fatal("an automatic answer is not a person's")
	}
	if _, err := db.Client.WhatsAppMessage.Create().SetConversationID(conv.ID).SetTenantID(tenant).
		SetDirection(whatsappmessage.DirectionOutbound).SetBody("Hi Mary").SetStatus("sent").SetSentByUserID(uuid.New()).Save(ctx); err != nil {
		t.Fatal(err)
	}
	if !svc.StaffAnswering(ctx, tenant, customer) || svc.StaffAnswering(ctx, uuid.New(), customer) {
		t.Fatal("a person's own reply makes it their chat, for that business only")
	}
}
