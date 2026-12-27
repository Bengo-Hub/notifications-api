package main

import (
	"context"

	"github.com/bengobox/notifications-api/internal/providers"
)

// emailRoute is one account an email can go out from.
type emailRoute struct {
	ctx       context.Context // carries the outlet the account is resolved for
	tenantID  string
	preferred string
	owner     string // providers.OwnerOutlet, OwnerBusiness or OwnerPlatform, for the log
	// key is the account in the circuit breaker. An outlet's own account has its own, so its wrong
	// password never stops the business's mail.
	key string
}

// emailRoutes are the accounts an email for tenantID is tried on, in order: the outlet's own when
// it saved one, the business's (the platform's when it has none), then the platform's.
func emailRoutes(ctx context.Context, pm *providers.Manager, tenantID, preferred string) []emailRoute {
	var routes []emailRoute
	if pm.OutletHasAccount(ctx, tenantID, "email", preferred) {
		routes = append(routes, emailRoute{ctx: ctx, tenantID: tenantID, preferred: preferred,
			owner: providers.OwnerOutlet, key: tenantID + "/" + providers.OutletFrom(ctx).ID})
		ctx = providers.WithoutOutlet(ctx)
	}
	platform := emailRoute{ctx: ctx, tenantID: pm.PlatformID, owner: providers.OwnerPlatform, key: pm.PlatformID}
	if tenantID == pm.PlatformID {
		platform.preferred = preferred
		return append(routes, platform)
	}
	return append(routes, emailRoute{ctx: ctx, tenantID: tenantID, preferred: preferred,
		owner: providers.OwnerBusiness, key: tenantID}, platform)
}

// openRoutes drops the accounts whose login failed recently: every attempt there is a doomed login,
// and bursts of failed logins trip the provider's abuse detection (Zoho 550 5.4.6). The platform's
// account, the last one, is always kept.
func openRoutes(routes []emailRoute, coolingDown func(key string) bool) []emailRoute {
	last := len(routes) - 1
	open := make([]emailRoute, 0, len(routes))
	for i, r := range routes {
		if i == last || !coolingDown(r.key) {
			open = append(open, r)
		}
	}
	return open
}
