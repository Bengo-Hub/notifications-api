package main

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/bengobox/notifications-api/internal/messaging"
	"github.com/bengobox/notifications-api/internal/testdb"
)

// Push goes to the person's own devices in this business only, and never to a device they
// switched off.
func TestRefundNoticePush(t *testing.T) {
	recipients := refundNoticeRecipients(map[string]any{
		"channels":   []any{"push"},
		"recipients": []any{map[string]any{"email": "Faith@example.com"}, map[string]any{"phone": "+254700000002"}},
	})
	if len(recipients) != 1 || recipients[0].PushEmail != "Faith@example.com" || len(recipients[0].Targets) != 0 {
		t.Fatalf("push recipients = %+v, want Faith only", recipients)
	}

	db := testdb.Open(t)
	ctx := context.Background()
	tenant := db.Client.Tenant.Create().SetName("Urban Loft").SetSlug("urban-loft").SaveX(ctx)
	// The local row has its own id: devices are kept under the auth-service id.
	faith := uuid.New()
	db.Client.User.Create().SetTenantID(tenant.ID).SetAuthServiceUserID(faith).
		SetEmail("faith@example.com").SetFullName("Faith").SaveX(ctx)
	device := func(tenantID, user uuid.UUID, token string, active bool) {
		db.Client.DeviceToken.Create().SetTenantID(tenantID).SetUserID(user).SetToken(token).SetIsActive(active).SaveX(ctx)
	}
	device(tenant.ID, faith, "phone", true)
	device(tenant.ID, faith, "old-phone", false)
	device(tenant.ID, uuid.New(), "someone-else", true)
	device(uuid.New(), faith, "other-business", true)

	base := messaging.Message{TenantID: tenant.ID.String(), TemplateID: refundNoticeTemplate, IdempotencyKey: "k",
		Data: map[string]any{"message": "A refund was paid."}, Metadata: map[string]any{"subject": "Refund paid R1"}}
	got := refundNoticePush(ctx, db.Client, base, recipients[0].PushEmail, zap.NewNop())
	if got == nil || len(got.To) != 1 || got.To[0] != "phone" {
		t.Fatalf("push = %+v, want Faith's active phone only", got)
	}
	if got.Channel != "push" || got.TemplateID != refundNoticePushTemplate || got.Metadata["push_title"] != "Refund paid R1" || got.IdempotencyKey != "k-push" {
		t.Errorf("push message = %+v", got)
	}
	if base.Metadata["push_title"] != nil {
		t.Error("the other channels' message was changed")
	}
	for _, email := range []string{"", "stranger@example.com"} {
		if got := refundNoticePush(ctx, db.Client, base, email, zap.NewNop()); got != nil {
			t.Errorf("%q got a push: %+v", email, got)
		}
	}
}

func TestRefundNoticeRecipientsHonoursChannels(t *testing.T) {
	payload := map[string]any{
		"channels": []any{"email", "whatsapp"},
		"recipients": []any{
			map[string]any{"name": "Faith", "email": "faith@example.com", "phone": "+254700000001"},
			map[string]any{"name": "No contact"},
			map[string]any{"name": "Phone only", "phone": "+254700000002"},
		},
	}
	got := refundNoticeRecipients(payload)
	if len(got) != 2 {
		t.Fatalf("got %d recipients, want 2", len(got))
	}
	if got[0].Targets["email"] != "faith@example.com" || got[0].Targets["whatsapp"] != "+254700000001" {
		t.Errorf("first recipient targets = %v", got[0].Targets)
	}
	if _, sms := got[0].Targets["sms"]; sms {
		t.Error("sms used although the tenant did not choose it")
	}
	if got[1].Key != "+254700000002" || got[1].Targets["email"] != "" {
		t.Errorf("phone-only recipient = %+v", got[1])
	}
}

func TestRefundNoticeRecipientsDefaultsAndBound(t *testing.T) {
	var list []any
	for i := 0; i < maxRefundNoticeRecipients+5; i++ {
		list = append(list, map[string]any{"email": "a" + string(rune('a'+i%26)) + "@example.com", "phone": "+2547"})
	}
	got := refundNoticeRecipients(map[string]any{"recipients": list})
	if len(got) != maxRefundNoticeRecipients {
		t.Fatalf("got %d recipients, want %d", len(got), maxRefundNoticeRecipients)
	}
	if got[0].Targets["email"] == "" || got[0].Targets["sms"] == "" || got[0].Targets["whatsapp"] != "" {
		t.Errorf("default channels should be email and sms, got %v", got[0].Targets)
	}
}
