package router

import (
	"net/http"
	"strings"

	authclient "github.com/Bengo-Hub/shared-auth-client"
)

// outletKeyRoutes are the only tenant routes an App key bound to one outlet may use: sending,
// rendering what a send would carry, the shared credit balance, and a sandbox key's sent list.
// Everything else on the tenant (delivery logs, the WhatsApp inbox, settings) belongs to the
// whole business the outlet joined, which such a key must not read.
var outletKeyRoutes = []struct{ method, suffix string }{
	{http.MethodPost, "/notifications/messages"},
	{http.MethodPost, "/notifications/messages/render"},
	{http.MethodGet, "/notifications/credits"},
	{http.MethodGet, "/sandbox/messages"},
}

// outletKeyLimit refuses an outlet-bound App key on any other tenant route. auth-api binds a
// merged business's own apps to its outlet (appoutlet), so its website keeps sending as itself
// after the merge without seeing the rest of the business. Users and platform keys pass through.
func outletKeyLimit(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, ok := authclient.ClaimsFromContext(r.Context())
		if !ok || c == nil || !c.IsTenantApp || c.OutletID == "" {
			next.ServeHTTP(w, r)
			return
		}
		path := strings.TrimRight(r.URL.Path, "/")
		for _, route := range outletKeyRoutes {
			if r.Method == route.method && strings.HasSuffix(path, route.suffix) {
				next.ServeHTTP(w, r)
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":"this key acts for one outlet and may only send"}`))
	})
}
