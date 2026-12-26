// Package outletview keeps each outlet's messages apart. A signed-in request made while an outlet
// is picked (or by someone limited to outlets) sees that outlet's WhatsApp conversations, delivery
// log and broadcasts only, and a broadcast it creates is tagged with the outlet.
//
// An outlet with a WhatsApp number of its own holds that number's conversations and its tagged
// records only. An outlet without one shares the business's number, so it also sees what names no
// outlet. Workers and service calls carry no scope and see the whole business.
package outletview

import (
	"context"
	"net/http"
	"strings"

	entsql "entgo.io/ent/dialect/sql"
	"entgo.io/ent/dialect/sql/sqljson"
	authclient "github.com/Bengo-Hub/shared-auth-client"
	httpware "github.com/Bengo-Hub/httpware"
	"github.com/google/uuid"

	"github.com/bengobox/notifications-api/internal/ent"
	"github.com/bengobox/notifications-api/internal/ent/providersetting"
	"github.com/bengobox/notifications-api/internal/ent/whatsappconversation"
)

// Key is the metadata key naming a record's outlet (the same one a send and a merge use).
const Key = "outlet_id"

type viewKey struct{}
type writeKey struct{}

// View is what a scoped read holds. Numbers are the outlet's own WhatsApp phone number IDs and
// Others the numbers of the tenant's other outlets.
type View struct {
	Outlet  string
	Numbers []string
	Others  []string
}

// With narrows reads made with ctx to v.
func With(ctx context.Context, v View) context.Context {
	return context.WithValue(ctx, viewKey{}, v)
}

// Scope is the outlet reads are narrowed to, or "".
func Scope(ctx context.Context) string {
	v, _ := ctx.Value(viewKey{}).(View)
	return v.Outlet
}

// Creating is the outlet records created with ctx belong to, or "".
func Creating(ctx context.Context) string {
	s, _ := ctx.Value(writeKey{}).(string)
	return s
}

// Load builds outlet's view of tenantID from the WhatsApp numbers saved for its outlets.
func Load(ctx context.Context, db *ent.Client, tenantID, outlet string) (View, error) {
	rows, err := db.ProviderSetting.Query().Where(
		providersetting.TenantID(tenantID),
		providersetting.OutletIDNEQ(""),
		providersetting.ProviderType("whatsapp"),
		providersetting.Key("phone_number_id"),
	).All(ctx)
	v := View{Outlet: outlet}
	if err != nil {
		return v, err
	}
	for _, r := range rows {
		if r.OutletID == outlet {
			v.Numbers = append(v.Numbers, r.Value)
		} else {
			v.Others = append(v.Others, r.Value)
		}
	}
	return v, nil
}

// Picked is the outlet the request is for: the outlet_id query or X-Outlet-ID header, held to the
// outlets the caller is limited to. restricted reports such a caller.
func Picked(r *http.Request) (outlet string, restricted bool) {
	outlet = strings.TrimSpace(r.URL.Query().Get("outlet_id"))
	if outlet == "" {
		outlet = strings.TrimSpace(r.Header.Get("X-Outlet-ID"))
	}
	if claims, ok := authclient.ClaimsFromContext(r.Context()); ok && claims != nil && claims.OutletRestricted() {
		restricted = true
		if outlet == "" || !claims.AllowsOutlet(outlet) {
			outlet = claims.RestrictedHomeOutlet()
		}
	}
	if id, err := uuid.Parse(outlet); err != nil || id == uuid.Nil {
		return "", restricted
	}
	return outlet, restricted
}

// Middleware scopes GET requests, and every request of a limited caller, to the outlet picked, and
// records the outlet for what the request creates. Mount it after the tenant is resolved.
func Middleware(db *ent.Client) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			outlet, restricted := Picked(r)
			if outlet == "" {
				next.ServeHTTP(w, r)
				return
			}
			ctx := context.WithValue(r.Context(), writeKey{}, outlet)
			if r.Method == http.MethodGet || restricted {
				tenantID := r.Header.Get("X-Tenant-ID")
				if tenantID == "" || !httpware.IsPlatformOwner(ctx) {
					tenantID = httpware.GetTenantID(ctx)
				}
				v, err := Load(ctx, db, tenantID, outlet)
				if err != nil {
					http.Error(w, `{"error":"could not load the outlet"}`, http.StatusInternalServerError)
					return
				}
				ctx = With(ctx, v)
			}
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

func metadata(v View) func(*entsql.Selector) {
	return func(s *entsql.Selector) {
		col := s.C("metadata")
		tagged := sqljson.ValueEQ(col, v.Outlet, sqljson.Path(Key))
		if len(v.Numbers) > 0 {
			s.Where(tagged)
			return
		}
		s.Where(entsql.Or(tagged, entsql.IsNull(col), entsql.Not(sqljson.HasKey(col, sqljson.Path(Key)))))
	}
}

// Register adds the read scope to an ent client.
func Register(client *ent.Client) {
	client.Intercept(ent.InterceptFunc(func(next ent.Querier) ent.Querier {
		return ent.QuerierFunc(func(ctx context.Context, q ent.Query) (ent.Value, error) {
			if v, ok := ctx.Value(viewKey{}).(View); ok {
				switch query := q.(type) {
				case *ent.DeliveryLogQuery:
					query.Where(metadata(v))
				case *ent.BroadcastQuery:
					query.Where(metadata(v))
				case *ent.WhatsAppConversationQuery:
					if len(v.Numbers) > 0 {
						query.Where(whatsappconversation.PhoneNumberIDIn(v.Numbers...))
					} else if len(v.Others) > 0 {
						query.Where(whatsappconversation.PhoneNumberIDNotIn(v.Others...))
					}
				}
			}
			return next.Query(ctx, q)
		})
	}))
}

// OfNumber is the outlet the WhatsApp number phoneNumberID is saved for, "" when it is the
// business's own or unknown.
func OfNumber(ctx context.Context, db *ent.Client, phoneNumberID string) string {
	if db == nil || phoneNumberID == "" {
		return ""
	}
	row, err := db.ProviderSetting.Query().Where(
		providersetting.OutletIDNEQ(""),
		providersetting.ProviderType("whatsapp"),
		providersetting.Key("phone_number_id"),
		providersetting.Value(phoneNumberID),
	).First(ctx)
	if err != nil {
		return ""
	}
	return row.OutletID
}
