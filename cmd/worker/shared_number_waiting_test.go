package main

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/bengobox/notifications-api/internal/messaging"
	"github.com/bengobox/notifications-api/internal/modules/credits"
)

func TestCustomerWaitingNotice(t *testing.T) {
	ti := &tenantInfo{ID: uuid.New(), Name: "Aloe Glow", ContactEmail: "owner@aloeglow.example", Country: "KE"}
	in := waitingCustomer{TenantID: ti.ID.String(), MessageID: "wamid.1", From: "254712000111", ContactName: " Mary\n Wambui ",
		Text: "Do you have <b>aloe gel</b>?"}
	n := customerWaitingNotice(in, ti, []string{"0722000111", "0733000111"})
	if n.Scope != messaging.SenderScopePlatform || n.TenantID != ti.ID.String() {
		t.Fatalf("the platform sends and pays: %+v", n)
	}
	p := n.Parties[0]
	if c := partyContacts(p); c["email"] == "" || c["whatsapp"] != "0722000111" {
		t.Fatalf("both channels expected: %v", c)
	}
	if got := strings.Join(p.WhatsApp.Params, "|"); got != "Aloe Glow|Mary Wambui (+254712000111)" {
		t.Fatalf("params = %q", got)
	}
	if p.WhatsApp.Button != "billing/whatsapp" {
		t.Fatalf("button = %q", p.WhatsApp.Button)
	}
	if svc, ok := credits.WhatsAppServiceFor(p.WhatsApp.Name, n.TemplateID); !ok || svc != credits.ServiceWhatsAppUtility {
		t.Fatalf("service = %s (%v)", svc, ok)
	}

	out := renderEmail(t, n.TemplateID, n.Data)
	mustContain(t, "customer waiting", out, "Hello Aloe Glow,", "Mary Wambui (", "&lt;b&gt;aloe gel", "no WhatsApp credits",
		`href="https://notifications.codevertexafrica.com/billing/whatsapp"`, "Buy WhatsApp credits")
	mustNotBlank(t, "customer waiting", out)

	// Someone with no name on WhatsApp, and a very long message.
	in.ContactName, in.Text = "", strings.Repeat("a", maxQuoted+50)
	n = customerWaitingNotice(in, ti, nil)
	if !strings.HasPrefix(n.Subject, "A customer is waiting") || len(n.Data["message"].(string)) != maxQuoted+3 {
		t.Fatalf("subject %q, message length %d", n.Subject, len(n.Data["message"].(string)))
	}
	if c := partyContacts(n.Parties[0]); c["whatsapp"] != "" || c["email"] == "" {
		t.Fatalf("no phone means email only: %v", c)
	}
}
