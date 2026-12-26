package profile

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	cache "github.com/Bengo-Hub/cache"
	"github.com/google/uuid"

	"github.com/bengobox/notifications-api/internal/ent"
	enttenant "github.com/bengobox/notifications-api/internal/ent/tenant"
	"github.com/bengobox/notifications-api/internal/providers"
)

// OutletBrandFunc reads the effective brand of one outlet of a tenant. An outlet the tenant does
// not have is an error.
type OutletBrandFunc func(ctx context.Context, tenantID, outletID string) (cache.OutletBranding, error)

// tenantSlug is the tenant's slug from the local projection; a value that is not an ID is taken
// as the slug itself.
func tenantSlug(ctx context.Context, client *ent.Client, tenantID string) (string, error) {
	slug := strings.TrimSpace(tenantID)
	if id, err := uuid.Parse(slug); err == nil {
		if client == nil {
			return "", errors.New("no tenant lookup")
		}
		t, err := client.Tenant.Query().Where(enttenant.IDEQ(id)).Only(ctx)
		if err != nil {
			return "", fmt.Errorf("tenant %s not found: %w", tenantID, err)
		}
		slug = t.Slug
	}
	if slug == "" {
		return "", errors.New("tenant has no slug")
	}
	return slug, nil
}

// AuthAPIOutletBrand reads an outlet's brand and sender mode from auth-api's outlet list through
// the shared cache, as the worker does for a message to that outlet.
func AuthAPIOutletBrand(client *ent.Client, aside *cache.Aside, authURL string, ttl time.Duration) OutletBrandFunc {
	return func(ctx context.Context, tenantID, outletID string) (cache.OutletBranding, error) {
		if strings.TrimSpace(authURL) == "" {
			return cache.OutletBranding{}, errors.New("auth-api is not configured")
		}
		slug, err := tenantSlug(ctx, client, tenantID)
		if err != nil {
			return cache.OutletBranding{}, err
		}
		return cache.GetOutletBranding(ctx, aside, authURL, slug, outletID, ttl)
	}
}

// AuthAPIBranding reads a tenant's branding the way the worker's email templates do: the local
// tenant projection gives the slug, and auth-api's tenant record (cached in Redis through the
// shared cache library, fetched on a miss) gives the name, logo, email, website and metadata.
// aside may be nil (no Redis): every call then fetches from auth-api. When ctx carries an outlet
// the branding is that outlet's (brandingForOutlet).
func AuthAPIBranding(client *ent.Client, aside *cache.Aside, authURL string, outlet OutletBrandFunc) BrandingFunc {
	return func(ctx context.Context, tenantID string) (Branding, error) {
		if client == nil || strings.TrimSpace(authURL) == "" {
			return Branding{}, errors.New("auth-api is not configured")
		}
		slug, err := tenantSlug(ctx, client, tenantID)
		if err != nil {
			return Branding{}, err
		}
		details, err := cache.GetTenantDetails(ctx, aside, authURL, slug, cache.DefaultTenantTTL)
		if err != nil {
			return Branding{}, err
		}
		b := brandingFromDetails(details)
		id := providers.OutletFrom(ctx).ID
		if id == "" {
			return b, nil
		}
		if outlet == nil {
			return Branding{}, errors.New("outlets are not configured")
		}
		o, err := outlet(ctx, tenantID, id)
		if err != nil {
			return Branding{}, err
		}
		return brandingForOutlet(b, o), nil
	}
}

// brandingForOutlet is an outlet's own branding. A branch shows its business's details under its
// own name. An outlet that sends as itself shows only what is its own: auth fills the gaps in its
// brand with the business's values, and those would put another business's logo, email or website
// on its WhatsApp number.
func brandingForOutlet(business Branding, o cache.OutletBranding) Branding {
	out := Branding{
		Name:    strings.TrimSpace(o.Name),
		Email:   strings.TrimSpace(o.Email),
		Website: strings.TrimSpace(o.Website),
		LogoURL: strings.TrimSpace(o.LogoURL),
	}
	if !o.Own() {
		out.About, out.Description, out.Address = business.About, business.Description, business.Address
		return out
	}
	for _, f := range []struct {
		own    *string
		shared string
	}{{&out.Email, business.Email}, {&out.Website, business.Website}, {&out.LogoURL, business.LogoURL}} {
		if strings.EqualFold(strings.TrimRight(*f.own, "/"), strings.TrimRight(f.shared, "/")) {
			*f.own = ""
		}
	}
	return out
}

// brandingFromDetails maps auth-api's tenant record. The tagline is what auth-ui's branding page
// saves as metadata "tagline"; description and address are read from metadata when present
// (auth-api has no dedicated fields for them).
func brandingFromDetails(d cache.TenantDetails) Branding {
	meta := func(k string) string {
		v, _ := d.Metadata[k].(string)
		return strings.TrimSpace(v)
	}
	return Branding{
		Name:        strings.TrimSpace(d.Name),
		About:       meta("tagline"),
		Description: meta("description"),
		Address:     meta("address"),
		Email:       strings.TrimSpace(d.ContactEmail),
		Website:     strings.TrimSpace(d.Website),
		LogoURL:     strings.TrimSpace(d.LogoURL),
	}
}
