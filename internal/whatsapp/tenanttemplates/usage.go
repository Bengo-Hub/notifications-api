package tenanttemplates

import (
	"context"
	"time"

	authclient "github.com/Bengo-Hub/shared-auth-client"

	"github.com/google/uuid"

	"github.com/bengobox/notifications-api/internal/ent"
	"github.com/bengobox/notifications-api/internal/ent/deliverylog"
	enttenant "github.com/bengobox/notifications-api/internal/ent/tenant"
)

// TenantKeyPrefix marks a selection key that names one tenant by its slug ("tenant:the-nook")
// rather than a service. It carries templates written for that tenant alone.
const TenantKeyPrefix = "tenant:"

// TenantSlugServices names the tenant itself, as "tenant:<slug>", so a tenant with templates of its
// own gets them on its WABA before it has sent a single message. The Nook's booking templates are
// the first (owner, 20 December 2026: "Nook-only templates"): its WhatsApp sends are refused or
// skipped until its number is linked, so its delivery logs alone may never name the_nook.
func TenantSlugServices(client *ent.Client) UsageSource {
	return func(ctx context.Context, tenantID string) ([]string, error) {
		if client == nil {
			return nil, nil
		}
		q := client.Tenant.Query()
		if id, err := uuid.Parse(tenantID); err == nil {
			q = q.Where(enttenant.ID(id))
		} else {
			q = q.Where(enttenant.Slug(tenantID))
		}
		slugs, err := q.Select(enttenant.FieldSlug).Strings(ctx)
		if err != nil {
			return nil, err
		}
		out := make([]string, 0, len(slugs))
		for _, s := range slugs {
			if s != "" {
				out = append(out, TenantKeyPrefix+s)
			}
		}
		return out, nil
	}
}

// UsageSource names the services a tenant uses (service tags, product codes or template id
// service segments); unknown names are ignored by Selection.
type UsageSource func(ctx context.Context, tenantID string) ([]string, error)

// ClaimsServices reads the active service tags and products from the caller's token, but only when
// the token belongs to tenantID: a platform owner acting for another tenant carries the platform
// tenant's own entitlements, which say nothing about that tenant.
func ClaimsServices(ctx context.Context, tenantID string) ([]string, error) {
	claims, ok := authclient.ClaimsFromContext(ctx)
	if !ok || claims == nil || claims.TenantID != tenantID {
		return nil, nil
	}
	out := make([]string, 0, len(claims.ActiveServiceTags)+len(claims.ActiveProducts))
	out = append(out, claims.ActiveServiceTags...)
	out = append(out, claims.ActiveProducts...)
	return out, nil
}

// DeliveryLogWindow is how far back DeliveryLogServices looks for a tenant's sends.
const DeliveryLogWindow = 180 * 24 * time.Hour

// DeliveryLogServices lists the services whose messages the tenant was sent within window, on any
// channel and with any outcome (a WhatsApp send skipped for want of a template still shows the
// tenant uses that service). Served by the (tenant_id, created_at) index.
func DeliveryLogServices(client *ent.Client, window time.Duration) UsageSource {
	return func(ctx context.Context, tenantID string) ([]string, error) {
		if client == nil {
			return nil, nil
		}
		ids, err := client.DeliveryLog.Query().
			Where(
				deliverylog.TenantID(tenantID),
				deliverylog.CreatedAtGTE(time.Now().Add(-window)),
			).
			Unique(true).
			Select(deliverylog.FieldTemplateID).
			Strings(ctx)
		if err != nil {
			return nil, err
		}
		seen := map[string]bool{}
		out := []string{}
		for _, id := range ids {
			if svc := ServiceFromTemplateID(id); svc != "" && !seen[svc] {
				seen[svc] = true
				out = append(out, svc)
			}
		}
		return out, nil
	}
}
