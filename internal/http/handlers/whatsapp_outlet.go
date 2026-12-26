package handlers

import (
	"net/http"

	"github.com/bengobox/notifications-api/internal/platform/outletview"
	"github.com/bengobox/notifications-api/internal/providers"
)

// OutletConnection makes the WhatsApp connection endpoints act on the picked outlet's own number
// (outlet_id query or X-Outlet-ID): linking, status, registration and disconnect read and write
// that outlet's settings only. With no outlet they act on the business's number.
func OutletConnection(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if outlet, _ := outletview.Picked(r); outlet != "" {
			r = r.WithContext(providers.WithOutlet(r.Context(), providers.OutletScope{ID: outlet, OwnSender: true}))
		}
		next.ServeHTTP(w, r)
	})
}
