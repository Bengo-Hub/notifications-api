package providers

import (
	"context"
	"errors"
	"testing"

	"github.com/bengobox/notifications-api/internal/config"
	"github.com/bengobox/notifications-api/internal/testdb"
)

func TestWithOutletEmptyIDLeavesContext(t *testing.T) {
	ctx := context.Background()
	if got := WithOutlet(ctx, OutletScope{ID: "  ", OwnSender: true}); got != ctx {
		t.Fatal("an empty outlet id changed the context")
	}
	if got := OutletFrom(WithOutlet(ctx, OutletScope{ID: " nook ", OwnSender: true})); got.ID != "nook" || !got.OwnSender {
		t.Fatalf("OutletFrom = %+v", got)
	}
}

func TestOutletScopeSenderRule(t *testing.T) {
	db := testdb.Open(t)
	const tenant = "tenant-outlet-scope"
	rows := []struct{ tenant, outlet, channel, provider, key, value string }{
		{"platform", "", "email", "smtp", "host", "smtp.platform.test"},
		{"platform", "", "email", "smtp", "from", "no-reply@platform.test"},
		{tenant, "", "email", "smtp", "host", "smtp.loft.test"},
		{tenant, "", "email", "smtp", "username", "loft"},
		{tenant, "", "email", "smtp", "password", "loft-secret"},
		{tenant, "", "email", "smtp", "from", "hello@loft.test"},
		{tenant, "", "email", "smtp", "reply_to", "info@loft.test"},
		{tenant, "", "whatsapp", "meta_cloud", "phone_number_id", "loft-number"},
		{tenant, "", "whatsapp", "meta_cloud", "access_token", "loft-token"},
		{tenant, "outlet-with-own-from", "email", "smtp", "from", "hello@nook.test"},
	}
	for _, r := range rows {
		if err := db.Client.ProviderSetting.Create().
			SetTenantID(r.tenant).SetOutletID(r.outlet).
			SetChannel(r.channel).SetProvider(r.provider).SetProviderType(r.channel).SetProviderName(r.provider).
			SetKey(r.key).SetValue(r.value).SetIsPlatform(r.tenant == "platform").
			Exec(context.Background()); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	m := NewManager(nil, config.PostgresConfig{URL: db.DSN}, config.ProviderConfig{}, nil, "production", "platform-tenant-id")
	plain := context.Background()
	own := WithOutlet(plain, OutletScope{ID: "outlet-nook", OwnSender: true})
	inherit := WithOutlet(plain, OutletScope{ID: "outlet-inherits"})
	ownWithFrom := WithOutlet(plain, OutletScope{ID: "outlet-with-own-from", OwnSender: true})

	smtp := func(ctx context.Context) smtpAccount {
		tenantOwn, platform, merged := m.scopedSettings(ctx, tenant, "email", "smtp")
		return resolveSMTP(tenantOwn, platform, merged, smtpAccount{}, false)
	}

	// No outlet: the tenant's own account, as before.
	if a := smtp(plain); a.Host != "smtp.loft.test" || !a.Own || a.From != "hello@loft.test" {
		t.Fatalf("tenant send = %+v", a)
	}
	// An outlet that inherits and saved nothing sends exactly like its tenant.
	if a := smtp(inherit); a.Host != "smtp.loft.test" || a.Username != "loft" || a.From != "hello@loft.test" {
		t.Fatalf("inheriting outlet = %+v", a)
	}
	// An outlet that sends as itself never gets the tenant's server, login or address.
	if a := smtp(own); a.Host != "smtp.platform.test" || a.Own || a.Username != "" || a.Password != "" || a.From != "no-reply@platform.test" {
		t.Fatalf("own outlet = %+v", a)
	}
	// Its own address rides on the platform server.
	if a := smtp(ownWithFrom); a.Host != "smtp.platform.test" || a.From != "hello@nook.test" || a.Username != "" {
		t.Fatalf("own outlet with its own from = %+v", a)
	}

	if got := m.EmailReplyTo(plain, tenant); got != "info@loft.test" {
		t.Fatalf("tenant reply-to = %q", got)
	}
	if got := m.EmailReplyTo(own, tenant); got != "" {
		t.Fatalf("own outlet reply-to = %q, want none", got)
	}

	if s, err := m.loadTenantOnlyWhatsApp(own, tenant); err != nil || len(s) != 0 {
		t.Fatalf("own outlet whatsapp = %v, %v; want no number", s, err)
	}
	if s, err := m.loadTenantOnlyWhatsApp(inherit, tenant); err != nil || s["phone_number_id"] != "loft-number" {
		t.Fatalf("inheriting outlet whatsapp = %v, %v", s, err)
	}
}

// The profile, the templates and the cost report read an outlet's own number, never its tenant's,
// and an outlet without one says so.
func TestOutletNumberCredentials(t *testing.T) {
	db := testdb.Open(t)
	const tenant = "tenant-outlet-numbers"
	for _, r := range []struct{ outlet, key, value string }{
		{"", "phone_number_id", "loft-number"}, {"", "waba_id", "loft-waba"}, {"", "access_token", "loft-token"},
		{"nook", "phone_number_id", "nook-number"}, {"nook", "waba_id", "nook-waba"}, {"nook", "access_token", "nook-token"},
	} {
		if err := db.Client.ProviderSetting.Create().
			SetTenantID(tenant).SetOutletID(r.outlet).
			SetChannel("whatsapp").SetProvider("meta_cloud").SetProviderType("whatsapp").SetProviderName("meta_cloud").
			SetKey(r.key).SetValue(r.value).Exec(context.Background()); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	m := NewManager(nil, config.PostgresConfig{URL: db.DSN}, config.ProviderConfig{}, nil, "production", "platform-tenant-id")
	plain := context.Background()
	at := func(id string) context.Context { return WithOutlet(plain, OutletScope{ID: id, OwnSender: true}) }

	for _, c := range []struct {
		ctx          context.Context
		number, waba string
	}{{plain, "loft-number", "loft-waba"}, {at("nook"), "nook-number", "nook-waba"}, {WithoutOutlet(at("nook")), "loft-number", "loft-waba"}} {
		number, _, _, err := m.LoadTenantWhatsAppProfileCredentials(c.ctx, tenant)
		waba, _, werr := m.LoadTenantWhatsAppTemplateCredentials(c.ctx, tenant)
		if err != nil || werr != nil || number != c.number || waba != c.waba {
			t.Errorf("outlet %q got %s/%s (%v, %v), want %s/%s", OutletFrom(c.ctx).ID, number, waba, err, werr, c.number, c.waba)
		}
	}
	if _, _, _, err := m.LoadTenantWhatsAppProfileCredentials(at("other"), tenant); !errors.Is(err, ErrNoOutletNumber) {
		t.Errorf("profile of an outlet with no number: %v", err)
	}
	if _, _, err := m.LoadTenantWhatsAppTemplateCredentials(at("other"), tenant); !errors.Is(err, ErrNoOutletNumber) {
		t.Errorf("templates of an outlet with no number: %v", err)
	}

	accounts, err := m.WhatsAppCostAccounts(plain)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, a := range accounts {
		got[a.PhoneNumberID] = a.TenantID + "/" + a.WABAID
	}
	if len(got) != 2 || got["loft-number"] != tenant+"/loft-waba" || got["nook-number"] != tenant+"/nook-waba" {
		t.Errorf("cost accounts = %v", got)
	}
}
