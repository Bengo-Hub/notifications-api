package broadcasts

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/google/uuid"
)

// A platform broadcast to contacts reads the platform tenant's CRM, and the contact type, lead
// and lead status filters reach MarketFlow (owner, 13 December 2026).
func TestMarketflowContactsPlatformAndFilters(t *testing.T) {
	var got url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.Query()
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]any{{"id": "c1", "first_name": "Ann", "email": "a@x.co",
			"subscribed_email": false, "greetings": map[string]bool{"email": true}, "consent_basis": map[string]string{"email": "default"}}}, "next": ""})
	}))
	defer srv.Close()
	platform := uuid.NewString()
	m := &MarketflowContacts{BaseURL: srv.URL, APIKey: "k", PlatformTenantID: platform}
	people, _, err := m.Page(context.Background(), map[string]any{"type": AudienceTenantCustomers,
		"contact_types": []any{"prospect", "customer"}, "from_leads": true, "lead_statuses": []any{"qualified"}}, nil, "", 50)
	if err != nil || len(people) != 1 || people[0].Name != "Ann" {
		t.Fatalf("%v %v", people, err)
	}
	if p := people[0]; !p.GreetEmail || p.GreetPhone || *p.EmailConsent || p.EmailBasis != "default" {
		t.Fatalf("who may be greeted must come from MarketFlow: %+v", p)
	}
	if got.Get("tenant_id") != platform || got.Get("contact_types") != "prospect,customer" ||
		got.Get("from_leads") != "true" || got.Get("lead_statuses") != "qualified" {
		t.Fatalf("query %v", got)
	}
	if _, _, err := (&MarketflowContacts{BaseURL: srv.URL, APIKey: "k"}).Page(context.Background(), map[string]any{}, nil, "", 5); err == nil {
		t.Fatal("without a platform tenant a sender is still required")
	}
}

// A customer Year in Review asks MarketFlow for recap_year, carries each contact's link, and
// refuses a MarketFlow that did not confirm it filtered (it would return every contact).
func TestMarketflowContactsRecapLinks(t *testing.T) {
	var got url.Values
	confirm := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.Query()
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]any{{"id": "c1", "first_name": "Ann", "phone": "+254700000001",
			"subscribed_sms": true, "consent_recorded": true, "link": "https://mf.example/r/t1"}}, "next": "", "recap_filter": confirm})
	}))
	defer srv.Close()
	tenant := uuid.New()
	m := &MarketflowContacts{BaseURL: srv.URL, APIKey: "k"}
	people, _, err := m.Page(context.Background(), map[string]any{"type": AudienceTenantCustomers, "recap_year": 2026}, &tenant, "", 50)
	if err != nil || len(people) != 1 || people[0].Link != "https://mf.example/r/t1" {
		t.Fatalf("%v %v", people, err)
	}
	if got.Get("recap_year") != "2026" {
		t.Fatalf("query %v", got)
	}
	confirm = false
	if _, _, err := m.Page(context.Background(), map[string]any{"type": AudienceTenantCustomers, "recap_year": 2026}, &tenant, "", 50); err == nil {
		t.Fatal("a MarketFlow without the recap filter must be refused")
	}
}

// The platform may pick its own contacts, but not a tenant's staff.
func TestPlatformMayMessageItsContacts(t *testing.T) {
	s := &Service{}
	in := Input{Title: "Launch", Kind: "announcement", Channels: []string{"email"},
		Content:  Content{Email: &EmailContent{Subject: "Hi {first_name}", Body: "News"}},
		Audience: map[string]any{"type": AudienceTenantCustomers}}
	if err := s.Validate(in, Sender{Platform: true}); err != nil {
		t.Fatalf("platform to its contacts: %v", err)
	}
	in.Audience = map[string]any{"type": AudienceTenantUsers}
	if err := s.Validate(in, Sender{Platform: true}); err == nil {
		t.Fatal("platform to tenant staff must be refused")
	}
}
