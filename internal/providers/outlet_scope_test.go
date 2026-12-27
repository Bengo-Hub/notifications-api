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
		{tenant, "outlet-with-own-from", "email", "smtp", "_preferred", "smtp"},
		{tenant, "outlet-with-own-from", "whatsapp", "meta_cloud", "api_version", "v25.0"},
		{tenant, "outlet-own-account", "email", "smtp", "host", "smtp.nook.test"},
		{tenant, "outlet-own-account", "email", "smtp", "username", "nook"},
		{"platform", "", "sms", "africastalking", "api_key", "platform-key"},
		{"platform", "", "sms", "africastalking", "username", "platform-user"},
		{tenant, "", "sms", "africastalking", "from", "LOFT"},
		{tenant, "outlet-own-account", "sms", "africastalking", "api_key", "nook-key"},
		{tenant, "outlet-own-account", "sms", "africastalking", "username", "nook-user"},
		{tenant, "outlet-own-account", "sms", "africastalking", "from", "NOOK"},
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
	branchWithFrom := WithOutlet(plain, OutletScope{ID: "outlet-with-own-from"})
	ownAccount := WithOutlet(plain, OutletScope{ID: "outlet-own-account", OwnSender: true})

	smtp := func(ctx context.Context) smtpAccount { return m.smtpAccount(ctx, tenant) }

	// No outlet: the tenant's own account, as before.
	if a := smtp(plain); a.Host != "smtp.loft.test" || !a.Own || a.From != "hello@loft.test" {
		t.Fatalf("tenant send = %+v", a)
	}
	// An outlet that inherits and saved nothing sends exactly like its tenant.
	if a := smtp(inherit); a.Host != "smtp.loft.test" || a.Username != "loft" || a.From != "hello@loft.test" {
		t.Fatalf("inheriting outlet = %+v", a)
	}
	// So does an outlet that sends as itself: only its WhatsApp number is never the business's.
	if a := smtp(own); a.Host != "smtp.loft.test" || !a.Own || a.Username != "loft" {
		t.Fatalf("own outlet = %+v", a)
	}
	// Its own address rides on the business's server, with the business's login.
	if a := smtp(ownWithFrom); a.Host != "smtp.loft.test" || a.From != "hello@nook.test" || a.Username != "loft" {
		t.Fatalf("own outlet with its own from = %+v", a)
	}
	// Its own account is used as a whole: the business's password never reaches its server.
	if a := smtp(ownAccount); a.Host != "smtp.nook.test" || a.Username != "nook" || a.Password != "" || a.From != "nook" {
		t.Fatalf("outlet with its own account = %+v", a)
	}

	sms := func(ctx context.Context) string {
		s, _ := m.smsAccount(ctx, tenant)
		return s["username"] + "/" + s["api_key"] + "/" + s["from"]
	}
	if got := sms(own); got != "platform-user/platform-key/LOFT" {
		t.Fatalf("sms without its own account = %q", got)
	}
	if got := sms(ownAccount); got != "nook-user/nook-key/NOOK" {
		t.Fatalf("sms with its own account = %q", got)
	}

	for _, c := range []struct {
		name, channel, provider string
		ctx                     context.Context
		want                    SenderAccount
	}{
		{"business", "email", "smtp", plain, SenderAccount{OwnerBusiness, "hello@loft.test"}},
		{"outlet without one", "email", "smtp", own, SenderAccount{OwnerBusiness, "hello@loft.test"}},
		{"outlet's own", "email", "smtp", ownAccount, SenderAccount{OwnerOutlet, "nook"}},
		{"platform's with the business's sender ID", "sms", "africastalking", own, SenderAccount{OwnerPlatform, "LOFT"}},
		{"outlet's own sms", "sms", "africastalking", ownAccount, SenderAccount{OwnerOutlet, "NOOK"}},
		{"not a shared account", "whatsapp", "meta_cloud", plain, SenderAccount{}},
	} {
		if got := m.SenderAccount(c.ctx, tenant, c.channel, c.provider); got != c.want {
			t.Errorf("sender account of %s = %+v, want %+v", c.name, got, c.want)
		}
	}

	if got := m.EmailReplyTo(plain, tenant, ""); got != "info@loft.test" {
		t.Fatalf("tenant reply-to = %q", got)
	}
	if got := m.EmailReplyTo(own, tenant, "stay@nook.test"); got != "stay@nook.test" {
		t.Fatalf("own outlet reply-to = %q, want its contact address before the business's", got)
	}
	if got := m.EmailReplyTo(inherit, tenant, ""); got != "info@loft.test" {
		t.Fatalf("branch reply-to = %q", got)
	}
	// Settings without a number do not cut a branch off from the business's number.
	if s, err := m.loadTenantOnlyWhatsApp(branchWithFrom, tenant); err != nil || s["phone_number_id"] != "loft-number" {
		t.Fatalf("branch with no number of its own = %v, %v", s, err)
	}

	if s, err := m.loadTenantOnlyWhatsApp(own, tenant); err != nil || len(s) != 0 {
		t.Fatalf("own outlet whatsapp = %v, %v; want no number", s, err)
	}
	if s, err := m.loadTenantOnlyWhatsApp(inherit, tenant); err != nil || s["phone_number_id"] != "loft-number" {
		t.Fatalf("inheriting outlet whatsapp = %v, %v", s, err)
	}
}

// Email goes out with the provider the outlet picked, then the business's pick, and an outlet's own
// Brevo account is never passed over for the business's SMTP server.
func TestProviderOrder(t *testing.T) {
	db := testdb.Open(t)
	const loft, brevoShop = "tenant-provider-order", "tenant-provider-order-brevo"
	for _, r := range []struct{ tenant, outlet, provider, key, value string }{
		{loft, "", "smtp", "_preferred", "smtp"},
		{loft, "", "smtp", "host", "smtp.loft.test"},
		{loft, "brevo-account", "brevo", "api_key", "nook-key"},
		{loft, "back-to-smtp", "brevo", "api_key", "old-key"},
		{loft, "back-to-smtp", "smtp", "_preferred", "smtp"},
		{brevoShop, "", "brevo", "_preferred", "brevo"},
		{brevoShop, "", "brevo", "api_key", "shop-key"},
	} {
		if err := db.Client.ProviderSetting.Create().
			SetTenantID(r.tenant).SetOutletID(r.outlet).
			SetChannel("email").SetProvider(r.provider).SetProviderType("email").SetProviderName(r.provider).
			SetKey(r.key).SetValue(r.value).Exec(context.Background()); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	m := NewManager(nil, config.PostgresConfig{URL: db.DSN},
		config.ProviderConfig{SMTPHost: "smtp.platform.test", SMTPPort: 465}, nil, "production", "platform-tenant-id")
	for _, c := range []struct {
		name, tenant, outlet, named string
		uses                        string
		outletAccount               bool
	}{
		{"the business", loft, "", "", "smtp", false},
		{"an outlet with nothing saved", loft, "branch", "", "smtp", false},
		{"an outlet with its own Brevo account", loft, "brevo-account", "", "brevo", true},
		{"a message naming the provider", loft, "brevo-account", "SMTP", "smtp", false},
		{"a message naming an unknown provider", loft, "brevo-account", "sendgrid", "brevo", true},
		{"an outlet that went back to SMTP", loft, "back-to-smtp", "", "smtp", false},
		{"a business that picked Brevo", brevoShop, "", "", "brevo", false},
		{"its outlet", brevoShop, "branch", "", "brevo", false},
		{"nobody", "", "", "", "smtp", false},
	} {
		ctx := WithOutlet(context.Background(), OutletScope{ID: c.outlet, OwnSender: true})
		prov, err := m.GetEmailProvider(ctx, c.tenant, c.named)
		if err != nil || prov.Name() != c.uses {
			t.Errorf("%s: sends with %s (%v), want %s", c.name, prov.Name(), err, c.uses)
		}
		if got := m.OutletHasAccount(ctx, c.tenant, "email", c.named); got != c.outletAccount {
			t.Errorf("%s: own account = %v, want %v", c.name, got, c.outletAccount)
		}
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
