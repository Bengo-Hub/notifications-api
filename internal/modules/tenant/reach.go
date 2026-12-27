package tenant

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Reach reads auth-api's list of businesses and who runs them (service key).
type Reach struct {
	authURL    string
	serviceKey string
	http       *http.Client
}

// NewReach returns a reader of auth-api's business list.
func NewReach(authURL, serviceKey string) *Reach {
	return &Reach{authURL: strings.TrimRight(authURL, "/"), serviceKey: serviceKey, http: &http.Client{Timeout: 10 * time.Second}}
}

type reachRow struct {
	Slug   string   `json:"slug"`
	People []string `json:"people"` // full names, owners first
}

func (r *Reach) page(ctx context.Context, q url.Values) ([]reachRow, string, error) {
	q.Set("include_demo", "true")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.authURL+"/api/v1/s2s/tenants/reach?"+q.Encode(), nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("X-API-Key", r.serviceKey)
	resp, err := r.http.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("auth-api business list answered %d", resp.StatusCode)
	}
	var out struct {
		Data []reachRow `json:"data"`
		Next string     `json:"next"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, "", err
	}
	return out.Data, out.Next, nil
}

// Person is the full name of who runs the business: its owner, else an admin, "" when none is known.
func (r *Reach) Person(ctx context.Context, tenantID string) (string, error) {
	rows, _, err := r.page(ctx, url.Values{"tenant_ids": {tenantID}})
	if err != nil || len(rows) == 0 || len(rows[0].People) == 0 {
		return "", err
	}
	return strings.TrimSpace(rows[0].People[0]), nil
}

// Slugs lists every active business.
func (r *Reach) Slugs(ctx context.Context) ([]string, error) {
	var out []string
	after := ""
	for {
		q := url.Values{"limit": {"500"}}
		if after != "" {
			q.Set("after", after)
		}
		rows, next, err := r.page(ctx, q)
		if err != nil {
			return nil, err
		}
		for _, t := range rows {
			out = append(out, t.Slug)
		}
		if next == "" || next == after {
			return out, nil
		}
		after = next
	}
}
