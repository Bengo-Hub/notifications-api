package handlers

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/bengobox/notifications-api/internal/modules/wapool"
	"github.com/bengobox/notifications-api/internal/testdb"
)

// A message handed on again once credits are bought still says whose number it came to: everybody
// on the shared number is a lead, and only the interested are on a business's own.
func TestOpenChatSaysWhoseNumberItIs(t *testing.T) {
	db := testdb.Open(t).Client
	ctx := context.Background()
	if err := db.ServiceConfig.Create().SetConfigKey(wapool.ConfigKey).SetConfigType("json").
		SetConfigValue(`{"phone_number_id":"shared","waba_id":"1","use_cases":["fbo"]}`).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	h := (&WebhookHandler{client: db, log: zap.NewNop()}).WithSharedPool(wapool.NewRouter(nil))
	for number, own := range map[string]bool{"shared": false, "own": true} {
		e := h.openChatEvent(ctx, uuid.New(), wapool.Inbound{PhoneNumberID: number, MessageID: "wamid.1", From: "254712345678", Text: "hello"}, true)
		if e["own_number"] != own || e["answer_all"] != true || e["can_reply"] != true {
			t.Fatalf("%s number: event = %v", number, e)
		}
	}
}
