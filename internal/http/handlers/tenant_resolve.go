package handlers

import (
	"net/http"

	httpware "github.com/Bengo-Hub/httpware"
	authclient "github.com/Bengo-Hub/shared-auth-client"
	"github.com/google/uuid"
)

// resolveActingTenantID resolves which tenant a request should operate on, supporting the
// platform-admin "act as tenant X" pattern (a persistent tenant-switcher in notifications-ui's
// top nav, mirrored from subscriptions-ui's identical mechanism): the frontend sends X-Tenant-ID/
// X-Tenant-Slug for the tenant an admin has selected, so this must be checked BEFORE falling back
// to the admin's own JWT tenant.
//
//   - Platform owner: X-Tenant-ID header first, then the legacy ?tenantId= query param, then the
//     JWT-derived tenant as a last resort.
//   - Regular tenant: always the tenant ID embedded in their own JWT claims. X-Tenant-ID/tenantId
//     are never honored for a non-platform-owner caller — a client-supplied header or query
//     param is not a security boundary on its own, and honoring it unconditionally (as this
//     helper used to) let any authenticated tenant user read or act on another tenant's data
//     simply by setting a header, across every handler that calls this helper (billing,
//     analytics, WhatsApp inbox/subscriptions, backups, preferences, RBAC, settings...). Fixed
//     2026-09-08 after an audit found tenant-scoped WhatsApp Inbox conversations were reachable
//     cross-tenant this way.
//
// Mirrors subscriptions-api's identical helper (internal/http/handlers/tenant.go) — that helper
// has the same header-trust gap and should get the same fix.
func resolveActingTenantID(r *http.Request) string {
	ctx := r.Context()

	if httpware.IsPlatformOwner(ctx) {
		if h := r.Header.Get("X-Tenant-ID"); h != "" {
			return h
		}
		if q := r.URL.Query().Get("tenantId"); q != "" {
			return q
		}
	}
	return httpware.GetTenantID(ctx)
}

// sendingTenant decides which tenant a send is billed to and attributed to. Platform owners and
// platform keys (the shared internal service key is a platform App) may name any tenant in the
// request body, because producers send on behalf of tenants. Every other caller, a tenant's own
// App key included, always sends as their own authenticated tenant: the body field is ignored, so
// a tenant can never bill or impersonate another tenant by naming it.
func sendingTenant(r *http.Request, bodyTenant, platformID string) string {
	acting := resolveActingTenantID(r)
	// Privileged callers only (the signed platform-owner claim; see the router's tenantContext).
	// Being in the platform tenant is not enough: that let any plain member of codevertex send,
	// and be billed, as any tenant (security audit 2026-11-10).
	if httpware.IsPlatformOwner(r.Context()) {
		if bodyTenant != "" {
			return bodyTenant
		}
		return acting
	}
	if acting != "" {
		return acting
	}
	return ""
}

// keyOutlet is the outlet an App key acts for, "" for every other caller. auth-api binds a merged
// business's own apps to its outlet (appoutlet), so that key sends as that outlet only. A user's
// token is left alone: its outlet claim is where they signed in, not a limit on what they send.
func keyOutlet(r *http.Request) string {
	c, ok := authclient.ClaimsFromContext(r.Context())
	if !ok || c == nil || !c.IsTenantApp {
		return ""
	}
	return c.OutletID
}

// tenantUUID resolves the requesting tenant from context (TenantV2 middleware), honoring the
// platform-admin tenant-switcher (X-Tenant-ID header, then legacy ?tenantId=) via
// resolveActingTenantID.
func tenantUUID(r *http.Request) (uuid.UUID, bool) {
	if s := resolveActingTenantID(r); s != "" {
		if id, err := uuid.Parse(s); err == nil && id != uuid.Nil {
			return id, true
		}
	}
	return uuid.Nil, false
}
