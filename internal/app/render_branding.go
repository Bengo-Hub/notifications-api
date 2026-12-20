package app

import (
	"context"
	"strings"

	cache "github.com/Bengo-Hub/cache"
	"github.com/google/uuid"

	"github.com/bengobox/notifications-api/internal/ent"
	enttenant "github.com/bengobox/notifications-api/internal/ent/tenant"
	handlers "github.com/bengobox/notifications-api/internal/http/handlers"
	platformtemplates "github.com/bengobox/notifications-api/internal/platform/templates"
)

// tenantBranding reads a tenant's branding the way the worker does before rendering an email
// (cmd/worker tenantResolver): the local projection gives the slug, auth-api's cached tenant
// record gives name, contacts, logo and colours. A miss returns false and the caller's own brand
// values stay, so a render never fails on branding.
func tenantBranding(client *ent.Client, aside *cache.Aside, authURL string) handlers.BrandingFunc {
	return func(ctx context.Context, tenant string) (platformtemplates.Branding, bool) {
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
		details, err := cache.GetTenantDetails(ctx, aside, authURL, t.Slug, cache.DefaultTenantTTL)
		if err != nil {
			return platformtemplates.Branding{Name: t.Name}, true
		}
		b := cache.GetTenantBranding(details)
		return platformtemplates.Branding{
			Name: t.Name, Email: details.ContactEmail, Phone: details.ContactPhone, Website: details.Website,
			LogoURL: b.LogoURL, PrimaryColor: b.PrimaryColor, SecondaryColor: b.SecondaryColor,
		}, true
	}
}
