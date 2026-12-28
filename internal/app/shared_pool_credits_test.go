package app

import "testing"

func TestWhatsAppCreditsAdded(t *testing.T) {
	const tenant = "0b6c1f0e-5d0e-4a53-9f0b-5a4b3c2d1e0f"
	for name, c := range map[string]struct {
		body string
		want bool
	}{
		"replies":       {`{"tenant_id":"` + tenant + `","event_type":"credits.added","payload":{"service":"whatsapp_service","units":100,"balance":100}}`, true},
		"order updates": {`{"tenant_id":"` + tenant + `","payload":{"service":"whatsapp_utility","units":500}}`, true},
		"promotions":    {`{"tenant_id":"` + tenant + `","payload":{"service":"whatsapp_marketing"}}`, true},
		"AI credits":    {`{"tenant_id":"` + tenant + `","payload":{"service":"ai_credits"}}`, false},
		"SMS":           {`{"tenant_id":"` + tenant + `","payload":{"service":"sms"}}`, false},
		"no business":   {`{"payload":{"service":"whatsapp_service"}}`, false},
		"not an event":  {`oops`, false},
	} {
		id, ok := whatsAppCreditsAdded([]byte(c.body))
		if ok != c.want || (ok && id.String() != tenant) {
			t.Errorf("%s: %s %v", name, id, ok)
		}
	}
}
