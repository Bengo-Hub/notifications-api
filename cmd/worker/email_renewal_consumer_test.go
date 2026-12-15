package main

import (
	"errors"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"
)

// The payload subscriptions-api publishes (email_license_lifecycle.go billTenantEmailRenewal),
// after the JSON round trip (numbers are float64).
func renewalDuePayload() map[string]any {
	return map[string]any{
		"tenant_id": "6f1d7c1e-2b44-4f0e-9c8a-3e5d2a9b7c10",
		"amount":    1300.0,
		"currency":  "KES",
		"seats":     3.0,
		"intent_id": "a1b2c3d4-0000-0000-0000-000000000001",
		"pay_url":   "https://books.example/api/v1/pay/t/intents/i/initiate",
		"due_at":    "2026-12-04T09:00:00Z",
		"plans": []any{
			map[string]any{"plan_code": "EMAIL_LITE", "plan_name": "Mail Lite", "seats": 2.0, "price_per_seat": 500.0},
			map[string]any{"plan_code": "EMAIL_PRO", "plan_name": "Mail Pro", "seats": 1.0, "price_per_seat": 300.0},
		},
		"grace_days":   7.0,
		"notification": map[string]any{"target": "tenant_admin"},
	}
}

func TestEmailRenewalDueEmailSaysWhatWhenAndWhatHappensNext(t *testing.T) {
	out := renderEmail(t, emailRenewalDueTemplate, emailRenewalDueData(renewalDuePayload(), "https://pricing.example/email-hosting"))
	mustContain(t, "renewal due", out,
		"Mail Lite (2 seats)", "Mail Pro (1 seat)", "Seats:</strong> 3", "1,300", "04 Dec 2026",
		`href="https://books.example/api/v1/pay/t/intents/i/initiate"`, "7 more days", "11 Dec 2026", "suspended")
	if strings.Contains(out, "<no value>") || strings.Contains(out, "—") {
		t.Fatalf("blank value or em-dash in:\n%s", out)
	}
}

func TestEmailRenewalDueNamesAYearlySeat(t *testing.T) {
	p := renewalDuePayload()
	p["plans"] = []any{map[string]any{"plan_name": "Mail Lite", "seats": 1.0, "billing_cycle": "yearly"}}
	out := renderEmail(t, emailRenewalDueTemplate, emailRenewalDueData(p, ""))
	mustContain(t, "yearly renewal", out, "Mail Lite (1 seat, one year)")
	if strings.Contains(out, "next month") {
		t.Fatalf("a yearly renewal must not be called a month:\n%s", out)
	}
}

func TestEmailRenewalDueFallsBackWhenTheEventIsThin(t *testing.T) {
	data := emailRenewalDueData(map[string]any{"amount": 500.0, "seats": 1.0}, "https://pricing.example/email-hosting")
	if data["payment_link"] != "https://pricing.example/email-hosting" || data["grace_days"] != defaultEmailGraceDays || data["seat_word"] != "mailbox seat" {
		t.Fatalf("data %v", data)
	}
	out := renderEmail(t, emailRenewalDueTemplate, data)
	if strings.Contains(out, "<no value>") || strings.Contains(out, "Plan:") {
		t.Fatalf("thin event rendered blanks:\n%s", out)
	}
}

func TestEmailRenewalIdempotencyKeyIsPerPayment(t *testing.T) {
	a := subscriptionEvent{ID: "e1", Payload: map[string]any{"intent_id": "i1"}}
	b := subscriptionEvent{ID: "e2", Payload: map[string]any{"intent_id": "i1"}}
	if emailRenewalIdempotencyKey(a) != emailRenewalIdempotencyKey(b) {
		t.Fatal("two events for one renewal payment must share a key")
	}
	if got := emailRenewalIdempotencyKey(subscriptionEvent{ID: "e3", Payload: map[string]any{}}); got != "email-renewal-due-e3" {
		t.Fatalf("fallback key %q", got)
	}
}

func TestEmailRenewalRetryBacksOffWithJitterAndCap(t *testing.T) {
	prev := time.Duration(0)
	for n := uint64(1); n <= 10; n++ {
		d := emailRenewalRetryDelay(n)
		if d < emailRenewalRetryBase || d > emailRenewalRetryCap+emailRenewalRetryCap/5 {
			t.Fatalf("delivery %d: delay %v out of bounds", n, d)
		}
		if n <= 3 && d <= prev {
			t.Fatalf("delivery %d: delay %v did not grow from %v", n, d, prev)
		}
		prev = d
	}
}

func TestEmailRenewalRetryGivesUpAtMaxDeliver(t *testing.T) {
	m := &fakeRetryMsg{delivered: 2}
	if retryEmailRenewal(m, zap.NewNop(), "t", "i", errors.New("nats down")) || m.nakDelay < emailRenewalRetryBase || m.acked {
		t.Fatalf("early failure should retry with a delay: %+v", m)
	}
	m = &fakeRetryMsg{delivered: emailRenewalMaxDeliver}
	if !retryEmailRenewal(m, zap.NewNop(), "t", "i", errors.New("nats down")) || !m.acked || m.nakDelay != 0 {
		t.Fatalf("last delivery should ack and give up: %+v", m)
	}
}
