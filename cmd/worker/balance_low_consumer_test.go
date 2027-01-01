package main

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/Bengo-Hub/shared-events/balancealert"
	"github.com/google/uuid"

	"github.com/bengobox/notifications-api/internal/messaging"
	"github.com/bengobox/notifications-api/internal/modules/credits"
)

// The event as subscriptions-api and marketflow-ai publish it (shared-events envelope).
func balanceEvent(t *testing.T, a balancealert.Alert) balanceLowEvent {
	t.Helper()
	evt, err := a.Event()
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := evt.ToJSON()
	var out balanceLowEvent
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestBalanceLowTenantNotice(t *testing.T) {
	tid := uuid.New()
	evt := balanceEvent(t, balancealert.Alert{Scope: "tenant", TenantID: tid.String(), Resource: "ai_credits", ResourceLabel: "AI credits",
		Level: "low", Remaining: 19, Unit: "credits", Threshold: 20, Period: "2026-11", BuyURL: "https://pricing.codevertexafrica.com/billing"})
	if evt.Payload.Resource != "ai_credits" || evt.Payload.Remaining != 19 {
		t.Fatalf("decoded = %+v", evt.Payload)
	}
	n := balanceLowNotice(evt, &tenantInfo{ID: tid, Name: "Alpha"}, "owner@alpha.co", []string{"0712345678"})
	if n.TemplateID != "billing/balance_low" || n.Scope != messaging.SenderScopePlatform || n.TenantID != tid.String() {
		t.Fatalf("notice = %+v", n)
	}
	p := n.Parties[0]
	if p.Target != messaging.TargetTenantAdmin || p.WhatsApp.Name != "credits_balance_low_v2_btn" || p.WhatsApp.Button != "billing" {
		t.Fatalf("party = %+v", p)
	}
	if got := strings.Join(p.WhatsApp.Params, "|"); got != "Alpha|AI credits|is low|19 credits" {
		t.Fatalf("params = %s", got)
	}
	if n.Data["action_link"] != pricingAppBase+"/billing" || !strings.Contains(n.Subject, "running low") {
		t.Fatalf("data = %v subject = %s", n.Data, n.Subject)
	}
	if c := partyContacts(p); c["email"] == "" || c["whatsapp"] == "" {
		t.Fatalf("both channels expected: %v", c)
	}
}

// WhatsApp credits are one balance in KES for the owner (subscriptions-api sharedWhatsAppBalance).
func TestBalanceLowWhatsAppInShillings(t *testing.T) {
	tid := uuid.New()
	evt := balanceEvent(t, balancealert.Alert{Scope: "tenant", TenantID: tid.String(), Resource: "whatsapp", ResourceLabel: "WhatsApp credits",
		Level: "low", Remaining: 50, Unit: "KES", Threshold: 50, Period: "2027-01"})
	n := balanceLowNotice(evt, &tenantInfo{ID: tid, Name: "Aquinater"}, "owner@shop.co", []string{"0712345678"})
	if got := strings.Join(n.Parties[0].WhatsApp.Params, "|"); got != "Aquinater|WhatsApp credits|is low|KES 50" {
		t.Fatalf("params = %s", got)
	}
	if n.Subject != "WhatsApp credits balance is running low: buy more to keep it going" {
		t.Fatalf("subject = %s", n.Subject)
	}
	mustContain(t, "low", renderEmail(t, n.TemplateID, n.Data), "Your WhatsApp credits balance is down to KES 50.")
}

// Messages to customers that stop for lack of credits: the business gets an email that says so.
func TestMessagesBlockedNotice(t *testing.T) {
	tid := uuid.New()
	ti := &tenantInfo{ID: tid, Name: "Gram Auto Spares"}
	for _, c := range []struct {
		resource, refused, channel, link string
		want                             []string
	}{
		{"whatsapp", credits.ReasonServiceNotActivated, "WhatsApp", "https://notifications.codevertexafrica.com/billing/whatsapp",
			[]string{"has no WhatsApp credits yet", "you can ignore this email"}},
		{"sms", credits.ReasonInsufficient, "SMS", pricingAppBase + "/billing",
			[]string{"SMS credits are used up", "at most once a week"}},
	} {
		evt := balanceEvent(t, balancealert.Alert{Scope: "tenant", TenantID: tid.String(), Resource: c.resource, Level: "empty", Period: "2027-01-01"})
		evt.Payload.Refused = c.refused
		n := balanceLowNotice(evt, ti, "owner@gram.co", []string{"0712345678"})
		if n.TemplateID != "billing/messages_blocked" || n.Scope != messaging.SenderScopePlatform ||
			n.Subject != "Your customers are not getting your "+c.channel+" messages" {
			t.Fatalf("notice = %+v", n)
		}
		if got := partyContacts(n.Parties[0]); got["email"] == "" || len(got) != 1 {
			t.Fatalf("email only: %v", got)
		}
		out := renderEmail(t, n.TemplateID, n.Data)
		mustContain(t, c.channel, out, append(c.want, "Hello Gram Auto Spares,", `href="`+c.link+`"`, "Buy "+c.channel+" credits")...)
		mustNotBlank(t, c.channel, out)
	}
	var evt balanceLowEvent
	if err := json.Unmarshal([]byte(`{"payload":{"scope":"tenant","resource":"sms","refused":"insufficient_credits"}}`), &evt); err != nil ||
		evt.Payload.Refused != credits.ReasonInsufficient || evt.Payload.Resource != "sms" {
		t.Fatalf("decoded %+v %v", evt.Payload, err)
	}
}

// The approval email says, before the first message, what is free and what needs credits.
func TestTenantApprovedEmailNamesCredits(t *testing.T) {
	out := renderEmail(t, "auth/tenant_approved", map[string]any{
		"name": "Aquinater", "org_name": "Aquinater", "login_url": "https://accounts.example/login", "brand_name": "Codevertex",
		"whatsapp_credits_url": notificationsAppBase + "/" + whatsAppCreditsPath, "billing_url": pricingAppBase + "/billing",
	})
	mustContain(t, "approved", out, "email is free", "without credits they are not sent",
		`href="https://notifications.codevertexafrica.com/billing/whatsapp"`, `href="https://pricing.codevertexafrica.com/billing"`)
	mustNotBlank(t, "approved", out)
}

func TestBalanceLowPlatformNotice(t *testing.T) {
	evt := balanceEvent(t, balancealert.Alert{Scope: "platform", Resource: "higgsfield", ResourceLabel: "Higgsfield",
		Level: "empty", Remaining: 0, Unit: "usd", Threshold: 5, Period: "2026-11-03", Estimate: true, BuyURL: "https://console.higgsfield.ai"})
	n := balanceLowNotice(evt, &tenantInfo{ID: uuid.New(), Name: "Codevertex"}, "owner@codevertex.example", nil)
	p := n.Parties[0]
	if n.TemplateID != "billing/provider_balance_low" || p.Target != messaging.TargetPlatformAdmin || p.WhatsApp.Name != "provider_balance_low_v3_btn" || p.WhatsApp.Button != "api/provider-billing/higgsfield" {
		t.Fatalf("notice = %+v", n)
	}
	if got := strings.Join(p.WhatsApp.Params, "|"); got != "Higgsfield|has run out|about USD 0.00" {
		t.Fatalf("params = %s", got)
	}
	if n.Data["action_link"] != "https://console.higgsfield.ai" || n.Data["providers_link"] != marketflowAppBase+"/platform/providers" {
		t.Fatalf("links = %v", n.Data)
	}
	if c := partyContacts(p); c["email"] == "" || c["whatsapp"] != "" {
		t.Fatalf("email only without a phone: %v", c)
	}

	// PLATFORM_ALERT_EMAILS take the email; the owner's phone keeps the WhatsApp message.
	n = balanceLowNotice(evt, &tenantInfo{ID: uuid.New(), Name: "Codevertex"}, "owner@codevertex.example", []string{"0712345678"},
		"ops@codevertex.example", " ops@codevertex.example", "bad")
	if len(n.Parties) != 2 || n.Parties[1].Email != "ops@codevertex.example" {
		t.Fatalf("parties = %+v", n.Parties)
	}
	if c := partyContacts(n.Parties[0]); c["email"] != "" || c["whatsapp"] == "" {
		t.Fatalf("owner party = %v", c)
	}
}

func TestBalanceLowTemplatesAreConsistent(t *testing.T) {
	raw, err := os.ReadFile("../../internal/whatsapp/templatesync/templates.json")
	if err != nil {
		t.Fatal(err)
	}
	var defs []struct {
		Name     string   `json:"name"`
		Category string   `json:"category"`
		Body     string   `json:"body"`
		Example  []string `json:"example"`
		Buttons  []struct {
			URL string `json:"url"`
		} `json:"buttons"`
	}
	if err := json.Unmarshal(raw, &defs); err != nil {
		t.Fatal(err)
	}
	want := map[string]struct {
		params int
		base   string
	}{
		"credits_balance_low_v2_btn":  {4, pricingAppBase},
		"provider_balance_low_v3_btn": {3, marketflowAppBase},
		"customer_waiting_v1_btn":     {2, notificationsAppBase},
	}
	for _, d := range defs {
		w, ok := want[d.Name]
		if !ok {
			continue
		}
		delete(want, d.Name)
		if d.Category != "UTILITY" || len(d.Example) != w.params || strings.Count(d.Body, "{{") != w.params {
			t.Fatalf("%s: category %s, %d examples, %d placeholders", d.Name, d.Category, len(d.Example), strings.Count(d.Body, "{{"))
		}
		if len(d.Buttons) != 1 || d.Buttons[0].URL != w.base+"/{{1}}" {
			t.Fatalf("%s: button must be a URL button on %s: %+v", d.Name, w.base, d.Buttons)
		}
		if strings.HasPrefix(d.Body, "{{") || strings.HasSuffix(strings.TrimSpace(d.Body), "}}") {
			t.Fatalf("%s: Meta rejects a body that starts or ends with a parameter", d.Name)
		}
	}
	if len(want) != 0 {
		t.Fatalf("missing from templates.json: %v", want)
	}
	for _, p := range []string{"../../templates/email/billing/balance_low.html", "../../templates/email/billing/provider_balance_low.html",
		"../../templates/whatsapp/billing/balance_low.txt", "../../templates/whatsapp/billing/provider_balance_low.txt"} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("missing template file %s", p)
		}
	}
	if s := formatCount(12345); s != "12,345" {
		t.Fatalf("count = %s", s)
	}
}

// A platform alert links the provider's own billing page: by email directly, by WhatsApp through
// MarketFlow's redirect (the template's button domain is fixed). A missing or non-https link
// falls back to the providers page; an odd provider name never reaches the button suffix.
func TestBalanceLowPlatformLinksProviderBilling(t *testing.T) {
	evt := balanceEvent(t, balancealert.Alert{Scope: "platform", Resource: "fal", ResourceLabel: "fal.ai",
		Level: "low", Remaining: 3, Unit: "usd", Threshold: 5, Period: "2026-11-24", BuyURL: "https://fal.ai/dashboard/billing"})
	n := balanceLowNotice(evt, &tenantInfo{ID: uuid.New(), Name: "Codevertex"}, "owner@codevertex.example", []string{"0712345678"})
	if n.Data["action_link"] != "https://fal.ai/dashboard/billing" || n.Parties[0].WhatsApp.Button != "api/provider-billing/fal" {
		t.Fatalf("links = %v button = %s", n.Data["action_link"], n.Parties[0].WhatsApp.Button)
	}
	evt.Payload.BuyURL = "javascript:alert(1)"
	if n = balanceLowNotice(evt, &tenantInfo{ID: uuid.New()}, "o@c.example", nil); n.Data["action_link"] != marketflowAppBase+"/platform/providers" {
		t.Fatalf("non-https link kept: %v", n.Data["action_link"])
	}
	for in, want := range map[string]string{"ElevenLabs": "api/provider-billing/elevenlabs", "../x": "platform/providers", "": "platform/providers", "a b": "platform/providers"} {
		if got := providerBillingSuffix(in); got != want {
			t.Errorf("providerBillingSuffix(%q) = %q, want %q", in, got, want)
		}
	}
}
