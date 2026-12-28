package handlers

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/bengobox/notifications-api/internal/modules/wapool"
)

func TestAssistantInboundPayload(t *testing.T) {
	m := waInboundMessage{From: "254712345678", ID: "wamid.1", Type: "interactive"}
	p := assistantInbound("pn1", m, "Make a video ad", "Wanjiru")
	if p["wa_message_id"] != "wamid.1" || p["from"] != "254712345678" || p["text"] != "Make a video ad" ||
		p["phone_number_id"] != "pn1" || p["contact_name"] != "Wanjiru" || p["received_at"] == "" {
		t.Fatalf("payload: %v", p)
	}
	if _, ok := p["tenant_id"]; ok {
		t.Fatal("a platform-number message must not name a tenant")
	}
}

// The guards return before any lookup, so a nil client and connection are safe.
func TestPublishAssistantInboundGuards(t *testing.T) {
	h := &WebhookHandler{log: zap.NewNop()}
	m := waInboundMessage{From: "254712345678", ID: "wamid.1", Type: "text"}
	// No connection, a tenant number, empty text and STOP all skip without panicking.
	h.publishAssistantInbound(context.Background(), "", "pn1", m, "Make a video ad", "")
	h.publishAssistantInbound(context.Background(), "tenant-1", "pn1", m, "Make a video ad", "")
	h.publishAssistantInbound(context.Background(), "", "pn1", m, "", "")
	h.publishAssistantInbound(context.Background(), "", "pn1", m, "STOP", "")
	if h.isPlatformNumber(context.Background(), "pn1") {
		t.Fatal("no client means no platform number")
	}
}

// A tenant-number message names its tenant and carries the dedupe key; the guards skip a missing
// connection, a missing tenant, empty text and STOP before any publish.
func TestTenantInboundPayloadAndGuards(t *testing.T) {
	tid := uuid.New()
	m := waInboundMessage{From: "254712345678", ID: "wamid.3", Type: "text"}
	p := tenantInbound(tid, "pn2", m, "My order has not arrived", "Achieng")
	if p["tenant_id"] != tid.String() || p["wa_message_id"] != "wamid.3" || p["from"] != "254712345678" ||
		p["text"] != "My order has not arrived" || p["contact_name"] != "Achieng" || p["phone_number_id"] != "pn2" || p["received_at"] == "" {
		t.Fatalf("payload: %v", p)
	}
	if _, ok := p["reply_id"]; ok {
		t.Fatal("a plain text message has no reply id")
	}
	h, ctx := &WebhookHandler{log: zap.NewNop()}, context.Background()
	h.publishTenantInbound(ctx, tid, "pn2", m, "hello", "")
	h.publishTenantInbound(ctx, uuid.Nil, "pn2", m, "hello", "")
	h.publishTenantInbound(ctx, tid, "pn2", m, "", "")
	h.publishTenantInbound(ctx, tid, "pn2", m, "STOP", "")
}

// Without the event bus the webhook keeps the message and files it itself, as it does with a photo
// in an ongoing chat.
func TestPoolInboundNotTakenWithoutTheBus(t *testing.T) {
	h := &WebhookHandler{log: zap.NewNop()}
	text := waInboundMessage{From: "254712345678", ID: "wamid.1", Type: "text"}
	if h.publishPoolInbound("pn1", text, "hello", "", uuid.NewString(), false) {
		t.Fatal("nothing took this message")
	}
	if h.publishPoolInbound("pn1", waInboundMessage{ID: "wamid.2", Type: "image"}, "", "", uuid.NewString(), false) {
		t.Fatal("a photo in an ongoing chat is filed straight away")
	}
	if h.publishPoolInbound("pn1", waInboundMessage{ID: "wamid.3", Type: "reaction"}, "", "", "", false) {
		t.Fatal("nobody is asked a question about a reaction")
	}
	h.PublishOpenChat(context.Background(), uuid.New(), wapool.Inbound{MessageID: "wamid.4", Text: "hello"}, false)
}

// On an own number the assistant answers everybody only when the business is one of those that
// may share a number; every other tenant's messages carry nothing new.
func TestOwnNumberIsMarkedOpenForMembersOnly(t *testing.T) {
	member, shop := uuid.New(), uuid.New()
	h := (&WebhookHandler{log: zap.NewNop()}).WithOpenChats(func(_ context.Context, id uuid.UUID, number string) (bool, bool) {
		return id == member && number == "own", false
	})
	mark := func(id uuid.UUID, number string) map[string]any {
		event := map[string]any{}
		h.markOwnNumber(context.Background(), event, id, number, "254712345678")
		return event
	}
	if e := mark(member, "own"); e["answer_all"] != true || e["can_reply"] != false || e["staff_answering"] != false || e["own_number"] != true {
		t.Fatalf("event = %v", e)
	}
	for _, e := range []map[string]any{mark(shop, "own"), mark(member, "outlet")} {
		if len(e) != 0 {
			t.Fatalf("event = %v, want it unmarked", e)
		}
	}
}

// Only an ad referral with a click id on a tenant number is handed over; the guards return before
// any publish, so a nil connection is safe.
func TestPublishAdReferralGuards(t *testing.T) {
	h := &WebhookHandler{log: zap.NewNop()}
	m := waInboundMessage{From: "254712345678", ID: "wamid.2", Type: "text"}
	h.publishAdReferral(context.Background(), "", "pn1", m, "")
	h.publishAdReferral(context.Background(), uuid.NewString(), "pn1", m, "")
	if m.Referral != nil {
		t.Fatal("an organic message has no referral")
	}
	var payload waInboundMessage
	_ = json.Unmarshal([]byte(`{"from":"254712345678","id":"w","type":"text","referral":{"source_type":"ad","source_id":"120","ctwa_clid":"ARAkL"}}`), &payload)
	if payload.Referral == nil || payload.Referral.CtwaClid != "ARAkL" || payload.Referral.SourceID != "120" {
		t.Fatalf("referral parse: %+v", payload.Referral)
	}
}
