package main

import "testing"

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
