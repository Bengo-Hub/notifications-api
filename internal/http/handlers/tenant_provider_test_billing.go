package handlers

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/bengobox/notifications-api/internal/modules/credits"
	"github.com/bengobox/notifications-api/internal/providers"
)

// billProviderTest holds a test that really sends an SMS or a WhatsApp message to the worker's
// billing rules, so the Test button is no way around them. A test without a recipient only reads
// the account, and the platform's own tests are never billed. refusal says why the test may not go
// out. refund gives back what was charged and must be called when the send fails.
func (h *TenantProviders) billProviderTest(r *http.Request, tenantID string, req testTenantProviderRequest) (refund func(), refusal string) {
	none := func() {}
	label := map[string]string{"sms": "SMS", "whatsapp": "WhatsApp"}[req.ProviderType]
	if label == "" || req.To == "" || tenantID == h.PlatformID {
		return none, ""
	}
	// The SMS gateway takes a list in one call, which would send many messages for one charge.
	if req.ProviderType == "sms" && strings.ContainsAny(req.To, ",;") {
		return none, "enter one phone number"
	}
	tid, ok := tenantUUID(r)
	if !ok || h.credits == nil {
		return none, label + " billing is unavailable"
	}

	ctx := r.Context()
	if req.ProviderType == "whatsapp" {
		// The test goes out as the approved utility template (Meta bills it to the tenant's own
		// account) or a free text; this only asks whether any WhatsApp category would allow a send,
		// and consumes no Codevertex credits.
		dec, err := h.credits.CheckAnyWhatsApp(ctx, tid)
		if err != nil {
			return none, label + " billing could not be checked"
		}
		if !dec.Allowed {
			return none, credits.RefusalMessage(credits.ServiceWhatsApp, dec.Reason)
		}
		return none, ""
	}

	key := "provider-test:" + uuid.NewString()
	dec, err := h.credits.Consume(ctx, tid, credits.ServiceSMS, int64(credits.SMSSegments(providers.TestSMSText)), key, "SMS: provider test", false)
	if err != nil {
		h.logger.Warn("sms test held: credit check failed", zap.String("tenant_id", tenantID), zap.Error(err))
		return none, label + " billing could not be checked"
	}
	if !dec.Allowed {
		return none, credits.RefusalMessage(credits.ServiceSMS, dec.Reason)
	}
	if !dec.Charged() {
		return none, ""
	}
	return func() {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if rerr := h.credits.Refund(rctx, tid, credits.ServiceSMS, key); rerr != nil {
			h.logger.Error("credit refund after a failed SMS test did not go through; support must reconcile",
				zap.String("tenant_id", tenantID), zap.String("key", key), zap.Error(rerr))
		}
	}, ""
}
