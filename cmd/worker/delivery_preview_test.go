package main

import (
	"strings"
	"testing"

	"github.com/bengobox/notifications-api/internal/messaging"
)

func TestDeliveryPreview(t *testing.T) {
	cases := []struct {
		name, tpl, channel, rendered string
		meta                         map[string]any
		want                         string
	}{
		{"whatsapp text", "hadia/reservation_owner_alert", "whatsapp", "Hi Amina,\n\nWanjiru reserved the Kettle.", nil, "Hi Amina, Wanjiru reserved the Kettle."},
		{"email drops the head and tags", "broadcast/message", "email",
			"<html><head><style>p{color:red}</style><title>x</title></head><body><p>Hello &amp; welcome</p><p>Second</p></body></html>",
			map[string]any{"subject": "Welcome"}, "Welcome: Hello & welcome Second"},
		{"contacts hidden", "leads/follow_up", "sms", "Call +254 712 345 678 or write to jane@example.com", nil, "Call [phone] or write to [email]"},
		{"auth keeps nothing", "auth/otp_verification", "sms", "Your code is 123456", nil, "Sign-in or verification message (code hidden)"},
		{"codes hidden", "hadia/otp", "whatsapp", "Your Hadia code is 4821.", nil, "Your Hadia code is [code]."},
		{"token links keep only the host", "hadia/reservation_created", "whatsapp", "Manage it here: https://hadia.co.ke/m/abc123?t=secret", nil, "Manage it here: https://hadia.co.ke/..."},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			msg := &messaging.Message{TemplateID: c.tpl, Channel: c.channel, Metadata: c.meta}
			if got := deliveryPreview(msg, c.rendered); got != c.want {
				t.Fatalf("got %q, want %q", got, c.want)
			}
		})
	}
	long := deliveryPreview(&messaging.Message{TemplateID: "x/y", Channel: "sms"}, strings.Repeat("word ", 100))
	if !strings.HasSuffix(long, "...") || len([]rune(long)) > previewMax+3 {
		t.Fatalf("long preview not cut: %d runes", len([]rune(long)))
	}
}
