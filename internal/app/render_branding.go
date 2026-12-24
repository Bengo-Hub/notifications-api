package app

import (
	"context"
	"strings"
	"time"

	cache "github.com/Bengo-Hub/cache"
	"github.com/google/uuid"

	"github.com/bengobox/notifications-api/internal/ent"
	enttenant "github.com/bengobox/notifications-api/internal/ent/tenant"
	handlers "github.com/bengobox/notifications-api/internal/http/handlers"
	platformtemplates "github.com/bengobox/notifications-api/internal/platform/templates"
)

// tenantBranding reads a tenant's branding the way the worker does before rendering an email
// (cmd/worker tenantResolver): the local projection gives the slug, auth-api's cached tenant
// record gives name, contacts, logo and colours. For an outlet, its brand from auth's outlet list
// goes over the tenant's (cmd/worker outlet_brand.go). A miss returns false and the caller's own
// brand values stay, so a render never fails on branding; an outlet that cannot be read leaves
// the tenant's branding.
func tenantBranding(client *ent.Client, aside *cache.Aside, authURL string, outletTTL time.Duration) handlers.BrandingFunc {
	return func(ctx context.Context, tenant, outlet string) (platformtemplates.Branding, bool) {
		if client == nil {
			return platformtemplates.Branding{}, false
		}
		q := client.Tenant.Query()
		if id, err := uuid.Parse(tenant); err == nil {
			q = q.Where(enttenant.IDEQ(id))
		} else {
			q = q.Where(enttenant.SlugEQ(tenant))
		}
		t, err := q.Only(ctx)
		if err != nil || t.Slug == "" {
			return platformtemplates.Branding{}, false
		}
		if aside == nil || strings.TrimSpace(authURL) == "" {
			return platformtemplates.Branding{Name: t.Name}, true
		}
		out := platformtemplates.Branding{Name: t.Name}
		if details, err := cache.GetTenantDetails(ctx, aside, authURL, t.Slug, cache.DefaultTenantTTL); err == nil {
			b := cache.GetTenantBranding(details)
			out = platformtemplates.Branding{
				Name: t.Name, Email: details.ContactEmail, Phone: details.ContactPhone, Website: details.Website,
				LogoURL: b.LogoURL, PrimaryColor: b.PrimaryColor, SecondaryColor: b.SecondaryColor,
			}
		}
		if outlet != "" {
			if o, err := cache.GetOutletBranding(ctx, aside, authURL, t.Slug, outlet, outletTTL); err == nil {
				out = out.Over(platformtemplates.FromOutlet(o))
			}
		}
		return out, true
	}
}
