package main

import (
	"context"
	"strings"
	"testing"

	"github.com/bengobox/notifications-api/internal/config"
	"github.com/bengobox/notifications-api/internal/providers"
	"github.com/bengobox/notifications-api/internal/testdb"
)

// An email goes out on the outlet's own account, then the business's, then the platform's, and a
// failed login on one never closes another.
func TestEmailRoutes(t *testing.T) {
	db := testdb.Open(t)
	ctx := context.Background()
	const tenant, platform = "tenant-email-routes", "tenant-email-routes-platform"
	for _, outlet := range []string{"", "nook"} {
		if err := db.Client.ProviderSetting.Create().
			SetTenantID(tenant).SetOutletID(outlet).
			SetChannel("email").SetProvider("smtp").SetProviderType("email").SetProviderName("smtp").
			SetKey("host").SetValue("smtp." + outlet + ".test").Exec(ctx); err != nil {
			t.Fatal(err)
		}
	}
	pm := providers.NewManager(nil, config.PostgresConfig{URL: db.DSN}, config.ProviderConfig{}, nil, "production", platform)
	at := func(outlet string) context.Context {
		return providers.WithOutlet(ctx, providers.OutletScope{ID: outlet, OwnSender: true})
	}
	list := func(routes []emailRoute) string {
		var out []string
		for _, r := range routes {
			out = append(out, r.owner+":"+r.key+"@"+providers.OutletFrom(r.ctx).ID)
		}
		return strings.Join(out, " ")
	}

	for _, c := range []struct {
		name   string
		ctx    context.Context
		tenant string
		want   string
	}{
		{"the business", ctx, tenant, "business:" + tenant + "@ platform:" + platform + "@"},
		{"an outlet without its own", at("branch"), tenant, "business:" + tenant + "@branch platform:" + platform + "@branch"},
		{"an outlet with its own", at("nook"), tenant,
			"outlet:" + tenant + "/nook@nook business:" + tenant + "@ platform:" + platform + "@"},
		{"the platform's own mail", ctx, platform, "platform:" + platform + "@"},
	} {
		if got := list(emailRoutes(c.ctx, pm, c.tenant, "")); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}

	routes := emailRoutes(at("nook"), pm, tenant, "")
	for _, c := range []struct{ down, want string }{
		{tenant + "/nook", "business platform"},
		{tenant, "outlet platform"},
		{platform, "outlet business platform"}, // the last account is always tried
	} {
		var got []string
		for _, r := range openRoutes(routes, func(key string) bool { return key == c.down }) {
			got = append(got, r.owner)
		}
		if strings.Join(got, " ") != c.want {
			t.Errorf("with %s cooling down: %v, want %s", c.down, got, c.want)
		}
	}
}
