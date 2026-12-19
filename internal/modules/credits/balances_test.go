package credits

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
)

// subscriptionsCreditsList is the body subscriptions-api's CreditsHandler.List writes for GET
// /api/v1/credits: {"services": []credits.ServiceSnapshot, "purchase_issues": [...]}, with the JSON
// names of ServiceSnapshot (subscriptions-api internal/modules/credits/snapshot.go).
const subscriptionsCreditsList = `{"services":[
 {"service":"sms","label":"SMS","exempt":false,"covered":true,"available":true,"bundle_balance":120,"quota_balance":30,
  "unlimited":false,"auto_renew":false,"overage_pending_kes":0,"overage_cap_kes":500,"unit_price_kes":1,"bundles":[],"tiers":[],
  "period_start":"2026-12-01T00:00:00Z","used_this_period":12,"added_this_period":100,"owed_units":0},
 {"service":"whatsapp_utility","label":"WhatsApp","group":"whatsapp","name":"Order, payment and account updates",
  "meta_category":"UTILITY","explainer":"Messages about something a customer did or asked for.","exempt":false,"covered":true,
  "available":true,"bundle_balance":837,"quota_balance":0,"unlimited":false,"auto_renew":false,"overage_pending_kes":0,
  "overage_cap_kes":500,"unit_price_kes":1,"bundles":[],"tiers":[],"period_start":"2026-12-01T00:00:00Z",
  "used_this_period":4,"added_this_period":0,"owed_units":0}
],"purchase_issues":[]}`

// The balance read forwards the caller's own credential to subscriptions-api's tenant route and
// nothing else: no platform service key, no tenant id in the query, no X-Tenant-ID. That route
// resolves the tenant from the credential (TenantV2, resolveOwnTenantID), which is what keeps the
// answer to the caller's own tenant.
func TestTenantBalancesForwardsOnlyTheCallersCredential(t *testing.T) {
	var gotKey, gotAuth, gotTenantHeader, gotQuery, gotPath, gotMethod string
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath, gotQuery = r.Method, r.URL.Path, r.URL.RawQuery
		gotKey, gotAuth, gotTenantHeader = r.Header.Get("X-API-Key"), r.Header.Get("Authorization"), r.Header.Get("X-Tenant-ID")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(subscriptionsCreditsList))
	})

	got, err := c.TenantBalances(context.Background(), Credential{APIKey: "bng_app_nook"}) // secret-scan:allow (fake test key)
	if err != nil {
		t.Fatal(err)
	}
	if gotMethod != http.MethodGet || gotPath != "/api/v1/credits" || gotQuery != "" {
		t.Fatalf("request = %s %s?%s, want GET /api/v1/credits with no query", gotMethod, gotPath, gotQuery)
	}
	if gotKey != "bng_app_nook" { // secret-scan:allow (fake test key)
		t.Fatalf("X-API-Key = %q, want the caller's key (never the platform service key)", gotKey)
	}
	if gotAuth != "" || gotTenantHeader != "" {
		t.Fatalf("extra identity sent: Authorization %q, X-Tenant-ID %q", gotAuth, gotTenantHeader)
	}
	if len(got) != 2 || got[0].Service != ServiceSMS || got[0].BundleBalance != 120 || got[0].QuotaBalance != 30 || got[0].Remaining() != 150 {
		t.Fatalf("sms balance decoded wrong: %+v", got)
	}
	if got[1].Service != ServiceWhatsAppUtility || got[1].Name != "Order, payment and account updates" || got[1].Remaining() != 837 || !got[1].Available {
		t.Fatalf("whatsapp balance decoded wrong: %+v", got[1])
	}

	// A signed-in user's token goes as a bearer token instead.
	if _, err := c.TenantBalances(context.Background(), Credential{Bearer: "jwt-token"}); err != nil {
		t.Fatal(err)
	}
	if gotAuth != "Bearer jwt-token" || gotKey != "" || gotTenantHeader != "" {
		t.Fatalf("bearer call sent Authorization %q, X-API-Key %q, X-Tenant-ID %q", gotAuth, gotKey, gotTenantHeader)
	}
}

func TestTenantBalancesUnavailable(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	})
	if _, err := c.TenantBalances(context.Background(), Credential{APIKey: "bng_app_nook"}); !errors.Is(err, ErrBalancesUnavailable) { // secret-scan:allow (fake test key)
		t.Fatalf("refused credential: err = %v, want ErrBalancesUnavailable", err)
	}
	if _, err := c.TenantBalances(context.Background(), Credential{}); !errors.Is(err, ErrBalancesUnavailable) {
		t.Fatalf("no credential: err = %v, want ErrBalancesUnavailable", err)
	}
}

func TestBalanceCacheExpiresAndKeepsTenantsApart(t *testing.T) {
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	c := NewBalanceCache(30 * time.Second)
	c.now = func() time.Time { return now }
	a, b := uuid.New(), uuid.New()

	c.Put(a, []ServiceBalance{{Service: ServiceSMS, BundleBalance: 5}})
	if _, _, hit := c.Get(b); hit {
		t.Fatal("tenant b read tenant a's balances")
	}
	got, _, hit := c.Get(a)
	if !hit || got[0].BundleBalance != 5 {
		t.Fatalf("fresh entry missed: %v %+v", hit, got)
	}
	now = now.Add(30 * time.Second)
	if _, _, hit := c.Get(a); hit {
		t.Fatal("entry served after its 30 seconds")
	}
}
