package providers

import (
	"context"
	"slices"
	"strings"

	pcfg "github.com/bengobox/notifications-api/internal/providers/config"
)

// A send can be for one outlet of a tenant: a branch, or a business merged into another that keeps
// its own sender. The worker puts the outlet on the send's context with WithOutlet and every
// provider lookup below the send reads it, so callers that never name an outlet resolve exactly as
// before.
//
// Email and SMS: an outlet uses its own account when it saved one, else the business's, else the
// platform's (owner, 27 December 2026). WhatsApp: the same for a branch, but an outlet that sends
// as itself never borrows the business's number, since that number is what the customer sees.

type outletScopeKey struct{}

// OutletScope is the outlet a send is for. OwnSender is true when the outlet's brand sends as
// itself (auth's sender mode "own"): the business's WhatsApp number is then never used for it.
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

// scope is the settings scope of a send for tenantID on channel with the outlet ctx carries.
func scope(ctx context.Context, tenantID, channel string) pcfg.Scope {
	o := OutletFrom(ctx)
	return pcfg.Scope{TenantID: tenantID, OutletID: o.ID, OwnSender: o.OwnSender && channel == "whatsapp"}
}

// accountKey is the setting that makes a scope's rows an account of its own.
func accountKey(channel, provider string) string {
	if channel == "whatsapp" {
		return "phone_number_id"
	}
	return SharedAccounts[channel+"/"+provider].AccountKey
}

// ownSettings is the account a send's scope brings itself, taken as one unit like every account
// in provider_scope.go: the outlet's rows when they hold an account, else the business's rows with
// the outlet's own sender values (address, reply-to, sender ID) on top. Credentials are never mixed
// between the two. An outlet that sends as itself (OwnSender) gets its own rows or nothing.
func (m *Manager) ownSettings(ctx context.Context, s pcfg.Scope, channel, provider string) (pcfg.Settings, error) {
	if s.TenantID == "" {
		return pcfg.Settings{}, nil
	}
	var outlet pcfg.Settings
	if s.OutletID != "" {
		var err error
		outlet, err = m.outletSettings(ctx, s.TenantID, s.OutletID, channel, provider)
		if err != nil || s.OwnSender || holdsAccount(outlet, channel, provider) {
			return nonNilSettings(outlet), err
		}
	}
	own, err := pcfg.LoadTenantOnlyProviderSettings(ctx, m.dbCfg, s.TenantID, m.env, channel, provider, m.decryptionKey)
	own = nonNilSettings(own)
	for _, k := range SharedAccounts[channel+"/"+provider].Presentation {
		if v := strings.TrimSpace(outlet[k]); v != "" {
			own[k] = v
		}
	}
	return own, err
}

// outletSettings are the rows saved for the outlet itself, never the business's.
func (m *Manager) outletSettings(ctx context.Context, tenantID, outletID, channel, provider string) (pcfg.Settings, error) {
	only := pcfg.Scope{TenantID: tenantID, OutletID: outletID, OwnSender: true}
	return pcfg.LoadScopedProviderSettings(ctx, m.dbCfg, only, m.env, channel, provider, m.decryptionKey, false)
}

func holdsAccount(s pcfg.Settings, channel, provider string) bool {
	return strings.TrimSpace(s[accountKey(channel, provider)]) != ""
}

// OutletHasAccount reports whether the outlet ctx carries saved an account of its own with the
// provider a send on channel uses. named is the provider the caller asks for, "" for the one in force.
func (m *Manager) OutletHasAccount(ctx context.Context, tenantID, channel, named string) bool {
	id := OutletFrom(ctx).ID
	order := m.providerOrder(ctx, tenantID, channel, named)
	if id == "" || tenantID == "" || len(order) == 0 {
		return false
	}
	s, err := m.outletSettings(ctx, tenantID, id, channel, order[0])
	return err == nil && holdsAccount(s, channel, order[0])
}

// channelProviders are the providers of a channel in the order they are tried when nobody chose one.
var channelProviders = map[string][]string{
	"email": {"smtp", "brevo"},
	"sms":   {"africastalking"},
}

// preferredKey marks the provider a business or outlet picked in Settings > Providers.
const preferredKey = "_preferred"

// providerOrder is the order a channel's providers are tried in for tenantID and the outlet ctx
// carries: the one the message names, the outlet's (its choice, then any it saved an account for),
// the business's in the same way, then the channel's default order. Until 27 December 2026 the
// choice was ignored, so a business that picked Brevo kept sending through SMTP.
func (m *Manager) providerOrder(ctx context.Context, tenantID, channel, named string) []string {
	known := channelProviders[channel]
	var order []string
	if named = strings.ToLower(strings.TrimSpace(named)); slices.Contains(known, named) {
		order = append(order, named)
	}
	add := func(load func(provider string) (pcfg.Settings, error)) {
		var held []string
		for _, p := range known {
			s, err := load(p)
			if err != nil {
				continue
			}
			if s[preferredKey] != "" {
				order = append(order, p)
			}
			if holdsAccount(s, channel, p) {
				held = append(held, p)
			}
		}
		order = append(order, held...)
	}
	if tenantID != "" {
		if id := OutletFrom(ctx).ID; id != "" {
			add(func(p string) (pcfg.Settings, error) { return m.outletSettings(ctx, tenantID, id, channel, p) })
		}
		add(func(p string) (pcfg.Settings, error) {
			return pcfg.LoadTenantOnlyProviderSettings(ctx, m.dbCfg, tenantID, m.env, channel, p, m.decryptionKey)
		})
	}
	return dedup(append(order, known...))
}

func nonNilSettings(s pcfg.Settings) pcfg.Settings {
	if s == nil {
		return pcfg.Settings{}
	}
	return s
}
