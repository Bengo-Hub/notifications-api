package broadcasts

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/bengobox/notifications-api/internal/modules/occasions"
)

func birthdayServer(t *testing.T, ack bool, people int, got *url.Values) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*got = r.URL.Query()
		data := []map[string]any{}
		for i := 0; i < people; i++ {
			data = append(data, map[string]any{"id": uuid.NewString(), "first_name": "Wanjiru", "phone": "+254700000000",
				"subscribed_sms": true, "consent_recorded": true})
		}
		body := map[string]any{"data": data, "next": ""}
		if ack {
			body["birthday_filter"] = true
		}
		_ = json.NewEncoder(w).Encode(body)
	}))
}

// A birthday audience asks MarketFlow for that day's contacts, read back from the database as
// float64 too, and is refused when MarketFlow does not confirm it applied the filter: an older
// MarketFlow would otherwise hand back every contact.
func TestBirthdayAudienceFilterAndAcknowledgement(t *testing.T) {
	var got url.Values
	srv := birthdayServer(t, true, 1, &got)
	defer srv.Close()
	tid := uuid.New()
	m := &MarketflowContacts{BaseURL: srv.URL, APIKey: "k"}
	people, _, err := m.Page(context.Background(), map[string]any{"type": AudienceTenantCustomers, "birth_month": float64(12), "birth_day": float64(14)}, &tid, "", 50)
	if err != nil || len(people) != 1 {
		t.Fatalf("%v %v", people, err)
	}
	if got.Get("birth_month") != "12" || got.Get("birth_day") != "14" {
		t.Fatalf("query %v", got)
	}

	old := birthdayServer(t, false, 3, &got)
	defer old.Close()
	_, _, err = (&MarketflowContacts{BaseURL: old.URL, APIKey: "k"}).Page(context.Background(), map[string]any{"birth_month": 12, "birth_day": 14}, &tid, "", 50)
	if !errors.Is(err, ErrAudienceUnavailable) {
		t.Fatalf("an unconfirmed birthday filter must stop the broadcast, got %v", err)
	}
	if _, _, err := (&MarketflowContacts{BaseURL: old.URL, APIKey: "k"}).Page(context.Background(), map[string]any{}, &tid, "", 50); err != nil {
		t.Fatalf("other audiences need no acknowledgement: %v", err)
	}
}

// The planner drafts a tenant's birthday broadcast only when someone has a birthday that day,
// and the draft's audience is narrowed to that day.
func TestBirthdayDraftOnlyWhenSomeoneToGreet(t *testing.T) {
	loc := time.FixedZone("EAT", 3*3600)
	day := time.Date(2026, 12, 14, 0, 0, 0, 0, loc)
	tid := uuid.New()
	v := occasions.View{Key: "birthday", Name: "Customer birthdays", Rule: occasions.Rule{Type: occasions.RuleDaily},
		Settings: occasions.Settings{Enabled: true, AutoSend: true, Channels: []string{"email"},
			Variants: []occasions.Variant{{Subject: "Happy birthday", Body: "Dear {first_name}, happy birthday."}}}}
	d := occasions.Due{View: v, TenantID: &tid, Start: day, SendOn: day, Year: occasions.DayKey(day)}

	var got url.Values
	for _, tc := range []struct {
		people int
		want   bool
	}{{0, false}, {2, true}} {
		srv := birthdayServer(t, true, tc.people, &got)
		dr := &Drafter{Log: zap.NewNop(), Resolvers: map[string]Resolver{AudienceTenantCustomers: &MarketflowContacts{BaseURL: srv.URL, APIKey: "k"}}}
		if ok := dr.anyoneToGreet(context.Background(), d); ok != tc.want {
			t.Fatalf("%d people: got %v", tc.people, ok)
		}
		srv.Close()
	}
	if (&Drafter{Log: zap.NewNop()}).anyoneToGreet(context.Background(), d) {
		t.Fatal("without a contacts source nobody is greeted")
	}

	in, err := (&Drafter{Log: zap.NewNop(), PlatformID: uuid.NewString()}).occasionInputFor(d, loc, "Urban Loft")
	if err != nil {
		t.Fatal(err)
	}
	if in.Audience["birth_month"] != 12 || in.Audience["birth_day"] != 14 || in.Audience["type"] != AudienceTenantCustomers {
		t.Fatalf("audience %v", in.Audience)
	}
	if in.Title != "Customer birthdays 14 Dec 2026" {
		t.Fatalf("title %q", in.Title)
	}
	if d.Year != 20261214 {
		t.Fatalf("day key %d", d.Year)
	}
}

// Greetings reach customers unless the tenant chose other contact types or a segment; staff
// greetings carry no CRM filters; a birthday keeps the tenant's choice and adds the day.
func TestTenantAudienceDefaultsToCustomers(t *testing.T) {
	day := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	due := func(rule string, s occasions.Settings) occasions.Due {
		return occasions.Due{View: occasions.View{Rule: occasions.Rule{Type: rule}, Settings: s}, Start: day}
	}
	for name, tc := range map[string]struct {
		rule    string
		s       occasions.Settings
		types   []string
		segment any
		kind    string
	}{
		"default":            {"fixed", occasions.Settings{}, []string{"customer"}, nil, AudienceTenantCustomers},
		"chosen types":       {"fixed", occasions.Settings{ContactTypes: []string{"customer", "prospect"}}, []string{"customer", "prospect"}, nil, AudienceTenantCustomers},
		"segment as it is":   {"fixed", occasions.Settings{SegmentID: "seg"}, nil, "seg", AudienceTenantCustomers},
		"segment plus types": {"fixed", occasions.Settings{SegmentID: "seg", ContactTypes: []string{"prospect"}}, []string{"prospect"}, "seg", AudienceTenantCustomers},
		"staff":              {"fixed", occasions.Settings{Audience: AudienceTenantUsers, ContactTypes: []string{"customer"}}, nil, nil, AudienceTenantUsers},
		"birthday":           {occasions.RuleDaily, occasions.Settings{}, []string{"customer"}, nil, AudienceTenantCustomers},
	} {
		a := tenantAudience(due(tc.rule, tc.s))
		if a["type"] != tc.kind || a["segment_id"] != tc.segment || strings.Join(stringList(a["contact_types"]), ",") != strings.Join(tc.types, ",") {
			t.Fatalf("%s: audience %v", name, a)
		}
		if _, daily := a["birth_day"]; daily != (tc.rule == occasions.RuleDaily) {
			t.Fatalf("%s: birthday filter %v", name, a)
		}
	}
}
