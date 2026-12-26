package handlers

import (
	"fmt"
	"testing"

	"github.com/bengobox/notifications-api/internal/ent"
)

func TestSelectedProviders(t *testing.T) {
	row := func(typ, name, key, value string) *ent.ProviderSetting {
		return &ent.ProviderSetting{ProviderType: typ, ProviderName: name, Key: key, Value: value}
	}
	number := row("whatsapp", "meta_cloud", "phone_number_id", "1485221498014877")
	for _, c := range []struct {
		name string
		rows []*ent.ProviderSetting
		want string
	}{
		{"nothing set up", nil, "[]"},
		{"a linked number with no choice saved", []*ent.ProviderSetting{number}, "[map[provider_name:meta_cloud provider_type:whatsapp]]"},
		{"a cleared number", []*ent.ProviderSetting{row("whatsapp", "meta_cloud", "phone_number_id", " ")}, "[]"},
		{"the choice wins and is listed once", []*ent.ProviderSetting{number, row("whatsapp", "apiwap", "_preferred", "true")}, "[map[provider_name:apiwap provider_type:whatsapp]]"},
		{"other channels stay", []*ent.ProviderSetting{row("email", "smtp", "_preferred", "true"), number},
			"[map[provider_name:smtp provider_type:email] map[provider_name:meta_cloud provider_type:whatsapp]]"},
	} {
		if got := fmt.Sprint(selectedProviders(c.rows)); got != c.want {
			t.Errorf("%s: got %s, want %s", c.name, got, c.want)
		}
	}
}
