package config

import (
	"context"
	"testing"

	"github.com/bengobox/notifications-api/internal/ent"
	"github.com/bengobox/notifications-api/internal/testdb"
)

type seedRow struct {
	tenant, outlet, channel, provider, key, value string
	managed                                       bool
}

func seedSettings(t *testing.T, client *ent.Client, rows []seedRow) {
	t.Helper()
	for _, r := range rows {
		_, err := client.ProviderSetting.Create().
			SetTenantID(r.tenant).
			SetOutletID(r.outlet).
			SetChannel(r.channel).
			SetProvider(r.provider).
			SetProviderType(r.channel).
			SetProviderName(r.provider).
			SetKey(r.key).
			SetValue(r.value).
			SetIsPlatform(r.tenant == "platform").
			SetIsPlatformManaged(r.managed).
			Save(context.Background())
		if err != nil {
			t.Fatalf("seed %+v: %v", r, err)
		}
	}
}

const (
	loft      = "tenant-urban-loft"
	nookMain  = "outlet-nook-main"
	loftShop  = "outlet-loft-shop"
	emptyShop = "outlet-without-rows"
)

func mergedShape(t *testing.T) *ent.Client {
	t.Helper()
	db := testdb.Open(t)
	seedSettings(t, db.Client, []seedRow{
		{tenant: "platform", channel: "email", provider: "smtp", key: "host", value: "smtp.platform.test"},
		{tenant: "platform", channel: "email", provider: "smtp", key: "from", value: "no-reply@platform.test"},
		{tenant: "platform", channel: "email", provider: "smtp", key: "port", value: "2525", managed: true},
		{tenant: loft, channel: "email", provider: "smtp", key: "host", value: "smtp.loft.test"},
		{tenant: loft, channel: "email", provider: "smtp", key: "from", value: "hello@loft.test"},
		{tenant: loft, outlet: nookMain, channel: "email", provider: "smtp", key: "from", value: "hello@nook.test"},
		{tenant: loft, outlet: loftShop, channel: "email", provider: "smtp", key: "from", value: "shop@loft.test"},
		{tenant: loft, channel: "whatsapp", provider: "meta_cloud", key: "phone_number_id", value: "loft-number"},
	})
	return db.Client
}

func load(t *testing.T, client *ent.Client, s Scope, channel, provider string, platformTiers bool) Settings {
	t.Helper()
	out, err := querySettings(context.Background(), client, s, "production", channel, provider, nil, platformTiers)
	if err != nil {
		t.Fatalf("query %+v: %v", s, err)
	}
	return out
}

func TestScopedOutletBeatsTenant(t *testing.T) {
	client := mergedShape(t)
	got := load(t, client, Scope{TenantID: loft, OutletID: nookMain}, "email", "smtp", true)
	want := Settings{"host": "smtp.loft.test", "from": "hello@nook.test", "port": "2525"}
	assertSettings(t, got, want)
}

func TestScopedOwnSenderSkipsTenant(t *testing.T) {
	client := mergedShape(t)
	got := load(t, client, Scope{TenantID: loft, OutletID: nookMain, OwnSender: true}, "email", "smtp", true)
	want := Settings{"host": "smtp.platform.test", "from": "hello@nook.test", "port": "2525"}
	assertSettings(t, got, want)

	got = load(t, client, Scope{TenantID: loft, OutletID: emptyShop, OwnSender: true}, "email", "smtp", true)
	want = Settings{"host": "smtp.platform.test", "from": "no-reply@platform.test", "port": "2525"}
	assertSettings(t, got, want)
}

func TestScopedOwnSenderWithoutPlatformTiersIsEmpty(t *testing.T) {
	client := mergedShape(t)
	got := load(t, client, Scope{TenantID: loft, OutletID: emptyShop, OwnSender: true}, "whatsapp", "meta_cloud", false)
	assertSettings(t, got, Settings{})

	got = load(t, client, Scope{TenantID: loft, OutletID: emptyShop}, "whatsapp", "meta_cloud", false)
	assertSettings(t, got, Settings{"phone_number_id": "loft-number"})
}

func TestScopedWithoutOutletReadsOnlyTenantRows(t *testing.T) {
	client := mergedShape(t)
	got := load(t, client, Scope{TenantID: loft}, "email", "smtp", false)
	assertSettings(t, got, Settings{"host": "smtp.loft.test", "from": "hello@loft.test"})

	// OwnSender without an outlet changes nothing.
	got = load(t, client, Scope{TenantID: loft, OwnSender: true}, "email", "smtp", true)
	assertSettings(t, got, Settings{"host": "smtp.loft.test", "from": "hello@loft.test", "port": "2525"})
}

func TestScopedNeverReadsAnotherOutlet(t *testing.T) {
	client := mergedShape(t)
	got := load(t, client, Scope{TenantID: loft, OutletID: loftShop}, "email", "smtp", false)
	assertSettings(t, got, Settings{"host": "smtp.loft.test", "from": "shop@loft.test"})
}

func TestOutletRowSharesKeyWithTenantRow(t *testing.T) {
	// The unique index includes outlet_id: an outlet may save the same key as its tenant, but
	// not twice for one outlet.
	client := mergedShape(t)
	err := client.ProviderSetting.Create().
		SetTenantID(loft).SetOutletID(nookMain).
		SetChannel("email").SetProvider("smtp").SetProviderType("email").SetProviderName("smtp").
		SetKey("from").SetValue("again@nook.test").
		Exec(context.Background())
	if err == nil {
		t.Fatal("second from for the same outlet saved, want a unique violation")
	}
}

func assertSettings(t *testing.T, got, want Settings) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}
