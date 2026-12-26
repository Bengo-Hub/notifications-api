package handlers

import (
	"context"
	"errors"
	"net/http"

	cache "github.com/Bengo-Hub/cache"
	"go.uber.org/zap"

	"github.com/bengobox/notifications-api/internal/platform/outletview"
	"github.com/bengobox/notifications-api/internal/providers"
)

// OutletLookup reads the effective brand and sender mode of one outlet of a tenant. An outlet the
// tenant does not have is an error.
type OutletLookup func(ctx context.Context, tenantID, outletID string) (cache.OutletBranding, error)

// OutletConnection makes the WhatsApp number endpoints act on the picked outlet's own number
// (outlet_id query or X-Outlet-ID): linking, status, registration, disconnect, the business
// profile and the templates read and write that outlet's number only, never the business's. With
// no outlet they act on the business's number.
func OutletConnection(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if outlet, _ := outletview.Picked(r); outlet != "" {
			r = r.WithContext(providers.WithOutlet(r.Context(), providers.OutletScope{ID: outlet, OwnSender: true}))
		}
		next.ServeHTTP(w, r)
	})
}

// sendingOutlet puts the picked outlet on the request's context as the worker does for a real
// send: an outlet that sends as itself has its own number only, a branch falls back to the
// business's. With no outlet picked the context is unchanged and the brand empty.
func sendingOutlet(r *http.Request, tenantID string, lookup OutletLookup) (context.Context, cache.OutletBranding, error) {
	id, _ := outletview.Picked(r)
	if id == "" {
		return r.Context(), cache.OutletBranding{}, nil
	}
	if lookup == nil {
		return r.Context(), cache.OutletBranding{}, errors.New("outlets are not configured")
	}
	b, err := lookup(r.Context(), tenantID, id)
	if err != nil {
		return r.Context(), cache.OutletBranding{}, err
	}
	return providers.WithOutlet(r.Context(), providers.OutletScope{ID: id, OwnSender: b.Own()}), b, nil
}

// WithOutlets lets the handler check that an outlet belongs to the business before a number is
// linked to it, and say how an outlet without a number sends.
func (h *WhatsAppEmbeddedSignupHandler) WithOutlets(fn OutletLookup) *WhatsAppEmbeddedSignupHandler {
	h.outlets = fn
	return h
}

// linkTargetOK answers and returns false when the number may not be linked here: the picked outlet
// is not one of the business's (the number would be saved where no send looks for it), or the
// number already belongs to another business or outlet. A number serves one of them only, or its
// inbound chats would have two owners. An empty wabaID leaves the WhatsApp account unchecked.
func (h *WhatsAppEmbeddedSignupHandler) linkTargetOK(ctx context.Context, w http.ResponseWriter, tenantID, phoneNumberID, wabaID string) bool {
	if outlet := providers.OutletFrom(ctx).ID; outlet != "" && h.outlets != nil {
		if _, err := h.outlets(ctx, tenantID, outlet); err != nil {
			h.log.Warn("whatsapp link: outlet not found", zap.String("tenant_id", tenantID), zap.String("outlet_id", outlet), zap.Error(err))
			jsonError(w, http.StatusConflict, "the picked outlet could not be found in this business: pick it again, then link the number")
			return false
		}
	}
	if h.linkedElsewhere == nil {
		return true
	}
	taken, err := h.linkedElsewhere(ctx, tenantID, phoneNumberID, wabaID)
	if err != nil {
		h.log.Error("whatsapp link: checking existing links failed", zap.String("tenant_id", tenantID), zap.Error(err))
		jsonError(w, http.StatusInternalServerError, "could not check whether the number is already linked, try again")
		return false
	}
	if taken {
		jsonError(w, http.StatusConflict, "this number or WhatsApp account is already linked to another business or outlet: disconnect it there first")
		return false
	}
	return true
}

// outletWithoutNumber says what an outlet with no number of its own does: send as itself (nothing
// goes out until one is linked) or from the business's number.
func (h *WhatsAppEmbeddedSignupHandler) outletWithoutNumber(ctx context.Context, tenantID string, out map[string]any) {
	outlet := providers.OutletFrom(ctx).ID
	if outlet == "" || h.outlets == nil {
		return
	}
	b, err := h.outlets(ctx, tenantID, outlet)
	if err != nil {
		h.log.Warn("whatsapp status: outlet not read", zap.String("tenant_id", tenantID), zap.String("outlet_id", outlet), zap.Error(err))
		return
	}
	out["outlet_sends_as_itself"] = b.Own()
	if !b.Own() {
		out["business_phone_number_id"], _, _ = h.linkedNumber(providers.WithoutOutlet(ctx), tenantID)
	}
}
