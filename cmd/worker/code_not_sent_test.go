package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/bengobox/notifications-api/internal/messaging"
	"github.com/bengobox/notifications-api/internal/modules/credits"
)

func whatsAppCode(email any) messaging.Message {
	return messaging.Message{
		TenantID: uuid.NewString(), Channel: "whatsapp", TemplateID: "auth/otp", SenderScope: messaging.SenderScopePlatform,
		To: []string{"+254712000111"}, IdempotencyKey: "auth-otp-wa-u1-abc",
		Data:     map[string]any{"otp": "482915", "ttl_minutes": 5, "brand_name": "Hadia"},
		Metadata: map[string]any{"template_name": "auth_otp", metaCodeEmail: email},
	}
}

// A code that cannot go on WhatsApp goes by email when the person has one (owner, 1 January 2027).
func TestCodeInsteadByEmail(t *testing.T) {
	msg := whatsAppCode("ann@gmail.com")
	if !isWhatsAppCode(&msg) {
		t.Fatal("auth_otp on WhatsApp is a code")
	}
	mail, ok := codeInstead(&msg)
	if !ok || mail.Channel != "email" || mail.To[0] != "ann@gmail.com" || mail.TemplateID != "auth/otp_verification" ||
		mail.TenantID != msg.TenantID || mail.Data["otp"] != "482915" || mail.Data["ttl_minutes"] != 5 {
		t.Fatalf("the same code by email: %v %+v", ok, mail)
	}
	if mail.Metadata["subject"] != "Hadia sign-in code" || mail.IdempotencyKey == msg.IdempotencyKey {
		t.Fatalf("subject %v, key %q", mail.Metadata["subject"], mail.IdempotencyKey)
	}
	if mail.EffectiveSenderScope() != messaging.SenderScopePlatform {
		t.Fatal("email codes are free for the business")
	}
	for _, email := range []any{nil, "", "254712000111@phone.local"} {
		msg := whatsAppCode(email)
		if _, ok := codeInstead(&msg); ok {
			t.Errorf("%v is not an email for a code", email)
		}
	}
	receipt := messaging.Message{Channel: "whatsapp", TemplateID: "hadia/gift_receipt", Metadata: map[string]any{"template_name": "hadia_gift_receipt_v1_btn"}}
	if isWhatsAppCode(&receipt) {
		t.Error("a receipt is not a code")
	}
}

// Meta often accepts a code and reports seconds later that the number has no WhatsApp: the code
// then goes by email, as long as it still works.
func TestCodeGoesByEmailWhenMetaRefusesItLater(t *testing.T) {
	code := whatsAppCode("ann@gmail.com")
	next, keep, ok := laterAttempt(code)
	if !ok || next.Channel != "email" || next.To[0] != "ann@gmail.com" || keep != 5*time.Minute {
		t.Fatalf("code: %v, kept %s, %+v", ok, keep, next)
	}
	if _, _, ok := laterAttempt(whatsAppCode(nil)); ok {
		t.Error("nothing to try without an email")
	}

	bill := messaging.Message{Channel: "whatsapp", TemplateID: "billing/balance_low", To: []string{"1"}, Metadata: map[string]any{
		"template_name": "credits_balance_low_v2_btn", messaging.MetaFallbackTo: []string{"2"}, metaCodeEmail: "ann@gmail.com"}}
	if next, keep, ok := laterAttempt(bill); !ok || next.Channel != "whatsapp" || next.To[0] != "2" || keep != 24*time.Hour {
		t.Errorf("a message with a backup number: %v, kept %s, %+v", ok, keep, next)
	}
	delete(bill.Metadata, messaging.MetaFallbackTo)
	if _, _, ok := laterAttempt(bill); ok {
		t.Error("only codes go by email instead")
	}

	rdb := redis.NewClient(&redis.Options{Addr: miniredis.RunT(t).Addr()})
	ctx := context.Background()
	if err := messaging.ParkWhatsAppFallback(ctx, rdb, "wamid.1", next, keep); err != nil {
		t.Fatal(err)
	}
	if left := rdb.TTL(ctx, "notif:wa-fallback:wamid.1").Val(); left <= 0 || left > 5*time.Minute {
		t.Errorf("an old code is no use by email, kept %s", left)
	}
	got, ok := messaging.TakeWhatsAppFallback(ctx, rdb, "wamid.1")
	if !ok || got.To[0] != "ann@gmail.com" || got.Data["otp"] != "482915" {
		t.Fatalf("taken after the failed status: %v %+v", ok, got)
	}
	if _, ok := messaging.TakeWhatsAppFallback(ctx, rdb, "wamid.1"); ok {
		t.Error("a repeated status must not send the email twice")
	}
}

func TestCodeLife(t *testing.T) {
	for ttl, want := range map[any]time.Duration{10: 10 * time.Minute, 3.0: 3 * time.Minute, 0: 5 * time.Minute, nil: 5 * time.Minute, "x": 5 * time.Minute} {
		if got := codeLife(ttl); got != want {
			t.Errorf("%v: %s, want %s", ttl, got, want)
		}
	}
}

// The business hears about a blocked code only when it can put that right.
func TestCodeBlockedFix(t *testing.T) {
	for _, c := range []struct {
		name string
		err  error
		want string
	}{
		{"no credits", skippedUnpaid("no credits left"), "credits"},
		{"no number", skipError{reason: "no number", noNumber: true}, "number"},
		{"Meta cannot reach the person", skipped("cannot receive WhatsApp"), ""},
		{"credits could not be checked", errors.New("credit service unreachable"), ""},
	} {
		if got := codeBlockedFix(c.err); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

func TestCodeBlockedNotice(t *testing.T) {
	ti := &tenantInfo{ID: uuid.New(), Name: "Hadia", ContactEmail: "team@hadia.example"}

	n := codeBlockedNotice(ti, []string{"0722000111"}, "credits", "2027-01-01")
	p := n.Parties[0]
	if n.Scope != messaging.SenderScopePlatform || p.Target != messaging.TargetTenantAdmin {
		t.Fatalf("the platform sends and pays: %+v", n)
	}
	if c := partyContacts(p); c["email"] == "" || c["whatsapp"] != "0722000111" {
		t.Fatalf("both channels expected: %v", c)
	}
	if svc, ok := credits.WhatsAppServiceFor(p.WhatsApp.Name, n.WATemplateID); !ok || svc != credits.ServiceWhatsAppUtility {
		t.Fatalf("service = %s (%v)", svc, ok)
	}
	out := renderEmail(t, n.TemplateID, n.Data)
	mustContain(t, "no credits", out, "Hello Hadia,", "no WhatsApp credits",
		`href="https://notifications.codevertexafrica.com/billing/whatsapp"`, "Buy WhatsApp credits")
	mustNotBlank(t, "no credits", out)

	n = codeBlockedNotice(ti, []string{"0722000111"}, "number", "2027-01-01")
	if c := partyContacts(n.Parties[0]); c["whatsapp"] != "" || c["email"] == "" {
		t.Fatalf("a missing number is told by email: %v", c)
	}
	out = renderEmail(t, n.TemplateID, n.Data)
	mustContain(t, "no number", out, "no connected WhatsApp number",
		`href="https://notifications.codevertexafrica.com/settings/providers"`, "Connect your WhatsApp number")
	if strings.Contains(out, "Buy WhatsApp credits") {
		t.Fatal("credits do not fix a missing number")
	}
}
