package events

import (
	"bytes"
	"html/template"
	"strings"
	"testing"
)

func renderEmail(t *testing.T, id string, data map[string]any) string {
	t.Helper()
	tpl, err := template.ParseFiles("../../../templates/email/" + id + ".html")
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := tpl.ExecuteTemplate(&out, "content", data); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

// The 9 November SasaPay maintenance, as ops and the affected tenant read it.
func TestGatewayAlertTemplatesRender(t *testing.T) {
	data := map[string]any{
		"provider": "payhero", "provider_label": providerLabel("payhero", "sasapay"), "upstream": "sasapay",
		"reason": "maintenance", "message": "Service currently unavailable", "since": readableTime("2026-11-09T14:54:11Z"),
		"tenant_name": "Hadia", "name": "Titus", "recovered_at": readableTime("2026-11-09T15:27:42Z"), "minutes": 34, "affected_count": 1,
	}
	cases := map[string][]string{
		gatewayDegradedTemplate:  {"M-Pesa payments are delayed", "sasapay", "in maintenance", "9 Nov 2026, 17:54 EAT", "nothing is lost", "Hadia"},
		gatewayRecoveredTemplate: {"working again", "about 34 minutes", "18:27 EAT"},
		paymentsDelayedTemplate:  {"Hello Titus", "because of maintenance", "Nothing is lost", "Please do not pay again"},
		paymentsRestoredTemplate: {"back to normal since 9 Nov 2026, 18:27 EAT"},
	}
	for id, wants := range cases {
		html := renderEmail(t, id, data)
		for _, want := range wants {
			if !strings.Contains(html, want) {
				t.Errorf("%s lacks %q", id, want)
			}
		}
	}
}

func TestProviderLabelAndList(t *testing.T) {
	if providerLabel("payhero", "") != "M-Pesa" || providerLabel("paystack", "") != "Paystack" || providerLabel("", "") != "The payment provider" {
		t.Fatal("labels")
	}
	if got := splitList(" +254700000001, ,+254700000002 "); len(got) != 2 {
		t.Fatalf("list %v", got)
	}
}

// The 11 December SasaPay outage, as PayHero's support reads the ticket and its follow-up.
func TestProviderTicketTemplatesRender(t *testing.T) {
	tk := providerTicket{Reference: "CVX-GW-20261211-0730", Label: "Automated detection from Codevertex Treasury gateway monitoring systems",
		AccountID: "553125", Leg: "sasapay", Network: "63902", Endpoint: "POST /api/v2/payments", HTTPStatus: 400,
		Message: "no valid access token found", Reason: "signal", FirstSeen: "2026-12-11T07:30:00Z", LastSeen: "2026-12-11T07:41:00Z",
		Failures: 3, SampleRefs: []string{"9f1c-intent"}, PaymentsPaused: true}
	html := renderEmail(t, providerTicketTemplate, providerTicketData(tk, nil))
	for _, want := range []string{"Automated detection from Codevertex Treasury gateway monitoring systems", "CVX-GW-20261211-0730",
		"553125", "network 63902", "POST /api/v2/payments", "no valid access token found", "11 Dec 2026, 10:30 EAT",
		"9f1c-intent", "several different payers", "paused new collections"} {
		if !strings.Contains(html, want) {
			t.Errorf("ticket lacks %q", want)
		}
	}
	html = renderEmail(t, providerTicketResolvedTemplate, providerTicketData(tk, map[string]any{"recovered_at": readableTime("2026-12-11T09:00:00Z"), "minutes": 90}))
	for _, want := range []string{"CVX-GW-20261211-0730", "working again", "12:00 EAT", "about 90 minutes"} {
		if !strings.Contains(html, want) {
			t.Errorf("resolved lacks %q", want)
		}
	}
	if got := tk.errorSummary(); got != `HTTP 400 "no valid access token found"` {
		t.Errorf("summary %q", got)
	}
	paused := renderEmail(t, paymentsDelayedTemplate, map[string]any{"name": "Titus", "provider_label": "M-Pesa", "paused": true, "reason": "signal"})
	if !strings.Contains(paused, "paused the M-Pesa prompt") || strings.Contains(paused, "Please do not pay again") {
		t.Error("tenant note while paused")
	}
}

// A ticket to another provider names that provider; an old event with no provider is PayHero's.
func TestProviderTicketOtherProvider(t *testing.T) {
	tk := providerTicket{Reference: "CVX-GW-20261213-0900", Provider: "paystack", ProviderName: "Paystack",
		AccountID: "ACCT_1", Reason: "errors", FirstSeen: "2026-12-13T06:00:00Z", Failures: 3}
	html := renderEmail(t, providerTicketTemplate, providerTicketData(tk, nil))
	for _, want := range []string{"Hello Paystack Support team", "Paystack collections", "Paystack account", "ACCT_1"} {
		if !strings.Contains(html, want) {
			t.Errorf("paystack ticket lacks %q", want)
		}
	}
	if strings.Contains(html, "PayHero") {
		t.Error("a Paystack ticket names PayHero")
	}
	if tk.payhero() || !(providerTicket{}).payhero() || (providerTicket{}).name() != "PayHero" {
		t.Error("provider of a ticket")
	}
	if got := legLabel("sasapay", "63902", "", ""); got != "SasaPay collections (network 63902)" {
		t.Errorf("sasapay label %q", got)
	}
	if got := legLabel("payhero", "sasapay", "", "63902"); !strings.Contains(got, "SasaPay wallet collections") {
		t.Errorf("payhero leg label %q", got)
	}
	if providerLabel("card_terminal", "") != "Card terminal" {
		t.Error("card terminal label")
	}
}

func TestTicketEmailListsSeveralAddresses(t *testing.T) {
	if got := splitList("support@paystack.com, techsupport@paystack.com"); len(got) != 2 || got[1] != "techsupport@paystack.com" {
		t.Fatalf("addresses %v", got)
	}
}
