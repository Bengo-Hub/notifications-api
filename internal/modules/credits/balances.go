package credits

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/Bengo-Hub/httpware"
	"github.com/google/uuid"
)

// ServiceBalance is one credit service of a tenant, as subscriptions-api's GET /api/v1/credits
// reports it (its credits.ServiceSnapshot). Only the fields a balance answer needs are read; the
// JSON names are the ones that struct writes.
type ServiceBalance struct {
	Service       string `json:"service"`
	Label         string `json:"label"`
	Name          string `json:"name,omitempty"`
	MetaCategory  string `json:"meta_category,omitempty"`
	Exempt        bool   `json:"exempt"`
	Covered       bool   `json:"covered"`
	Available     bool   `json:"available"`
	Reason        string `json:"reason,omitempty"`
	BundleBalance int64  `json:"bundle_balance"`
	QuotaBalance  int64  `json:"quota_balance"`
	Unlimited     bool   `json:"unlimited"`
	OwedUnits     int64  `json:"owed_units"`
}

// Remaining is what the tenant can still spend from bought units and the plan allowance.
func (b ServiceBalance) Remaining() int64 {
	return b.BundleBalance + b.QuotaBalance
}

// Credential is the caller's own credential, forwarded unchanged so subscriptions-api resolves the
// tenant itself from it. Exactly one of the two is used; the API key wins when both are set.
type Credential struct {
	APIKey string // the caller's X-API-Key (a tenant developer or App key)
	Bearer string // the caller's JWT, without the "Bearer " prefix
}

func (c Credential) headers() (map[string]string, bool) {
	if k := strings.TrimSpace(c.APIKey); k != "" {
		return map[string]string{"X-API-Key": k}, true
	}
	if t := strings.TrimSpace(c.Bearer); t != "" {
		return map[string]string{"Authorization": "Bearer " + t}, true
	}
	return nil, false
}

// ErrBalancesUnavailable means subscriptions-api gave no usable answer (down, slow, a 5xx, or a
// refusal of the credential). The caller answers 503; nothing is cached.
var ErrBalancesUnavailable = errors.New("credit balances unavailable")

// TenantBalances reads the credit balances of the tenant cred belongs to, from subscriptions-api's
// tenant route GET /api/v1/credits. The request carries the caller's own credential and nothing
// else: no tenant id, no X-Tenant-ID and not the platform's service key, so subscriptions-api
// answers for the credential's own tenant only (its TenantV2 and resolveOwnTenantID). The caller
// bounds ctx; the shared client retries 5xx within it.
func (c *Client) TenantBalances(ctx context.Context, cred Credential) ([]ServiceBalance, error) {
	headers, ok := cred.headers()
	if !ok {
		return nil, fmt.Errorf("%w: no caller credential", ErrBalancesUnavailable)
	}
	// The shared client copies the request's tenant into X-Tenant-ID; blank it so only the
	// credential names the tenant.
	ctx = httpware.WithTenantSlug(httpware.WithTenantID(ctx, ""), "")
	resp, err := c.sc.Get(ctx, "/api/v1/credits", headers)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrBalancesUnavailable, err)
	}
	if !resp.IsSuccess() {
		return nil, fmt.Errorf("%w: status %d", ErrBalancesUnavailable, resp.StatusCode)
	}
	var out struct {
		Services []ServiceBalance `json:"services"`
	}
	if err := resp.DecodeJSON(&out); err != nil {
		return nil, fmt.Errorf("%w: decode: %v", ErrBalancesUnavailable, err)
	}
	if out.Services == nil {
		out.Services = []ServiceBalance{}
	}
	return out.Services, nil
}

// BalanceCache keeps each tenant's last good balances for a short time, so a site that shows its
// balance on every page load costs one subscriptions-api call per tenant per ttl. Failures are
// never stored.
type BalanceCache struct {
	ttl time.Duration
	now func() time.Time

	mu      sync.Mutex
	entries map[uuid.UUID]balanceEntry
}

type balanceEntry struct {
	balances []ServiceBalance
	at       time.Time
}

// maxBalanceEntries bounds the cache; expired entries are swept when it is reached.
const maxBalanceEntries = 5000

// NewBalanceCache builds a cache; ttl defaults to 30 seconds.
func NewBalanceCache(ttl time.Duration) *BalanceCache {
	if ttl <= 0 {
		ttl = 30 * time.Second
	}
	return &BalanceCache{ttl: ttl, now: time.Now, entries: map[uuid.UUID]balanceEntry{}}
}

// Get returns the tenant's cached balances and when they were read, while still fresh.
func (c *BalanceCache) Get(tenant uuid.UUID) ([]ServiceBalance, time.Time, bool) {
	if c == nil {
		return nil, time.Time{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[tenant]
	if !ok || c.now().Sub(e.at) >= c.ttl {
		return nil, time.Time{}, false
	}
	return append([]ServiceBalance(nil), e.balances...), e.at, true
}

// Put stores a good answer for the tenant and returns the time it was stored.
func (c *BalanceCache) Put(tenant uuid.UUID, balances []ServiceBalance) time.Time {
	if c == nil {
		return time.Now()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	if len(c.entries) >= maxBalanceEntries {
		for k, e := range c.entries {
			if now.Sub(e.at) >= c.ttl {
				delete(c.entries, k)
			}
		}
		if len(c.entries) >= maxBalanceEntries {
			c.entries = map[uuid.UUID]balanceEntry{}
		}
	}
	c.entries[tenant] = balanceEntry{balances: append([]ServiceBalance(nil), balances...), at: now}
	return now
}
