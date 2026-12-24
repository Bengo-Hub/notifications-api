package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	authclient "github.com/Bengo-Hub/shared-auth-client"
	"go.uber.org/zap"
)

// 13 November 2026: truload-backend sends tenant email with a bng_ platform service key (service
// "platform", role superuser). TryDeveloperKey kept only the key's tenant id, so the router saw no
// privileged claims and pinned every send to codevertex: Kura's and Hadia's mail went out through
// the platform account. The key's identity now reaches the request as claims.
func TestDeveloperKeyCarriesItsIdentity(t *testing.T) {
	auth := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Header.Get("X-API-Key") {
		case "bng_platform":
			_, _ = w.Write([]byte(`{"client_id":"c1","tenant_id":"t-codevertex","tenant_slug":"codevertex","roles":["superuser"],"service":"platform","environment":"production"}`))
		case "bng_tenant":
			_, _ = w.Write([]byte(`{"client_id":"c2","tenant_id":"t-acme","tenant_slug":"acme","roles":["developer"],"environment":"production"}`))
		case "bng_app_outlet":
			// What auth-api returns for a tenant's own App: service "tenant", role "service", and
			// the outlet a merged business's site key acts for.
			_, _ = w.Write([]byte(`{"client_id":"c3","tenant_id":"t-urban","tenant_slug":"urban-loft","roles":["service"],"service":"tenant","environment":"production","outlet_id":"o-nook","scopes":["notifications:read","notifications:write"]}`))
		case "bng_app_treasury":
			_, _ = w.Write([]byte(`{"client_id":"c4","tenant_id":"t-urban","roles":["service"],"service":"tenant","environment":"production","scopes":["treasury:*"]}`))
		default:
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	defer auth.Close()
	a := NewDeveloperKeyAuth(auth.URL, zap.NewNop())

	claimsFor := func(key string) *authclient.Claims {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, "/api/v1/notifications/messages", nil)
		r.Header.Set("X-API-Key", key)
		ctx, isDev := a.TryDeveloperKey(httptest.NewRecorder(), r)
		if !isDev || ctx == nil {
			t.Fatalf("%s not handled as a developer key", key)
		}
		c, ok := authclient.ClaimsFromContext(ctx)
		if !ok || c == nil {
			t.Fatalf("%s: no claims on the request", key)
		}
		return c
	}

	p := claimsFor("bng_platform")
	if !p.IsService || !p.IsPlatformOwner || p.TenantID != "t-codevertex" || p.Subject != "c1" {
		t.Fatalf("platform service key lost its identity: %+v", p)
	}
	ten := claimsFor("bng_tenant")
	if ten.IsService || ten.IsPlatformOwner || ten.TenantID != "t-acme" {
		t.Fatalf("an ordinary developer key must stay a plain tenant caller: %+v", ten)
	}
	app := claimsFor("bng_app_outlet")
	if !app.IsTenantApp || app.ActsForAnyTenant() || app.TenantID != "t-urban" || app.OutletID != "o-nook" || app.Subject != "c3" {
		t.Fatalf("a tenant App key keeps its tenant and outlet and is never a platform owner: %+v", app)
	}

	// A tenant's key made for another service is refused here.
	r := httptest.NewRequest(http.MethodPost, "/api/v1/notifications/messages", nil)
	r.Header.Set("X-API-Key", "bng_app_treasury")
	rec := httptest.NewRecorder()
	if ctx, isDev := a.TryDeveloperKey(rec, r); !isDev || ctx != nil || rec.Code != http.StatusForbidden {
		t.Fatalf("treasury-scoped key: handled=%v ctx=%v code=%d", isDev, ctx != nil, rec.Code)
	}
}
