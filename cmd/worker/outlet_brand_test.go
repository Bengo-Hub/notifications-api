package main

import (
	"context"
	"errors"
	"testing"

	cache "github.com/Bengo-Hub/cache"
	"go.uber.org/zap"

	"github.com/bengobox/notifications-api/internal/messaging"
	"github.com/bengobox/notifications-api/internal/platform/templates"
	"github.com/bengobox/notifications-api/internal/providers"
	"github.com/bengobox/notifications-api/internal/testdb"
)

func TestMessageOutlet(t *testing.T) {
	cases := []struct {
		meta map[string]any
		want string
	}{
		{nil, ""},
		{map[string]any{"outlet_id": " o-1 "}, "o-1"},
		{map[string]any{"outlet_code": "NOOK"}, "NOOK"},
		{map[string]any{"outlet_id": "o-1", "outlet_code": "NOOK"}, "o-1"},
		{map[string]any{"outlet_id": 7}, ""},
	}
	for _, c := range cases {
		if got := messageOutlet(&messaging.Message{Metadata: c.meta}); got != c.want {
			t.Errorf("messageOutlet(%v) = %q, want %q", c.meta, got, c.want)
		}
	}
}

func TestOutletBrandsKeepsLastRead(t *testing.T) {
	down := errors.New("auth unreachable")
	var answer error
	o := newOutletBrands(nil, "", 0)
	o.fetch = func(context.Context, string, string) (cache.OutletBranding, error) {
		if answer != nil {
			return cache.OutletBranding{}, answer
		}
		return cache.OutletBranding{OutletID: "o-1", Name: "The Nook", Sender: cache.OutletSenderOwn}, nil
	}
	ctx := context.Background()
	if b, ok, err := o.get(ctx, "urban-loft", "o-1"); err != nil || !ok || !b.Own() {
		t.Fatalf("first read = %+v, %v, %v", b, ok, err)
	}
	answer = down
	b, ok, err := o.get(ctx, "urban-loft", "O-1")
	if !errors.Is(err, down) || !ok || b.Name != "The Nook" || !b.Own() {
		t.Fatalf("read during an outage = %+v, %v, %v; want the last read, still own", b, ok, err)
	}
	if _, ok, _ := o.get(ctx, "urban-loft", "never-read"); ok {
		t.Fatal("an outlet never read came back known during an outage")
	}
}

func TestOutletBrandOverTenantBrand(t *testing.T) {
	data := map[string]any{}
	templates.ApplyBranding(data, templates.Branding{Name: "Urban Loft", LogoURL: "https://cdn.test/loft.png", Phone: "+254700000001", PrimaryColor: "#111111"})
	templates.ApplyBranding(data, outletTemplateBranding(cache.OutletBranding{Name: "The Nook", LogoURL: "https://cdn.test/nook.png", Website: "thenook.test"}))
	want := map[string]string{
		"brand_name":          "The Nook",
		"brand_logo_url":      "https://cdn.test/nook.png",
		"brand_website":       "https://thenook.test",
		"brand_phone":         "+254700000001",
		"brand_primary_color": "#111111",
	}
	for k, v := range want {
		if data[k] != v {
			t.Errorf("%s = %v, want %q", k, data[k], v)
		}
	}
}

func TestWithMessageOutlet(t *testing.T) {
	db := testdb.Open(t)
	ctx := context.Background()
	tenant, err := db.Client.Tenant.Create().SetName("Urban Loft").SetSlug("urban-loft").Save(ctx)
	if err != nil {
		t.Fatal(err)
	}
	tr := newTenantResolver(db.Client, nil, "")
	tr.outlets = newOutletBrands(nil, "", 0)
	tr.outlets.fetch = func(_ context.Context, slug, outlet string) (cache.OutletBranding, error) {
		if slug != "urban-loft" || outlet != "NOOK" {
			return cache.OutletBranding{}, errors.New("no such outlet")
		}
		return cache.OutletBranding{OutletID: "o-nook", Code: "NOOK", Name: "The Nook", Sender: cache.OutletSenderOwn}, nil
	}
	log := zap.NewNop()

	msg := &messaging.Message{TenantID: tenant.ID.String(), Metadata: map[string]any{"outlet_code": "NOOK"}}
	got := withMessageOutlet(ctx, tr, msg, log)
	if b, ok := outletBrandFrom(got); !ok || b.Name != "The Nook" {
		t.Fatalf("brand on ctx = %+v, %v", b, ok)
	}
	if s := providers.OutletFrom(got); s.ID != "o-nook" || !s.OwnSender {
		t.Fatalf("provider scope = %+v, want o-nook sending as itself", s)
	}

	for name, m := range map[string]*messaging.Message{
		"no outlet":      {TenantID: tenant.ID.String()},
		"unknown outlet": {TenantID: tenant.ID.String(), Metadata: map[string]any{"outlet_code": "GONE"}},
		"platform scope": {TenantID: tenant.ID.String(), SenderScope: messaging.SenderScopePlatform, Metadata: map[string]any{"outlet_code": "NOOK"}},
	} {
		if got := withMessageOutlet(ctx, tr, m, log); got != ctx {
			t.Errorf("%s: ctx changed, want the tenant's send unchanged", name)
		}
	}
}
