package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	httpware "github.com/Bengo-Hub/httpware"
	serviceclient "github.com/Bengo-Hub/shared-service-client"
	"go.uber.org/zap"

	"github.com/bengobox/notifications-api/internal/modules/credits"
)

// An SMS test spends SMS credits as the worker does for any other SMS, gives them back when the
// send fails, and does not go out when the business has none.
func TestSMSTestIsBilledLikeAnySMS(t *testing.T) {
	const platformID = "4414b8d9-6b00-4ad1-a0b4-3094cbc5e398"
	var calls []string
	var consumeKey string
	answer := `{"allowed":true,"from_bundle":1}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			TenantID   string `json:"tenant_id"`
			Units      int64  `json:"units"`
			Key        string `json:"key"`
			ConsumeKey string `json:"consume_key"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		calls = append(calls, strings.TrimPrefix(r.URL.Path, "/api/v1/s2s/credits/"))
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/refund") {
			if body.ConsumeKey != consumeKey || consumeKey == "" {
				t.Errorf("refunded %q, charged %q", body.ConsumeKey, consumeKey)
			}
			_, _ = w.Write([]byte(`{}`))
			return
		}
		consumeKey = body.Key
		if body.TenantID != nookTenantID || body.Units != 1 {
			t.Errorf("charged %+v", body)
		}
		_, _ = w.Write([]byte(answer))
	}))
	t.Cleanup(srv.Close)
	cfg := serviceclient.DefaultConfig(srv.URL, "subscriptions-api", zap.NewNop())
	cfg.MaxElapsedTime = 300 * time.Millisecond
	h := NewTenantProviders(nil, zap.NewNop(), platformID, nil, nil, credits.New(serviceclient.New(cfg), "test-key"))

	bill := func(tenantID, to string) (func(), string) {
		calls = nil
		r := httptest.NewRequest(http.MethodPost, "/providers/test", nil)
		r = r.WithContext(httpware.WithTenantID(r.Context(), tenantID))
		return h.billProviderTest(r, tenantID, testTenantProviderRequest{ProviderType: "sms", ProviderName: "africastalking", To: to})
	}

	refund, refusal := bill(nookTenantID, "254700000000")
	if refusal != "" || strings.Join(calls, " ") != "sms/consume" {
		t.Fatalf("refusal %q, calls %v", refusal, calls)
	}
	refund()
	if strings.Join(calls, " ") != "sms/consume sms/refund" {
		t.Fatalf("a failed test was not refunded: %v", calls)
	}

	for name, c := range map[string]struct{ tenant, to string }{
		"no recipient, only the balance is read": {nookTenantID, ""},
		"the platform's own test":                {platformID, "254700000000"},
	} {
		if _, refusal := bill(c.tenant, c.to); refusal != "" || len(calls) != 0 {
			t.Errorf("%s: refusal %q, calls %v", name, refusal, calls)
		}
	}
	if _, refusal := bill(nookTenantID, "254700000000,254700000001"); refusal == "" || len(calls) != 0 {
		t.Errorf("two numbers for one charge: refusal %q, calls %v", refusal, calls)
	}

	answer = `{"allowed":false,"reason":"insufficient_credits"}`
	refund, refusal = bill(nookTenantID, "254700000000")
	if !strings.Contains(refusal, "SMS credits") {
		t.Fatalf("a business without credits may test for free: %q", refusal)
	}
	refund()
	if strings.Join(calls, " ") != "sms/consume" {
		t.Fatalf("a refused test was refunded: %v", calls)
	}
}
