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
			"subscribed_email": true, "consent_recorded": true}}, "next": ""})
	}))
	defer srv.Close()
	platform := uuid.NewString()
	m := &MarketflowContacts{BaseURL: srv.URL, APIKey: "k", PlatformTenantID: platform}
	people, _, err := m.Page(context.Background(), map[string]any{"type": AudienceTenantCustomers,
		"contact_types": []any{"prospect", "customer"}, "from_leads": true, "lead_statuses": []any{"qualified"}}, nil, "", 50)
	if err != nil || len(people) != 1 || people[0].Name != "Ann" {
		t.Fatalf("%v %v", people, err)
	}
	if got.Get("tenant_id") != platform || got.Get("contact_types") != "prospect,customer" ||
		got.Get("from_leads") != "true" || got.Get("lead_statuses") != "qualified" {
		t.Fatalf("query %v", got)
	}
	if _, _, err := (&MarketflowContacts{BaseURL: srv.URL, APIKey: "k"}).Page(context.Background(), map[string]any{}, nil, "", 5); err == nil {
		t.Fatal("without a platform tenant a sender is still required")
	}
}

// The platform may pick its own contacts, but not a tenant's staff.
func TestPlatformMayMessageItsContacts(t *testing.T) {
	s := &Service{}
	in := Input{Title: "Launch", Kind: "announcement", Channels: []string{"email"},
		Content: Content{Email: &EmailContent{Subject: "Hi {first_name}", Body: "News"}},
		Audience: map[string]any{"type": AudienceTenantCustomers}}
	if err := s.Validate(in, Sender{Platform: true}); err != nil {
		t.Fatalf("platform to its contacts: %v", err)
	}
	in.Audience = map[string]any{"type": AudienceTenantUsers}
	if err := s.Validate(in, Sender{Platform: true}); err == nil {
		t.Fatal("platform to tenant staff must be refused")
	}
}
