package main

import (
	"context"
	"testing"

	"github.com/bengobox/notifications-api/internal/ent/deliverylog"
	"github.com/bengobox/notifications-api/internal/messaging"
	"github.com/bengobox/notifications-api/internal/modules/credits"
	"github.com/bengobox/notifications-api/internal/testdb"
)

// The delivery log row keeps which credit paid for a WhatsApp message, so the webhook can give it
// back when Meta refuses the message later. A message nobody was charged for keeps nothing.
func TestDeliveryLogKeepsTheCreditThatPaid(t *testing.T) {
	db := testdb.Open(t)
	ctx := context.Background()
	for id, charged := range map[string]bool{"wamid.paid": true, "wamid.free": false} {
		msg := messaging.Message{TemplateID: "broadcast/message", Channel: "whatsapp", To: []string{"254700000000"},
			Metadata: map[string]any{messaging.MetaSentMessageID: id}}
		if charged {
			credits.NoteCharge(msg.Metadata, credits.ServiceWhatsAppService, "n7:a1")
		}
		recordDeliveryLog(ctx, db.Client, &msg, "t1", "sent", "", nil)
		row := db.Client.DeliveryLog.Query().Where(deliverylog.ProviderMessageID(id)).OnlyX(ctx)
		service, key, ok := credits.ChargeOf(row.Metadata)
		if ok != charged || (charged && (service != credits.ServiceWhatsAppService || key != "n7:a1")) {
			t.Errorf("%s: kept %q %q %v", id, service, key, ok)
		}
	}
}
