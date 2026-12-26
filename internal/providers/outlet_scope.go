package providers

import (
	"context"
	"strings"

	pcfg "github.com/bengobox/notifications-api/internal/providers/config"
)

// A send can be for one outlet of a tenant: a business merged into another keeps its own sender
// as an outlet of the business it joined. The worker puts the outlet on the send's context with
// WithOutlet and every provider lookup below the send reads it, so callers that never name an
// outlet resolve exactly as before.

type outletScopeKey struct{}

// OutletScope is the outlet a send is for. OwnSender is true when the outlet's brand sends as
// itself (auth's sender mode "own"): the parent tenant's own accounts and sender details are then
// never used for it, only the outlet's own and the platform's.
type OutletScope struct {
	ID        string
	OwnSender bool
}

// WithOutlet returns ctx carrying the outlet a send is for. An empty id leaves ctx unchanged.
func WithOutlet(ctx context.Context, o OutletScope) context.Context {
	o.ID = strings.TrimSpace(o.ID)
	if o.ID == "" {
		return ctx
	}
	return context.WithValue(ctx, outletScopeKey{}, o)
}

// WithoutOutlet returns ctx for the business itself, whatever outlet it carried.
func WithoutOutlet(ctx context.Context) context.Context {
	return context.WithValue(ctx, outletScopeKey{}, OutletScope{})
}

// OutletFrom is the outlet ctx carries, the zero value when none.
func OutletFrom(ctx context.Context) OutletScope {
	o, _ := ctx.Value(outletScopeKey{}).(OutletScope)
	return o
}

// scope is the settings scope of a send for tenantID with the outlet ctx carries.
func scope(ctx context.Context, tenantID string) pcfg.Scope {
	o := OutletFrom(ctx)
	return pcfg.Scope{TenantID: tenantID, OutletID: o.ID, OwnSender: o.OwnSender}
}

// ownSettings is the account a send's scope brings itself, taken as one unit like every account
// in provider_scope.go: the outlet's own rows when it saved any for this provider, else the
// tenant's own rows unless the outlet sends as itself, in which case nothing (the platform's
// account is used). Keys are never mixed between the outlet and the tenant.
func (m *Manager) ownSettings(ctx context.Context, s pcfg.Scope, channel, provider string) (pcfg.Settings, error) {
	if s.TenantID == "" {
		return pcfg.Settings{}, nil
	}
	if s.OutletID != "" {
		outletOnly := pcfg.Scope{TenantID: s.TenantID, OutletID: s.OutletID, OwnSender: true}
		own, err := pcfg.LoadScopedProviderSettings(ctx, m.dbCfg, outletOnly, m.env, channel, provider, m.decryptionKey, false)
		if err != nil || len(own) > 0 || s.OwnSender {
			return nonNilSettings(own), err
		}
	}
	own, err := pcfg.LoadTenantOnlyProviderSettings(ctx, m.dbCfg, s.TenantID, m.env, channel, provider, m.decryptionKey)
	return nonNilSettings(own), err
}

func nonNilSettings(s pcfg.Settings) pcfg.Settings {
	if s == nil {
		return pcfg.Settings{}
	}
	return s
}
