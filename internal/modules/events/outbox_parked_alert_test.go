package events

import (
	"html/template"
	"strings"
	"testing"
)

func TestOutboxParkedMessage(t *testing.T) {
	raw := `{"id":"8b0f0d4e-0000-5000-8000-000000000001","tenant_id":"6f1c0a2e-0000-4000-8000-000000000001","event_type":"outbox.parked",
		"payload":{"service":"treasury","event_id":"e1","event_type":"invoice.paid","reason":"no stream","created_at":"2026-12-26T21:00:00Z"}}`
	m, err := outboxParkedMessage([]byte(raw), []string{"ops@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if m.IdempotencyKey != "outbox-parked-8b0f0d4e-0000-5000-8000-000000000001" {
		t.Fatalf("key %q: the alerts of one hour must be one email", m.IdempotencyKey)
	}
	if m.Metadata["subject"] != "treasury could not deliver an event: invoice.paid" || len(m.To) != 1 {
		t.Fatalf("message = %+v", m)
	}
	tpl, err := template.ParseFiles("../../../templates/email/" + m.TemplateID + ".html")
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := tpl.ExecuteTemplate(&out, "content", m.Data); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"treasury", "invoice.paid", "no stream", "e1"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the email does not say %q:\n%s", want, out.String())
		}
	}
	for _, bad := range []string{`{`, `{"payload":{}}`} {
		if _, err := outboxParkedMessage([]byte(bad), nil); err == nil {
			t.Errorf("%s: no error", bad)
		}
	}
}
