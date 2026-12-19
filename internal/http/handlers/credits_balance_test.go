package handlers

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	serviceclient "github.com/Bengo-Hub/shared-service-client"
	"go.uber.org/zap"

	devauth "github.com/bengobox/notifications-api/internal/http/middleware"
	"github.com/bengobox/notifications-api/internal/modules/credits"
)

const (
	nookTenantID  = "83b580e7-44e1-471a-9854-7c163022ac4d"
	otherTenantID = "0f1e2d3c-4b5a-4968-8776-655443322110"
)

// fakeKeyAuth stands in for auth-api's key validation (GET /api/v1/admin/api-keys/validate), the
// call TryDeveloperKey makes.
func fakeKeyAuth(t *testing.T) *devauth.DeveloperKeyAuth {
	t.Helper()
	keys := map[string]string{
		"bng_app_nook":     `{"client_id":"nook","tenant_id":"` + nookTenantID + `","tenant_slug":"the-nook","scopes":["notifications:write"],"environment":"production"}`,  // secret-scan:allow (fake test key)
		"bng_app_nookread": `{"client_id":"nook-r","tenant_id":"` + nookTenantID + `","tenant_slug":"the-nook","scopes":["notifications:read"],"environment":"production"}`, // secret-scan:allow (fake test key)
		"bng_app_nookmail": `{"client_id":"nook-m","tenant_id":"` + nookTenantID + `","tenant_slug":"the-nook","scopes":["email:send"],"environment":"production"}`,         // secret-scan:allow (fake test key)
		"bng_app_other":    `{"client_id":"other","tenant_id":"` + otherTenantID + `","tenant_slug":"other","scopes":["notifications:read"],"environment":"production"}`,    // secret-scan:allow (fake test key)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := keys[r.Header.Get("X-API-Key")]
		if !ok || r.URL.Path != "/api/v1/admin/api-keys/validate" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return devauth.NewDeveloperKeyAuth(srv.URL, zap.NewNop())
}

// snapshotJSON is one entry of subscriptions-api's GET /api/v1/credits "services" list, with the
// JSON names of its credits.ServiceSnapshot.
func snapshotJSON(service, label, name string, bundle, quota int64, exempt, unlimited bool) string {
	return fmt.Sprintf(`{"service":%q,"label":%q,"name":%q,"exempt":%t,"covered":true,"available":true,`+
		`"bundle_balance":%d,"quota_balance":%d,"unlimited":%t,"auto_renew":false,"overage_pending_kes":0,`+
		`"overage_cap_kes":500,"unit_price_kes":1,"bundles":[],"tiers":[],"period_start":"2026-12-01T00:00:00Z",`+
		`"used_this_period":0,"added_this_period":0,"owed_units":0}`, service, label, name, exempt, bundle, quota, unlimited)
}

// fakeSubscriptions answers GET /api/v1/credits like subscriptions-api: the tenant comes from the
// forwarded key alone. It fails the test on anything else the real route would not read or that
// could name another tenant.
type fakeSubscriptions struct {
	t     *testing.T
	calls atomic.Int32
	mu    sync.Mutex
	keys  []string
}

func (f *fakeSubscriptions) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.calls.Add(1)
	if r.Method != http.MethodGet || r.URL.Path != "/api/v1/credits" || r.URL.RawQuery != "" {
		f.t.Errorf("unexpected request %s %s?%s", r.Method, r.URL.Path, r.URL.RawQuery)
	}
	if h := r.Header.Get("X-Tenant-ID"); h != "" {
		f.t.Errorf("X-Tenant-ID %q forwarded to subscriptions-api", h)
	}
	if r.Header.Get("Authorization") != "" {
		f.t.Errorf("Authorization forwarded beside an API key")
	}
	key := r.Header.Get("X-API-Key")
	f.mu.Lock()
	f.keys = append(f.keys, key)
	f.mu.Unlock()
	var services string
	switch key {
	case "bng_app_nook", "bng_app_nookread": // secret-scan:allow (fake test key)
		services = snapshotJSON("ai_credits", "AI credits", "", 0, 0, false, false) + "," +
			snapshotJSON("sms", "SMS", "", 120, 30, false, false) + "," +
			snapshotJSON("whatsapp_marketing", "WhatsApp", "Promotions and broadcasts", 12, 0, false, false) + "," +
			snapshotJSON("whatsapp_utility", "WhatsApp", "Order, payment and account updates", 837, 0, false, false)
	case "bng_app_other": // secret-scan:allow (fake test key)
		services = snapshotJSON("sms", "SMS", "", 0, 0, true, true) + "," +
			snapshotJSON("whatsapp_utility", "WhatsApp", "Order, payment and account updates", 0, 0, true, true)
	default:
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"services":[` + services + `],"purchase_issues":[]}`))
}

func balanceHandler(t *testing.T, subs http.Handler, timeout time.Duration) *NotificationHandler {
	t.Helper()
	srv := httptest.NewServer(subs)
	t.Cleanup(srv.Close)
	cfg := serviceclient.DefaultConfig(srv.URL, "subscriptions-api", zap.NewNop())
	cfg.MaxElapsedTime = 2 * time.Second
	return &NotificationHandler{
		log:            zap.NewNop(),
		credits:        credits.New(serviceclient.New(cfg), "platform-internal-key"),
		balanceCache:   credits.NewBalanceCache(30 * time.Second),
		balanceTimeout: timeout,
	}
}

// callBalances runs the request through the developer key check, as the router does, then the
// handler. extra headers are set before the key check.
func callBalances(t *testing.T, h *NotificationHandler, auth *devauth.DeveloperKeyAuth, key, target string, extra map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, target, nil)
	r.Header.Set("X-API-Key", key)
	for k, v := range extra {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	ctx, isDev := auth.TryDeveloperKey(w, r)
	if !isDev || ctx == nil {
		t.Fatalf("%s not accepted as a developer key (status %d)", key, w.Code)
	}
	h.CreditBalances(w, r.WithContext(ctx))
	return w
}

func decodeBalances(t *testing.T, w *httptest.ResponseRecorder) creditBalancesResponse {
	t.Helper()
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	var out creditBalancesResponse
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func kindByName(resp creditBalancesResponse, kind string) (creditKind, bool) {
	for _, k := range resp.Kinds {
		if k.Kind == kind {
			return k, true
		}
	}
	return creditKind{}, false
}

// The Nook's key always reads The Nook's balances: an X-Tenant-ID header or tenantId query naming
// another tenant is ignored, the platform service key is never used, and each tenant's cache entry
// stays its own.
func TestCreditBalancesOwnTenantOnly(t *testing.T) {
	subs := &fakeSubscriptions{t: t}
	h := balanceHandler(t, subs, time.Second)
	auth := fakeKeyAuth(t)

	resp := decodeBalances(t, callBalances(t, h, auth, "bng_app_nook", // secret-scan:allow (fake test key)
		"/api/v1/notifications/credits?tenantId="+otherTenantID, map[string]string{"X-Tenant-ID": otherTenantID}))
	if resp.TenantID != nookTenantID {
		t.Fatalf("tenant_id = %s, want the key's own tenant %s", resp.TenantID, nookTenantID)
	}
	if sms, _ := kindByName(resp, "sms"); sms.Remaining == nil || *sms.Remaining != 150 {
		t.Fatalf("sms remaining = %v, want 150 (The Nook's balance)", sms.Remaining)
	}

	other := decodeBalances(t, callBalances(t, h, auth, "bng_app_other", "/api/v1/notifications/credits", nil)) // secret-scan:allow (fake test key)
	if other.TenantID != otherTenantID || !other.GatingExempt {
		t.Fatalf("other tenant got %+v", other)
	}
	again := decodeBalances(t, callBalances(t, h, auth, "bng_app_nook", "/api/v1/notifications/credits", nil)) // secret-scan:allow (fake test key)
	if again.TenantID != nookTenantID || again.GatingExempt || !again.Cached {
		t.Fatalf("The Nook's cached answer = %+v", again)
	}
	if n := subs.calls.Load(); n != 2 {
		t.Fatalf("subscriptions-api called %d times, want 2 (one per tenant, then the cache)", n)
	}
	subs.mu.Lock()
	defer subs.mu.Unlock()
	for _, k := range subs.keys {
		if k == "platform-internal-key" {
			t.Fatal("the platform service key was sent for a tenant balance")
		}
	}
}

func TestCreditBalancesScope(t *testing.T) {
	subs := &fakeSubscriptions{t: t}
	h := balanceHandler(t, subs, time.Second)
	auth := fakeKeyAuth(t)

	w := callBalances(t, h, auth, "bng_app_nookmail", "/api/v1/notifications/credits", nil) // secret-scan:allow (fake test key)
	if w.Code != http.StatusForbidden {
		t.Fatalf("key without a notifications scope: status %d, want 403", w.Code)
	}
	if subs.calls.Load() != 0 {
		t.Fatal("subscriptions-api was asked for a key without the scope")
	}
	if resp := decodeBalances(t, callBalances(t, h, auth, "bng_app_nookread", "/api/v1/notifications/credits", nil)); resp.TenantID != nookTenantID { // secret-scan:allow (fake test key)
		t.Fatalf("notifications:read key: %+v", resp)
	}
}

// subscriptions-api down or slow: 503 within the short budget, never a hang, and the failure is not
// cached (the next call after it recovers gets the balances).
func TestCreditBalancesSubscriptionsDown(t *testing.T) {
	auth := fakeKeyAuth(t)

	release := make(chan struct{})
	slow := balanceHandler(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}), 300*time.Millisecond)
	defer close(release)
	start := time.Now()
	w := callBalances(t, slow, auth, "bng_app_nook", "/api/v1/notifications/credits", nil) // secret-scan:allow (fake test key)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("slow subscriptions-api: status %d, want 503", w.Code)
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("slow subscriptions-api held the call %s", took)
	}
	if w.Header().Get("Retry-After") == "" {
		t.Fatal("503 without Retry-After")
	}

	var up atomic.Bool
	backing := &fakeSubscriptions{t: t}
	flaky := balanceHandler(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !up.Load() {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		backing.ServeHTTP(w, r)
	}), 300*time.Millisecond)
	if w := callBalances(t, flaky, auth, "bng_app_nook", "/api/v1/notifications/credits", nil); w.Code != http.StatusServiceUnavailable { // secret-scan:allow (fake test key)
		t.Fatalf("failing subscriptions-api: status %d, want 503", w.Code)
	}
	up.Store(true)
	if resp := decodeBalances(t, callBalances(t, flaky, auth, "bng_app_nook", "/api/v1/notifications/credits", nil)); resp.Cached { // secret-scan:allow (fake test key)
		t.Fatal("a failure was cached")
	}
}

func TestCreditBalancesResponseShape(t *testing.T) {
	h := balanceHandler(t, &fakeSubscriptions{t: t}, time.Second)
	w := callBalances(t, h, fakeKeyAuth(t), "bng_app_nook", "/api/v1/notifications/credits", nil) // secret-scan:allow (fake test key)

	var raw map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"tenant_id", "gating_exempt", "kinds", "as_of", "cached"} {
		if _, ok := raw[field]; !ok {
			t.Errorf("response has no %q: %s", field, w.Body.String())
		}
	}

	resp := decodeBalances(t, w)
	if resp.Kinds[0].Kind != "email" || resp.Kinds[0].Metered || resp.Kinds[0].Remaining != nil {
		t.Fatalf("first kind must be unmetered email: %+v", resp.Kinds[0])
	}
	wa, ok := kindByName(resp, "whatsapp_utility")
	if !ok || wa.Channel != "whatsapp" || wa.Label != "Order, payment and account updates" || wa.Remaining == nil || *wa.Remaining != 837 || !wa.Metered {
		t.Fatalf("whatsapp_utility kind = %+v", wa)
	}
	if ai, ok := kindByName(resp, "ai_credits"); !ok || ai.Channel != "ai" {
		t.Fatalf("ai_credits kind = %+v", ai)
	}
	if len(resp.Kinds) != 5 {
		t.Fatalf("%d kinds, want email plus the 4 the ledger reported", len(resp.Kinds))
	}

	other := decodeBalances(t, callBalances(t, h, fakeKeyAuth(t), "bng_app_other", "/api/v1/notifications/credits", nil)) // secret-scan:allow (fake test key)
	if sms, _ := kindByName(other, "sms"); !sms.Unlimited || sms.Remaining != nil {
		t.Fatalf("unlimited kind must have no remaining count: %+v", sms)
	}
}
