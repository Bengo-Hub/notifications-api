package tenant

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/bengobox/notifications-api/internal/ent"
	enttenant "github.com/bengobox/notifications-api/internal/ent/tenant"
)

// Syncer handles dynamic syncing of tenant data from auth-api using Ent ORM.
type Syncer struct {
	client  *ent.Client
	authURL string
	http    *http.Client
}

// NewSyncer creates a new TenantSyncer.
func NewSyncer(client *ent.Client, authURL string) *Syncer {
	return &Syncer{
		client:  client,
		authURL: authURL,
		http:    &http.Client{Timeout: 10 * time.Second},
	}
}

// authAPITenantResponse is the minimal tenant JSON response from GET /api/v1/tenants/by-slug/{slug}.
// Only fields that this service persists locally are included.
type authAPITenantResponse struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Slug    string `json:"slug"`
	Status  string `json:"status"`
	UseCase string `json:"use_case"`
}

// SyncTenant fetches the tenant record from auth-api and persists the minimal
// reference in the local PG DB using Ent. A row already read from auth-api is used as it is; one
// made from an event (name and slug only) is read once, so its business type is known.
func (s *Syncer) SyncTenant(ctx context.Context, slug string) (uuid.UUID, error) {
	existing, err := s.client.Tenant.Query().Where(enttenant.SlugEQ(slug)).Only(ctx)
	if err == nil && existing.LastSyncAt != nil {
		return existing.ID, nil
	}
	id, refreshErr := s.Refresh(ctx, slug)
	if refreshErr != nil && err == nil {
		return existing.ID, nil
	}
	return id, refreshErr
}

// Complete reads from auth-api every active business that is missing here, was only ever seen in an
// event, or is not active here (it was approved or came back after we first read it), so none is
// left out of greetings or the shared WhatsApp number. A business active here that auth-api no
// longer lists is read again too, so one that closed gets no more greetings. It returns how many
// it read; one that fails is left for the next run.
func (s *Syncer) Complete(ctx context.Context, reach *Reach) (int, error) {
	known, err := reach.Slugs(ctx)
	if err != nil {
		return 0, err
	}
	synced, err := s.client.Tenant.Query().Where(enttenant.LastSyncAtNotNil()).
		Select(enttenant.FieldID, enttenant.FieldSlug, enttenant.FieldStatus).All(ctx)
	if err != nil {
		return 0, err
	}
	active := make(map[string]uuid.UUID, len(synced))
	for _, t := range synced {
		if t.Status == "active" {
			active[t.Slug] = t.ID
		}
	}
	read := 0
	var failed error
	count := func(err error) {
		if err != nil {
			failed = err
			return
		}
		read++
	}
	for _, slug := range known {
		if slug == "" {
			continue
		}
		if _, ok := active[slug]; ok {
			delete(active, slug)
			continue
		}
		if err := ctx.Err(); err != nil {
			return read, err
		}
		_, err := s.Refresh(ctx, slug)
		count(err)
	}
	for _, id := range active {
		if err := ctx.Err(); err != nil {
			return read, err
		}
		_, err := s.fetchByID(ctx, id)
		count(err)
	}
	return read, failed
}

// Refresh always re-reads the tenant from auth-api and updates the local copy. SyncTenant only
// fetches a tenant it does not have, so a rename in auth-api never reached an existing row: the
// platform tenant was still "CodeVertex" here when auth-api had "CodeVertex Africa Limited", and
// platform emails were signed with the old name. Startup refreshes the platform tenant with it.
func (s *Syncer) Refresh(ctx context.Context, slug string) (uuid.UUID, error) {
	endpoint := strings.TrimRight(s.authURL, "/") + "/api/v1/tenants/by-slug/" + slug

	log.Printf("  [tenant-sync] dynamically fetching %s from %s", slug, endpoint)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return uuid.Nil, fmt.Errorf("tenant.Syncer: build request: %w", err)
	}
	resp, err := s.http.Do(req)
	if err != nil {
		return uuid.Nil, fmt.Errorf("tenant.Syncer: GET %s: %w", endpoint, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		return uuid.Nil, fmt.Errorf("tenant.Syncer: tenant %q not found (404)", slug)
	}
	if resp.StatusCode != http.StatusOK {
		return uuid.Nil, fmt.Errorf("tenant.Syncer: auth-api HTTP %d for %q", resp.StatusCode, slug)
	}

	t, err := s.store(ctx, resp.Body)
	if err != nil {
		return uuid.Nil, err
	}
	return t.ID, nil
}

// store decodes auth-api's tenant and saves it.
func (s *Syncer) store(ctx context.Context, body io.Reader) (*ent.Tenant, error) {
	var remote authAPITenantResponse
	if err := json.NewDecoder(body).Decode(&remote); err != nil {
		return nil, fmt.Errorf("tenant.Syncer: decode response: %w", err)
	}
	id, err := uuid.Parse(remote.ID)
	if err != nil {
		return nil, fmt.Errorf("tenant.Syncer: invalid UUID %q: %w", remote.ID, err)
	}
	err = s.client.Tenant.Create().
		SetID(id).
		SetName(remote.Name).
		SetSlug(remote.Slug).
		SetStatus(remote.Status).
		SetNillableUseCase(nillableStr(remote.UseCase)).
		SetSyncStatus("synced").
		SetLastSyncAt(time.Now()).
		OnConflictColumns("id").
		UpdateNewValues().
		Exec(ctx)
	if err != nil {
		return nil, fmt.Errorf("tenant.Syncer: upsert failed: %w", err)
	}
	log.Printf("  [tenant-sync] dynamically synced %s (UUID %s) into notifications-api DB", remote.Slug, id)
	return s.client.Tenant.Get(ctx, id)
}

// SyncTenantByID fetches the tenant record from auth-api by UUID and persists the minimal
// reference in the local PG DB using Ent. Used as a fallback when an event consumer only
// carries a tenant_id (no slug) and the local projection has not caught up yet — e.g. a
// subscription/order/inventory event arriving for a tenant created moments earlier, before
// the auth.tenant.created sync consumer (if any) has run. Mirrors SyncTenant's upsert.
func (s *Syncer) SyncTenantByID(ctx context.Context, id uuid.UUID) (*ent.Tenant, error) {
	existing, err := s.client.Tenant.Get(ctx, id)
	if err == nil && existing.LastSyncAt != nil {
		return existing, nil
	}
	fetched, fetchErr := s.fetchByID(ctx, id)
	if fetchErr != nil && err == nil {
		return existing, nil
	}
	return fetched, fetchErr
}

func (s *Syncer) fetchByID(ctx context.Context, id uuid.UUID) (*ent.Tenant, error) {
	endpoint := strings.TrimRight(s.authURL, "/") + "/api/v1/tenants/by-id/" + id.String()

	log.Printf("  [tenant-sync] dynamically fetching %s from %s", id, endpoint)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("tenant.Syncer: build request: %w", err)
	}
	resp, err := s.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("tenant.Syncer: GET %s: %w", endpoint, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("tenant.Syncer: tenant %q not found (404)", id)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("tenant.Syncer: auth-api HTTP %d for %q", resp.StatusCode, id)
	}
	return s.store(ctx, resp.Body)
}

// nillableStr returns a *string if non-empty, nil otherwise.
func nillableStr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
