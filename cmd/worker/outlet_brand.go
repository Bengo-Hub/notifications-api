package main

import (
	"context"
	"sync"
	"time"

	cache "github.com/Bengo-Hub/cache"
	"go.uber.org/zap"

	"github.com/bengobox/notifications-api/internal/messaging"
	"github.com/bengobox/notifications-api/internal/platform/templates"
	"github.com/bengobox/notifications-api/internal/providers"
)

// A message may be for one outlet of its tenant (metadata outlet_id, or outlet_code): a business
// merged into another sends as an outlet of the business it joined. The outlet's effective brand
// comes from auth's public outlet list through the shared cache. Its sender mode decides which
// accounts send it: "inherit" uses the tenant's, "own" never does (providers/outlet_scope.go).

// outletBrands reads outlet brands and keeps the last good read of each, so an auth outage
// never turns an outlet that sends as itself back into its parent tenant's sender.
type outletBrands struct {
	cache   *cache.Aside
	authURL string
	ttl     time.Duration
	fetch   func(ctx context.Context, slug, outlet string) (cache.OutletBranding, error) // test seam

	mu   sync.Mutex
	last map[string]cache.OutletBranding
}

func newOutletBrands(c *cache.Aside, authURL string, ttl time.Duration) *outletBrands {
	return &outletBrands{cache: c, authURL: authURL, ttl: ttl, last: map[string]cache.OutletBranding{}}
}

// get returns the outlet's brand, or the last one read when auth cannot answer now. ok is false
// when neither is known: the message then goes out as its tenant's, as before outlets existed.
func (o *outletBrands) get(ctx context.Context, slug, outlet string) (cache.OutletBranding, bool, error) {
	key := cache.OutletCacheKey(slug, outlet)
	var (
		b   cache.OutletBranding
		err error
	)
	switch {
	case o.fetch != nil:
		b, err = o.fetch(ctx, slug, outlet)
	case o.cache != nil && o.authURL != "":
		b, err = cache.GetOutletBranding(ctx, o.cache, o.authURL, slug, outlet, o.ttl)
	default:
		return cache.OutletBranding{}, false, nil
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if err == nil {
		o.last[key] = b
		return b, true, nil
	}
	prev, ok := o.last[key]
	return prev, ok, err
}

type outletBrandKey struct{}

// withMessageOutlet returns ctx carrying the brand of the outlet msg names, for the renderer, and
// the outlet's provider scope, for every provider lookup of the send. ctx is unchanged when msg
// names no outlet or the outlet is unknown.
func withMessageOutlet(ctx context.Context, tr *tenantResolver, msg *messaging.Message, logg *zap.Logger) context.Context {
	ref := messaging.Outlet(msg.Metadata)
	// A platform-scope message is Codevertex's own notice, sent from the platform's accounts in its
	// brand; an outlet named on it changes neither.
	if ref == "" || tr == nil || tr.outlets == nil || msg.EffectiveSenderScope() == messaging.SenderScopePlatform {
		return ctx
	}
	t, err := tr.resolve(ctx, msg.TenantID)
	if err != nil || t.Slug == "" {
		logg.Warn("outlet brand: tenant not resolved, sending as the tenant", zap.String("tenant_id", msg.TenantID), zap.String("outlet", ref), zap.Error(err))
		return ctx
	}
	b, ok, err := tr.outlets.get(ctx, t.Slug, ref)
	if err != nil {
		logg.Warn("outlet brand not read", zap.String("tenant", t.Slug), zap.String("outlet", ref), zap.Bool("using_last_read", ok), zap.Error(err))
	}
	if !ok {
		return ctx
	}
	ctx = context.WithValue(ctx, outletBrandKey{}, b)
	return providers.WithOutlet(ctx, providers.OutletScope{ID: b.OutletID, OwnSender: b.Own()})
}

// asOutlet returns ti under the outlet's name when the outlet sends as itself, for wording written
// before the send (WhatsApp template values), which the outlet's brand cannot reach later. ti is
// returned unchanged for any other outlet, and is never modified.
func (r *tenantResolver) asOutlet(ctx context.Context, ti *tenantInfo, outlet string) *tenantInfo {
	if ti == nil || outlet == "" || r.outlets == nil || ti.Slug == "" {
		return ti
	}
	b, ok, _ := r.outlets.get(ctx, ti.Slug, outlet)
	if !ok || !b.Own() || b.Name == "" {
		return ti
	}
	out := *ti
	out.Name = b.Name
	return &out
}

// outletBrandFrom is the outlet brand withMessageOutlet put on ctx.
func outletBrandFrom(ctx context.Context) (cache.OutletBranding, bool) {
	b, ok := ctx.Value(outletBrandKey{}).(cache.OutletBranding)
	return b, ok
}

// outletTemplateBranding is the outlet's brand in the renderer's shape, its website written the
// way the tenant's is (normalizeWebsite).
func outletTemplateBranding(b cache.OutletBranding) templates.Branding {
	out := templates.FromOutlet(b)
	out.Website = normalizeWebsite(out.Website)
	return out
}
