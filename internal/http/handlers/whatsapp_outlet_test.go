package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	cache "github.com/Bengo-Hub/cache"
	httpware "github.com/Bengo-Hub/httpware"
	"github.com/go-chi/chi/v5"
	"go.uber.org/zap"

	"github.com/bengobox/notifications-api/internal/ent/deliverylog"
	"github.com/bengobox/notifications-api/internal/ent/providersetting"
	"github.com/bengobox/notifications-api/internal/providers"
	"github.com/bengobox/notifications-api/internal/testdb"
	"github.com/bengobox/notifications-api/internal/whatsapp/profile"
	"github.com/bengobox/notifications-api/internal/whatsapp/tenanttemplates"
)

const (
	nookOutlet   = "510c8e2e-b96a-4349-8c0b-534cfa76c406"
	branchOutlet = "458b9299-7eba-5a76-b036-a49487043497"
	strayOutlet  = "11111111-2222-4333-8444-555555555555"
)

// fakeOutlets has one outlet that sends as itself and one branch.
func fakeOutlets(_ context.Context, _, outletID string) (cache.OutletBranding, error) {
	switch outletID {
	case nookOutlet:
		return cache.OutletBranding{OutletID: nookOutlet, Name: "The Nook", Sender: cache.OutletSenderOwn}, nil
	case branchOutlet:
		return cache.OutletBranding{OutletID: branchOutlet, Name: "Loft Busia", Sender: cache.OutletSenderInherit}, nil
	}
	return cache.OutletBranding{}, errors.New("no such outlet")
}

func outletRequest(method, path, body, outlet string) *http.Request {
	r := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	if outlet != "" {
		r.Header.Set("X-Outlet-ID", outlet)
	}
	return r.WithContext(httpware.WithTenantID(r.Context(), "t1"))
}

// With an outlet picked, every profile and template route acts on that outlet's own number and
// never on the business's.
func TestWhatsAppSettingsRoutesFollowTheOutlet(t *testing.T) {
	var got []providers.OutletScope
	stop := errors.New("stop here")
	profiles := NewWhatsAppProfileHandler(profile.New(
		func(ctx context.Context, _ string) (profile.Credentials, error) {
			got = append(got, providers.OutletFrom(ctx))
			return profile.Credentials{}, stop
		},
		func(context.Context) (string, error) { return "APP1", nil },
		func(context.Context, string) (profile.Branding, error) { return profile.Branding{}, nil },
		zap.NewNop()), zap.NewNop())
	templates := NewWhatsAppTemplates(nil, zap.NewNop(), tenanttemplates.New(
		func(ctx context.Context, _ string) (string, string, error) {
			got = append(got, providers.OutletFrom(ctx))
			return "", "", stop
		}, tenanttemplates.DefaultSelection(), zap.NewNop()))

	router := chi.NewRouter()
	open := func(next http.Handler) http.Handler { return next }
	profiles.RegisterRoutes(router, open)
	templates.RegisterTenantTemplateRoutes(router, open)

	for _, c := range []struct{ method, path, body string }{
		{http.MethodGet, "/whatsapp/profile", ""},
		{http.MethodPut, "/whatsapp/profile", `{"about":"hello"}`},
		{http.MethodPost, "/whatsapp/profile/sync-branding", ""},
		{http.MethodGet, "/whatsapp/templates", ""},
		{http.MethodPost, "/whatsapp/templates/sync", `{"dry_run":true}`},
	} {
		for _, outlet := range []string{nookOutlet, ""} {
			got = nil
			router.ServeHTTP(httptest.NewRecorder(), outletRequest(c.method, c.path, c.body, outlet))
			want := providers.OutletScope{ID: outlet, OwnSender: outlet != ""}
			if len(got) != 1 || got[0] != want {
				t.Errorf("%s %s with outlet %q used %+v, want %+v", c.method, c.path, outlet, got, want)
			}
		}
	}
}

// Reading the provider setup and changing it are separate permissions, and no route is open.
func TestTenantProviderRoutesAreGuarded(t *testing.T) {
	var asked string
	guard := func(name string) func(http.Handler) http.Handler {
		return func(http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				asked = name
				w.WriteHeader(http.StatusForbidden)
			})
		}
	}
	router := chi.NewRouter()
	new(TenantProviders).RegisterTenantProviderRoutes(router, guard("read"), guard("manage"))

	for _, c := range []struct{ method, path, want string }{
		{http.MethodGet, "/providers/available", "read"},
		{http.MethodGet, "/providers/selected", "read"},
		{http.MethodGet, "/providers/settings", "read"},
		{http.MethodPost, "/providers/select", "manage"},
		{http.MethodPost, "/providers/settings", "manage"},
		{http.MethodDelete, "/providers/settings", "manage"},
		{http.MethodPost, "/providers/test", "manage"},
	} {
		asked = ""
		w := httptest.NewRecorder()
		router.ServeHTTP(w, outletRequest(c.method, c.path, "", ""))
		if asked != c.want || w.Code != http.StatusForbidden {
			t.Errorf("%s %s: guard %q, status %d, want guard %q and 403", c.method, c.path, asked, w.Code, c.want)
		}
	}
}

// A test goes out as a real message for the outlet does.
func TestSendingOutlet(t *testing.T) {
	for _, c := range []struct {
		outlet string
		want   providers.OutletScope
		fails  bool
	}{
		{"", providers.OutletScope{}, false},
		{nookOutlet, providers.OutletScope{ID: nookOutlet, OwnSender: true}, false},
		{branchOutlet, providers.OutletScope{ID: branchOutlet}, false},
		{strayOutlet, providers.OutletScope{}, true},
	} {
		ctx, _, err := sendingOutlet(outletRequest(http.MethodPost, "/providers/test", "", c.outlet), "t1", fakeOutlets)
		if (err != nil) != c.fails || providers.OutletFrom(ctx) != c.want {
			t.Errorf("outlet %q: scope %+v err %v, want %+v (fails %v)", c.outlet, providers.OutletFrom(ctx), err, c.want, c.fails)
		}
	}
	if _, _, err := sendingOutlet(outletRequest(http.MethodPost, "/providers/test", "", nookOutlet), "t1", nil); err == nil {
		t.Error("with no outlet lookup a picked outlet must stop the test, not send from the business's number")
	}
}

func TestWhatsAppTestSender(t *testing.T) {
	for want, info := range map[string]map[string]any{
		"": {"template": "x"},
		". Sent from +1 555-918-0525 (The Nook Busia BnB)": {"from_number": "+1 555-918-0525", "from_name": "The Nook Busia BnB"},
		". Sent from +1 555-918-0525":                      {"from_number": "+1 555-918-0525", "from_name": nil},
	} {
		if got := whatsAppTestSender(info); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

// Embedded Signup refuses an outlet the business does not have and a number another business or
// outlet holds, before the one-time code is spent.
func TestEmbeddedSignupChecksWhereTheNumberGoes(t *testing.T) {
	for _, c := range []struct {
		name, outlet string
		taken        bool
		want         int
	}{
		{"unknown outlet", strayOutlet, false, http.StatusConflict},
		{"number held elsewhere", nookOutlet, true, http.StatusConflict},
		{"free number for an outlet", nookOutlet, false, http.StatusOK},
	} {
		g := &fakeGraph{}
		h, saved := newSignupHandler(t, g.server(t).URL, fullCreds)
		h.WithOutlets(fakeOutlets)
		h.linkedElsewhere = func(context.Context, string, string, string) (bool, error) { return c.taken, nil }
		var savedOutlet string
		save := h.save
		h.save = func(ctx context.Context, tenantID string, rows []signupSetting) error {
			savedOutlet = providers.OutletFrom(ctx).ID
			return save(ctx, tenantID, rows)
		}
		w := httptest.NewRecorder()
		OutletConnection(http.HandlerFunc(h.Complete)).ServeHTTP(w,
			outletRequest(http.MethodPost, "/billing/whatsapp/embedded-signup/complete", `{"code":"c","waba_id":"W1","phone_number_id":"P1"}`, c.outlet))
		if w.Code != c.want {
			t.Errorf("%s: status %d (%s), want %d", c.name, w.Code, w.Body.String(), c.want)
		}
		if c.want != http.StatusOK && saved.tenant != "" {
			t.Errorf("%s: the number was saved anyway", c.name)
		}
		if c.want == http.StatusOK && savedOutlet != nookOutlet {
			t.Errorf("%s: saved for outlet %q", c.name, savedOutlet)
		}
	}
}

// An outlet without a number says how it sends: as itself (nothing goes out) or as the business.
func TestRegistrationStatusOfAnOutletWithoutNumber(t *testing.T) {
	h, _ := newSignupHandler(t, "http://127.0.0.1:0", fullCreds)
	h.WithOutlets(fakeOutlets)
	h.conn = func(ctx context.Context, _ string) (string, string, string, string) {
		if providers.OutletFrom(ctx).ID != "" {
			return "", "", "", ""
		}
		return "LOFT", "W1", "tok", ""
	}
	for outlet, want := range map[string]map[string]any{
		nookOutlet:   {"outlet_sends_as_itself": true, "business_phone_number_id": nil},
		branchOutlet: {"outlet_sends_as_itself": false, "business_phone_number_id": "LOFT"},
	} {
		w := httptest.NewRecorder()
		OutletConnection(http.HandlerFunc(h.RegistrationStatus)).ServeHTTP(w, outletRequest(http.MethodGet, "/billing/whatsapp/registration", "", outlet))
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		if out["phone_number_id"] != "" {
			t.Errorf("outlet %s is shown the number %v as its own", outlet, out["phone_number_id"])
		}
		for k, v := range want {
			if out[k] != v {
				t.Errorf("outlet %s: %s = %v, want %v", outlet, k, out[k], v)
			}
		}
	}
}

// Two outlets and the business each keep a number of their own, and one number has one owner.
func TestOutletNumbersAreSeparate(t *testing.T) {
	db := testdb.Open(t)
	ctx := context.Background()
	h := &WhatsAppEmbeddedSignupHandler{client: db.Client, log: zap.NewNop()}
	at := func(outlet string) context.Context {
		return providers.WithOutlet(ctx, providers.OutletScope{ID: outlet, OwnSender: true})
	}
	number := func(id string) []signupSetting { return []signupSetting{{key: "phone_number_id", value: id}} }
	for outlet, id := range map[string]string{"": "LOFT", nookOutlet: "NOOK", branchOutlet: "BRANCH"} {
		if err := h.saveTenantSettings(at(outlet), "t1", number(id)); err != nil {
			t.Fatal(err)
		}
	}
	for outlet, id := range map[string]string{"": "LOFT", nookOutlet: "NOOK", branchOutlet: "BRANCH"} {
		row, err := db.Client.ProviderSetting.Query().Where(providersetting.OutletIDEQ(outlet), providersetting.Key("phone_number_id")).Only(ctx)
		if err != nil || row.Value != id {
			t.Fatalf("outlet %q holds %v (%v), want %s", outlet, row, err, id)
		}
		if taken, err := h.numberLinkedElsewhere(at(outlet), "t1", id, ""); err != nil || taken {
			t.Errorf("outlet %q cannot link its own number again: taken %v err %v", outlet, taken, err)
		}
	}
	for _, c := range []struct{ tenant, outlet, id string }{
		{"t1", branchOutlet, "NOOK"}, {"t1", "", "NOOK"}, {"t1", nookOutlet, "LOFT"}, {"t2", "", "NOOK"},
	} {
		if taken, err := h.numberLinkedElsewhere(at(c.outlet), c.tenant, c.id, ""); err != nil || !taken {
			t.Errorf("%s was free for %s outlet %q: taken %v err %v", c.id, c.tenant, c.outlet, taken, err)
		}
	}
	// Disconnecting one outlet leaves the others.
	if err := h.removeTenantConnection(at(nookOutlet), "t1"); err != nil {
		t.Fatal(err)
	}
	if n, _ := db.Client.ProviderSetting.Query().Where(providersetting.Key("phone_number_id")).Count(ctx); n != 2 {
		t.Errorf("%d numbers left after one disconnect, want 2", n)
	}
}

// Settings saved with an outlet picked leave the business's alone, on every channel an outlet can
// have; push stays the business's. Removing the outlet's email account brings the business's back.
// The outlet's test send is logged under it.
func TestSaveSettingsAndTestLogForAnOutlet(t *testing.T) {
	db := testdb.Open(t)
	ctx := context.Background()
	h := NewTenantProviders(db.Client, zap.NewNop(), "platform-tenant", nil, nil, nil)
	save := func(body, outlet string) {
		t.Helper()
		w := httptest.NewRecorder()
		h.SaveProviderSettings(w, outletRequest(http.MethodPost, "/providers/settings", body, outlet))
		if w.Code != http.StatusOK {
			t.Fatalf("save: %d %s", w.Code, w.Body.String())
		}
	}
	save(`{"provider_type":"whatsapp","provider_name":"meta_cloud","settings":{"api_version":"v25.0"}}`, "")
	save(`{"provider_type":"whatsapp","provider_name":"meta_cloud","settings":{"api_version":"v27.0"}}`, nookOutlet)
	save(`{"provider_type":"email","provider_name":"smtp","settings":{"host":"smtp.loft.test","from":"hello@loft.test"}}`, "")
	save(`{"provider_type":"email","provider_name":"smtp","settings":{"host":"smtp.nook.test"}}`, nookOutlet)
	save(`{"provider_type":"sms","provider_name":"africastalking","settings":{"from":"NOOK"}}`, nookOutlet)
	save(`{"provider_type":"push","provider_name":"fcm","settings":{"web_app_id":"app"}}`, nookOutlet)
	saved := func() string {
		var got []string
		for _, r := range db.Client.ProviderSetting.Query().Order(providersetting.ByOutletID(), providersetting.ByProviderType(), providersetting.ByKey()).AllX(ctx) {
			got = append(got, r.OutletID+"/"+r.ProviderType+"."+r.Key+"="+r.Value)
		}
		return strings.Join(got, " ")
	}
	business := "/email.from=hello@loft.test /email.host=smtp.loft.test /push.web_app_id=app /whatsapp.api_version=v25.0"
	if got, want := saved(), business+" "+nookOutlet+"/email.host=smtp.nook.test "+nookOutlet+"/sms.from=NOOK "+nookOutlet+"/whatsapp.api_version=v27.0"; got != want {
		t.Fatalf("saved %s, want %s", got, want)
	}

	// A save that fails halfway (Postgres refuses a NUL character) leaves everything as it was.
	before := saved()
	broken := httptest.NewRecorder()
	h.SaveProviderSettings(broken, outletRequest(http.MethodPost, "/providers/settings",
		`{"provider_type":"email","provider_name":"smtp","settings":{"host":"smtp.new.test","from":"a\u0000b"}}`, ""))
	if broken.Code != http.StatusInternalServerError || saved() != before {
		t.Fatalf("a failed save: %d, left %s, want %s", broken.Code, saved(), before)
	}

	const smtp = "/providers/settings?provider_type=email&provider_name=smtp"
	read := func() (inherited, from string) {
		w := httptest.NewRecorder()
		h.GetProviderSettings(w, outletRequest(http.MethodGet, smtp, "", nookOutlet))
		var out struct {
			From      string            `json:"inherited_from"`
			Effective map[string]string `json:"effective"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != http.StatusOK {
			t.Fatalf("read: %d %s", w.Code, w.Body.String())
		}
		if out.Effective["host"] != "" {
			t.Fatalf("the business's mail server is shown to the outlet: %v", out.Effective)
		}
		return out.From, out.Effective["from"]
	}
	if inherited, _ := read(); inherited != "" {
		t.Fatalf("the outlet's own account is reported as inherited from %q", inherited)
	}
	w := httptest.NewRecorder()
	h.ResetProviderSettings(w, outletRequest(http.MethodDelete, smtp, "", nookOutlet))
	if want := business + " " + nookOutlet + "/sms.from=NOOK " + nookOutlet + "/whatsapp.api_version=v27.0"; w.Code != http.StatusOK || saved() != want {
		t.Fatalf("after removing: %d, saved %s, want %s", w.Code, saved(), want)
	}
	if inherited, from := read(); inherited != "business" || from != "hello@loft.test" {
		t.Fatalf("after removing, the outlet uses %q sending as %q", inherited, from)
	}
	w = httptest.NewRecorder()
	h.ResetProviderSettings(w, outletRequest(http.MethodDelete, "/providers/settings?provider_type=whatsapp&provider_name=meta_cloud", "", nookOutlet))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("a WhatsApp number was removed without disconnecting it: %d", w.Code)
	}

	// An outlet the business does not have is refused, not saved where no send looks.
	h.WithOutlets(func(context.Context, string, string) (cache.OutletBranding, error) {
		return cache.OutletBranding{}, errors.New("no such outlet")
	})
	w = httptest.NewRecorder()
	h.SaveProviderSettings(w, outletRequest(http.MethodPost, "/providers/settings", `{"provider_type":"email","provider_name":"smtp","settings":{"host":"x.test"}}`, strayOutlet))
	if w.Code != http.StatusConflict {
		t.Fatalf("an unknown outlet's settings were saved: %d", w.Code)
	}

	h.recordWhatsAppTest(ctx, "t1", nookOutlet, "254700000000", map[string]any{"message_id": "wamid.1", "phone_number_id": "NOOK"})
	row := db.Client.DeliveryLog.Query().Where(deliverylog.TenantID("t1")).OnlyX(ctx)
	if row.Metadata["outlet_id"] != nookOutlet || row.ProviderMessageID != "wamid.1" || row.Status != "sent" {
		t.Fatalf("test log = %+v", row)
	}
}
