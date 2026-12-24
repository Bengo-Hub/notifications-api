package router

import (
	"net/http"
	"net/http/httptest"
	"testing"

	httpware "github.com/Bengo-Hub/httpware"
	authclient "github.com/Bengo-Hub/shared-auth-client"
)

// Security audit 2026-11-10: any member of the codevertex tenant was marked platform owner (slug
// check), and the handlers let a platform owner act for any tenant through X-Tenant-ID, so a plain
// member there could read and send another tenant's notifications. Only the signed
// is_platform_owner claim is privileged (platform App keys carry it through the superuser role).
// 2026-12-24: every App key is a service caller, a tenant's own included, so IsService alone let
// The Nook's site key act for any tenant.
func TestTenantContextPrivilege(t *testing.T) {
	var gotPO bool
	h := tenantContext()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPO = httpware.IsPlatformOwner(r.Context())
	}))
	privileged := func(c *authclient.Claims) bool {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r = r.WithContext(authclient.ContextWithClaims(r.Context(), c))
		h.ServeHTTP(httptest.NewRecorder(), r)
		return gotPO
	}
	const own = "11111111-1111-1111-1111-111111111111"
	if privileged(&authclient.Claims{TenantID: own, TenantSlug: "codevertex"}) {
		t.Fatal("a plain codevertex member must not be a platform owner")
	}
	if !privileged(&authclient.Claims{TenantID: own, TenantSlug: "codevertex", IsPlatformOwner: true}) {
		t.Fatal("the signed platform-owner claim is privileged")
	}
	if privileged(&authclient.Claims{TenantID: own, TenantSlug: "the-nook", ServiceName: "tenant", IsService: true, IsTenantApp: true}) {
		t.Fatal("a tenant's own App key must stay pinned to its tenant")
	}
	if !privileged(&authclient.Claims{TenantID: own, TenantSlug: "codevertex", ServiceName: "platform", IsService: true, IsPlatformOwner: true}) {
		t.Fatal("a platform App key is privileged (producers send on behalf of tenants)")
	}
}

// After The Nook joins Urban Loft its site key acts for The Nook's outlet: it may send, render and
// read credits, but not read the rest of the business (logs, inbox, settings).
func TestOutletKeyLimit(t *testing.T) {
	h := outletKeyLimit(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	status := func(c *authclient.Claims, method, path string) int {
		r := httptest.NewRequest(method, path, nil)
		if c != nil {
			r = r.WithContext(authclient.ContextWithClaims(r.Context(), c))
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec.Code
	}
	key := &authclient.Claims{TenantID: "t-urban", IsService: true, IsTenantApp: true, ServiceName: "tenant", OutletID: "o-nook"}
	for _, ok := range []struct{ method, path string }{
		{http.MethodPost, "/api/v1/notifications/messages"},
		{http.MethodPost, "/api/v1/notifications/messages/render"},
		{http.MethodGet, "/api/v1/notifications/credits"},
		{http.MethodGet, "/api/v1/sandbox/messages/"},
	} {
		if got := status(key, ok.method, ok.path); got != http.StatusNoContent {
			t.Errorf("%s %s = %d, want allowed", ok.method, ok.path, got)
		}
	}
	for _, no := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/analytics/logs"},
		{http.MethodGet, "/api/v1/whatsapp/conversations/"},
		{http.MethodGet, "/api/v1/notifications/messages"},
	} {
		if got := status(key, no.method, no.path); got != http.StatusForbidden {
			t.Errorf("%s %s = %d, want 403", no.method, no.path, got)
		}
	}
	tenantWide := &authclient.Claims{TenantID: "t-urban", IsService: true, IsTenantApp: true, ServiceName: "tenant"}
	user := &authclient.Claims{TenantID: "t-urban", OutletID: "o-nook"}
	platform := &authclient.Claims{TenantID: "t-cv", IsService: true, IsPlatformOwner: true, OutletID: "o-x"}
	for _, c := range []*authclient.Claims{tenantWide, user, platform, nil} {
		if got := status(c, http.MethodGet, "/api/v1/analytics/logs"); got != http.StatusNoContent {
			t.Errorf("%+v: = %d, only an outlet-bound App key is limited", c, got)
		}
	}
}
