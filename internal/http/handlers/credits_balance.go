package handlers

import (
	"context"
	"net/http"
	"strings"
	"time"

	authclient "github.com/Bengo-Hub/shared-auth-client"
	"github.com/google/uuid"
	"go.uber.org/zap"

	devauth "github.com/bengobox/notifications-api/internal/http/middleware"
	"github.com/bengobox/notifications-api/internal/modules/credits"
)

// Scopes that let a tenant API key read its own credit balances. Write implies read: a key that
// spends credits may see what it has left.
const (
	ScopeNotificationsRead  = "notifications:read"
	ScopeNotificationsWrite = "notifications:write"
	ScopeNotificationsAll   = "notifications:*"
)

// defaultBalanceTimeout is the whole budget for one subscriptions-api read, retries included.
const defaultBalanceTimeout = 3 * time.Second

// creditKind is one message kind in the balance answer.
type creditKind struct {
	Kind      string `json:"kind"`
	Channel   string `json:"channel"`
	Label     string `json:"label"`
	Metered   bool   `json:"metered"`
	Remaining *int64 `json:"remaining"`
	Unlimited bool   `json:"unlimited"`
	Exempt    bool   `json:"exempt"`
	Covered   bool   `json:"covered"`
	Available bool   `json:"available"`
	Reason    string `json:"reason,omitempty"`
	Bundle    int64  `json:"bundle_balance"`
	Quota     int64  `json:"quota_balance"`
	OwedUnits int64  `json:"owed_units"`
}

type creditBalancesResponse struct {
	TenantID     string       `json:"tenant_id"`
	GatingExempt bool         `json:"gating_exempt"`
	Kinds        []creditKind `json:"kinds"`
	AsOf         time.Time    `json:"as_of"`
	Cached       bool         `json:"cached"`
}

// CreditBalances handles GET /api/v1/notifications/credits: the remaining credits of the caller's
// own tenant per message kind, and whether the tenant is exempt from credit gating.
//
// The tenant is always the one the caller's credential belongs to (its claims). No tenant id is
// read from the request: no X-Tenant-ID, no query parameter, not even for platform owners, so the
// header that once leaked another tenant's data has no effect here. A tenant API key needs the
// notifications:read or notifications:write scope.
//
// Balances live in subscriptions-api. The caller's own credential is forwarded to its tenant route
// GET /api/v1/credits, so subscriptions-api resolves the same tenant from the same credential; the
// platform service key is never used for this. A good answer is cached per tenant for 30 seconds.
// When subscriptions-api does not answer within a few seconds the call answers 503 at once.
//
// @Summary Remaining credits of the caller's own tenant
// @Description Per message kind (SMS, each WhatsApp category, AI credits) from the subscriptions-api credit ledger, plus email, which is not paid per message. Never takes a tenant from the request.
// @Tags Notifications
// @Produce json
// @Success 200 {object} creditBalancesResponse
// @Failure 401 {object} errorResponse
// @Failure 403 {object} errorResponse
// @Failure 503 {object} errorResponse
// @Security bearerAuth
// @Security ApiKeyAuth
// @Router /notifications/credits [get]
func (h *NotificationHandler) CreditBalances(w http.ResponseWriter, r *http.Request) {
	claims, ok := authclient.ClaimsFromContext(r.Context())
	if !ok || claims == nil || strings.TrimSpace(claims.TenantID) == "" {
		jsonError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	tenantID, err := uuid.Parse(claims.TenantID)
	if err != nil || tenantID == uuid.Nil {
		jsonError(w, http.StatusForbidden, "the credential carries no tenant")
		return
	}

	cred, ok := balanceCredential(r, claims)
	if !ok {
		respondJSON(w, http.StatusForbidden, map[string]string{
			"error":   "insufficient_scope",
			"message": "this API key needs the notifications:read or notifications:write scope",
		})
		return
	}
	if h.credits == nil {
		h.balancesUnavailable(w)
		return
	}

	if cached, at, hit := h.balanceCache.Get(tenantID); hit {
		respondJSON(w, http.StatusOK, buildCreditBalances(tenantID, cached, at, true))
		return
	}

	timeout := h.balanceTimeout
	if timeout <= 0 {
		timeout = defaultBalanceTimeout
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	balances, err := h.credits.TenantBalances(ctx, cred)
	if err != nil {
		h.log.Warn("credit balances: subscriptions-api gave no answer", zap.String("tenant_id", tenantID.String()), zap.Error(err))
		h.balancesUnavailable(w)
		return
	}
	at := h.balanceCache.Put(tenantID, balances)
	respondJSON(w, http.StatusOK, buildCreditBalances(tenantID, balances, at, false))
}

func (h *NotificationHandler) balancesUnavailable(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "30")
	respondJSON(w, http.StatusServiceUnavailable, map[string]string{
		"error":   "credits_unavailable",
		"message": "Credit balances cannot be read right now. Try again in a minute.",
	})
}

// balanceCredential picks the credential to forward. An API key (a developer key, or any key
// without a user token beside it) must carry a notifications read or write scope; a signed-in user
// passed the read permission on the route.
func balanceCredential(r *http.Request, claims *authclient.Claims) (credits.Credential, bool) {
	apiKey := strings.TrimSpace(r.Header.Get("X-API-Key"))
	bearer := ""
	if h := r.Header.Get("Authorization"); len(h) > 7 && strings.EqualFold(h[:7], "bearer ") {
		bearer = strings.TrimSpace(h[7:])
	}
	if devauth.IsDeveloperKeyRequest(r.Context()) || (apiKey != "" && bearer == "") {
		if apiKey == "" || !claims.HasAnyScope(ScopeNotificationsRead, ScopeNotificationsWrite, ScopeNotificationsAll) {
			return credits.Credential{}, false
		}
		return credits.Credential{APIKey: apiKey}, true
	}
	if bearer == "" {
		return credits.Credential{}, false
	}
	return credits.Credential{Bearer: bearer}, true
}

// buildCreditBalances shapes the ledger's services into message kinds. Email comes first and is
// not metered: it counts against the plan's daily email limit, not against credits.
func buildCreditBalances(tenantID uuid.UUID, balances []credits.ServiceBalance, at time.Time, cached bool) creditBalancesResponse {
	kinds := []creditKind{{Kind: "email", Channel: "email", Label: "Email", Available: true, Covered: true}}
	messaging, exempt := 0, 0
	for _, b := range balances {
		k := creditKind{
			Kind: b.Service, Channel: creditChannel(b.Service), Label: b.Label, Metered: true,
			Unlimited: b.Unlimited, Exempt: b.Exempt, Covered: b.Covered, Available: b.Available,
			Reason: b.Reason, Bundle: b.BundleBalance, Quota: b.QuotaBalance, OwedUnits: b.OwedUnits,
		}
		if b.Name != "" {
			k.Label = b.Name
		}
		if !b.Unlimited {
			rem := b.Remaining()
			k.Remaining = &rem
		}
		if k.Channel == "sms" || k.Channel == "whatsapp" {
			messaging++
			if b.Exempt {
				exempt++
			}
		}
		kinds = append(kinds, k)
	}
	return creditBalancesResponse{
		TenantID:     tenantID.String(),
		GatingExempt: messaging > 0 && exempt == messaging,
		Kinds:        kinds,
		AsOf:         at.UTC(),
		Cached:       cached,
	}
}

func creditChannel(service string) string {
	switch {
	case service == credits.ServiceSMS:
		return "sms"
	case strings.HasPrefix(service, credits.ServiceWhatsApp):
		return "whatsapp"
	case strings.HasPrefix(service, "ai_"):
		return "ai"
	}
	return service
}
