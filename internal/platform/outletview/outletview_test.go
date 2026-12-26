package outletview_test

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/bengobox/notifications-api/internal/platform/outletview"
	"github.com/bengobox/notifications-api/internal/testdb"
)

// An outlet with its own number holds that number's conversations; the other outlet holds the rest.
func TestConversationsFollowTheOutletNumber(t *testing.T) {
	db := testdb.Open(t).Client
	outletview.Register(db)
	ctx := context.Background()
	tenant, nook, loft := uuid.New(), uuid.New().String(), uuid.New().String()
	db.ProviderSetting.Create().SetTenantID(tenant.String()).SetOutletID(nook).SetChannel("whatsapp").
		SetProvider("meta_cloud").SetProviderType("whatsapp").SetProviderName("meta_cloud").
		SetEnvironment("production").SetKey("phone_number_id").SetValue("111").SaveX(ctx)
	for i, number := range []string{"111", "222", "222"} {
		db.WhatsAppConversation.Create().SetTenantID(tenant).SetPhoneNumberID(number).
			SetCustomerWaID("25470000000" + string(rune('0'+i))).SaveX(ctx)
	}
	for name, tc := range map[string]struct {
		outlet string
		want   int
	}{"nook": {nook, 1}, "loft": {loft, 2}} {
		v, err := outletview.Load(ctx, db, tenant.String(), tc.outlet)
		if err != nil {
			t.Fatal(err)
		}
		if got := db.WhatsAppConversation.Query().CountX(outletview.With(ctx, v)); got != tc.want {
			t.Errorf("%s: got %d conversations, want %d", name, got, tc.want)
		}
	}
	if got := outletview.OfNumber(ctx, db, "111"); got != nook {
		t.Errorf("number 111 belongs to %q", got)
	}
}
