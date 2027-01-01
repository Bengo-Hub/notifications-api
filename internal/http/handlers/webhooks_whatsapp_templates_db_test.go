package handlers

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/bengobox/notifications-api/internal/ent"
	"github.com/bengobox/notifications-api/internal/ent/deliverylog"
	"github.com/bengobox/notifications-api/internal/modules/credits"
	"github.com/bengobox/notifications-api/internal/testdb"
	"github.com/bengobox/notifications-api/internal/whatsapp/templatecat"
)

// Meta's later verdict moves the delivery log row of a send: forward only (Meta can report "sent"
// after "delivered"), and a failure is final with Meta's code and reason. Runs on the local
// Postgres (testdb).
func TestRecordDeliveryOutcome(t *testing.T) {
	db := testdb.Open(t)
	ctx := context.Background()
	h := &WebhookHandler{client: db.Client, log: zap.NewNop()}
	row := func(id string) *ent.DeliveryLog {
		r, err := db.Client.DeliveryLog.Query().Where(deliverylog.ProviderMessageID(id)).Only(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	for _, id := range []string{"wamid.ok", "wamid.bad"} {
		db.Client.DeliveryLog.Create().SetTenantID("t1").SetTemplateID("hadia/registry_published").
			SetChannel("whatsapp").SetRecipient("+254700000000").SetStatus("sent").SetProviderMessageID(id).SaveX(ctx)
	}

	h.recordDeliveryOutcome(ctx, templatecat.SendStatus{MessageID: "wamid.ok", Status: "delivered"})
	h.recordDeliveryOutcome(ctx, templatecat.SendStatus{MessageID: "wamid.ok", Status: "sent"})
	if got := row("wamid.ok").Status; got != "delivered" {
		t.Fatalf("after delivered then sent: %s", got)
	}
	h.recordDeliveryOutcome(ctx, templatecat.SendStatus{MessageID: "wamid.ok", Status: "read"})
	h.recordDeliveryOutcome(ctx, templatecat.SendStatus{MessageID: "wamid.ok", Status: "delivered"})
	if got := row("wamid.ok").Status; got != "read" {
		t.Fatalf("after read then delivered: %s", got)
	}

	h.recordDeliveryOutcome(ctx, templatecat.SendStatus{MessageID: "wamid.bad", Status: "failed", Code: 131049,
		Title: "This message was not delivered to maintain healthy ecosystem engagement."})
	bad := row("wamid.bad")
	if bad.Status != "failed" || bad.ErrorCode != "131049" || bad.ErrorDetail == "" {
		t.Fatalf("failed row: %+v", bad)
	}
}

type refundLog []string

func (l *refundLog) Refund(_ context.Context, tenantID uuid.UUID, service, consumeKey string) error {
	*l = append(*l, tenantID.String()+" "+service+" "+consumeKey)
	return nil
}

// Meta bills delivered messages only, so a message it accepts and then refuses gives the sender its
// credit back (1 January 2027: 18 New Year greetings were charged and never delivered). A delivered
// message and one nobody was charged for give nothing back.
func TestRefusedMessageGivesItsCreditBack(t *testing.T) {
	db := testdb.Open(t)
	ctx := context.Background()
	refunds := &refundLog{}
	h := (&WebhookHandler{client: db.Client, log: zap.NewNop()}).WithCredits(refunds)
	tenant := uuid.New()
	for id, charged := range map[string]bool{"wamid.paid": true, "wamid.fine": true, "wamid.free": false} {
		meta := map[string]any{"preview": "Happy New Year"}
		if charged {
			credits.NoteCharge(meta, credits.ServiceWhatsAppService, "n7:a1:"+id)
		}
		db.Client.DeliveryLog.Create().SetTenantID(tenant.String()).SetTemplateID("broadcast/message").SetMetadata(meta).
			SetChannel("whatsapp").SetRecipient("+254700000000").SetStatus("sent").SetProviderMessageID(id).SaveX(ctx)
	}

	h.onSendOutcome(ctx, tenant.String(), "254700000000", templatecat.SendStatus{MessageID: "wamid.fine", Status: "delivered"})
	h.onSendOutcome(ctx, tenant.String(), "254700000000", templatecat.SendStatus{MessageID: "wamid.free", Status: "failed", Code: 131049})
	h.onSendOutcome(ctx, tenant.String(), "254700000000", templatecat.SendStatus{MessageID: "wamid.unknown", Status: "failed", Code: 131049})
	if len(*refunds) != 0 {
		t.Fatalf("credit given back for a delivered, free or unknown message: %v", *refunds)
	}
	h.onSendOutcome(ctx, tenant.String(), "254700000000", templatecat.SendStatus{MessageID: "wamid.paid", Status: "failed", Code: 131049})
	want := tenant.String() + " " + credits.ServiceWhatsAppService + " n7:a1:wamid.paid"
	if len(*refunds) != 1 || (*refunds)[0] != want {
		t.Fatalf("refunds %v, want %q", *refunds, want)
	}
}
