package broadcasts

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	serviceclient "github.com/Bengo-Hub/shared-service-client"
	"go.uber.org/zap"
)

// BusinessPhones answers the business WhatsApp number of tenants, keyed by tenant id, for the
// tenants that have one. It is the last phone fallback of a platform broadcast.
type BusinessPhones interface {
	WhatsAppNumbers(ctx context.Context, tenantIDs []string) (map[string]string, error)
}

// MarketflowBusinessPhones reads the WhatsApp number each tenant keeps on its MarketFlow profile
// (GET /api/v1/internal/tenants/whatsapp-numbers). Most owners keep their number there only, so
// auth-api has none for them and the Christmas 2026 greeting showed WhatsApp "Not used" (23 Dec
// 2026). It goes through the shared service client with a tight budget: 4 s a call, 6 s in all
// with retries, and the client's breaker, which opens after repeated failures and probes again
// after a minute. A MarketFlow outage costs a broadcast page a few seconds, then nothing.
type MarketflowBusinessPhones struct {
	client *serviceclient.Client
	apiKey string
}

// NewMarketflowBusinessPhones is nil when MarketFlow's URL or the internal key is not configured.
func NewMarketflowBusinessPhones(baseURL, apiKey string, logger *zap.Logger) *MarketflowBusinessPhones {
	if strings.TrimSpace(baseURL) == "" || apiKey == "" {
		return nil
	}
	if logger == nil {
		logger = zap.NewNop()
	}
	cfg := serviceclient.DefaultConfig(strings.TrimRight(baseURL, "/"), "marketflow-api", logger)
	cfg.Timeout = 4 * time.Second
	cfg.MaxElapsedTime = 6 * time.Second
	cfg.MaxInterval = 2 * time.Second
	cfg.TimeoutCB = time.Minute
	return &MarketflowBusinessPhones{client: serviceclient.New(cfg), apiKey: apiKey}
}

// WhatsAppNumbers implements BusinessPhones. A MarketFlow without the route answers 404 or 405,
// read as an error so the caller logs it and goes on without the fallback.
func (m *MarketflowBusinessPhones) WhatsAppNumbers(ctx context.Context, tenantIDs []string) (map[string]string, error) {
	if len(tenantIDs) == 0 {
		return map[string]string{}, nil
	}
	path := "/api/v1/internal/tenants/whatsapp-numbers?tenant_ids=" + url.QueryEscape(strings.Join(tenantIDs, ","))
	resp, err := m.client.Get(ctx, path, map[string]string{"X-API-Key": m.apiKey})
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("marketflow whatsapp numbers: status %d", resp.StatusCode)
	}
	var out struct {
		Data []struct {
			TenantID       string `json:"tenant_id"`
			WhatsAppNumber string `json:"whatsapp_number"`
		} `json:"data"`
	}
	if err := json.Unmarshal(resp.Body, &out); err != nil {
		return nil, err
	}
	numbers := make(map[string]string, len(out.Data))
	for _, d := range out.Data {
		if n := strings.TrimSpace(d.WhatsAppNumber); n != "" && d.TenantID != "" {
			numbers[d.TenantID] = n
		}
	}
	return numbers, nil
}

// addBusinessPhones gives every person without a valid phone the business WhatsApp number of
// their tenant, as a phone the owner did not prove (Source "business_whatsapp"), greeted by the
// name behind their first email. One call per page, and only when someone lacks a number. A
// failure is logged and the page goes out without it: email still reaches them.
func addBusinessPhones(ctx context.Context, src BusinessPhones, logger *zap.Logger, people []Person) {
	if src == nil {
		return
	}
	var ids []string
	need := map[string][]int{}
	for i, p := range people {
		if p.RecipientTenantID == nil {
			continue
		}
		if valid, _ := validPhones(p); len(valid) > 0 {
			continue
		}
		id := p.RecipientTenantID.String()
		if _, seen := need[id]; !seen {
			ids = append(ids, id)
		}
		need[id] = append(need[id], i)
	}
	if len(ids) == 0 {
		return
	}
	numbers, err := src.WhatsAppNumbers(ctx, ids)
	if err != nil {
		if logger != nil {
			logger.Warn("business WhatsApp fallback unavailable: those businesses get email only on this page",
				zap.Int("tenants", len(ids)), zap.Error(err))
		}
		return
	}
	for id, idx := range need {
		num := numbers[id]
		if num == "" {
			continue
		}
		for _, i := range idx {
			first := ""
			if len(people[i].Emails) > 0 {
				first = people[i].Emails[0].FirstName
			}
			people[i].Phones = append(people[i].Phones, Address{Value: num, Source: "business_whatsapp", FirstName: first})
		}
	}
}
