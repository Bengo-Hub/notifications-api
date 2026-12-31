package tenant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/bengobox/notifications-api/internal/testdb"
)

// fakeAuth serves the tenants it is given the way auth-api does, and counts tenant reads.
func fakeAuth(t *testing.T, tenants map[string]authAPITenantResponse, people map[string]string) (string, *int, *bool) {
	t.Helper()
	reads, down := 0, false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if down {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/s2s/tenants/reach") {
			rows := []reachRow{}
			for _, a := range tenants {
				if want := r.URL.Query().Get("tenant_ids"); want != "" && want != a.ID {
					continue
				}
				if a.Status != "" && a.Status != "active" { // auth-api lists active businesses only
					continue
				}
				row := reachRow{Slug: a.Slug}
				if p := people[a.Slug]; p != "" {
					row.People = []string{p}
				}
				rows = append(rows, row)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": rows, "next": ""})
			return
		}
		for _, a := range tenants {
			if strings.HasSuffix(r.URL.Path, "/"+a.Slug) || strings.HasSuffix(r.URL.Path, "/"+a.ID) {
				reads++
				_ = json.NewEncoder(w).Encode(a)
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, &reads, &down
}

func TestSyncerCompletesRowsMadeFromEvents(t *testing.T) {
	db := testdb.Open(t).Client
	ctx := context.Background()
	seen, missing := uuid.New(), uuid.New()
	tenants := map[string]authAPITenantResponse{}
	for _, id := range []uuid.UUID{seen, missing} {
		tenants[id.String()] = authAPITenantResponse{ID: id.String(), Slug: "sync-" + id.String(), Name: "Jane FBO", Status: "active", UseCase: "fbo"}
	}
	// What an auth.tenant.created event leaves: no business type.
	if err := db.Tenant.Create().SetID(seen).SetSlug("sync-" + seen.String()).SetName("Jane FBO").SetStatus("active").Exec(ctx); err != nil {
		t.Fatal(err)
	}
	url, reads, down := fakeAuth(t, tenants, nil)
	s := NewSyncer(db, url)

	*down = true
	if got, err := s.SyncTenantByID(ctx, seen); err != nil || got.ID != seen {
		t.Fatalf("a row we have must still answer when auth-api is down: %v", err)
	}
	*down = false
	if n, err := s.Complete(ctx, NewReach(url, "k")); err != nil || n != 2 {
		t.Fatalf("filled %d, %v; want the unread row and the missing one", n, err)
	}
	for _, id := range []uuid.UUID{seen, missing} {
		row, err := db.Tenant.Get(ctx, id)
		if err != nil || row.UseCase == nil || *row.UseCase != "fbo" {
			t.Fatalf("%s: %+v %v", id, row, err)
		}
	}
	before := *reads
	if _, err := s.SyncTenant(ctx, "sync-"+seen.String()); err != nil || *reads != before {
		t.Fatalf("a synced row is not read again: %v", err)
	}
	if n, err := s.Complete(ctx, NewReach(url, "k")); err != nil || n != 0 {
		t.Fatalf("second run filled %d, %v", n, err)
	}
}

// A business first read before it was approved stayed "pending" here for good and never got a
// greeting (Gram Auto Spares, New Year 2027); one that closed kept getting them.
func TestSyncerFollowsAStatusChange(t *testing.T) {
	db := testdb.Open(t).Client
	ctx := context.Background()
	approved, closed := uuid.New(), uuid.New()
	tenants := map[string]authAPITenantResponse{
		approved.String(): {ID: approved.String(), Slug: "sync-" + approved.String(), Name: "Approved since", Status: "active", UseCase: "retail"},
		closed.String():   {ID: closed.String(), Slug: "sync-" + closed.String(), Name: "Closed since", Status: "suspended", UseCase: "retail"},
	}
	for id, status := range map[uuid.UUID]string{approved: "pending", closed: "active"} {
		if err := db.Tenant.Create().SetID(id).SetSlug("sync-" + id.String()).SetName("Before").SetStatus(status).
			SetSyncStatus("synced").SetLastSyncAt(time.Now()).Exec(ctx); err != nil {
			t.Fatal(err)
		}
	}
	url, _, _ := fakeAuth(t, tenants, nil)
	if n, err := NewSyncer(db, url).Complete(ctx, NewReach(url, "k")); err != nil || n != 2 {
		t.Fatalf("read %d, %v; want both", n, err)
	}
	for id, want := range map[uuid.UUID]string{approved: "active", closed: "suspended"} {
		if row := db.Tenant.GetX(ctx, id); row.Status != want {
			t.Errorf("%s is %s, want %s", row.Name, row.Status, want)
		}
	}
	if n, err := NewSyncer(db, url).Complete(ctx, NewReach(url, "k")); err != nil || n != 0 {
		t.Fatalf("second run read %d, %v", n, err)
	}
}

func TestSignerNamesThePersonOnlyForAOnePersonBusiness(t *testing.T) {
	db := testdb.Open(t).Client
	ctx := context.Background()
	fbo, shop := uuid.New(), uuid.New()
	tenants := map[string]authAPITenantResponse{
		"fbo":  {ID: fbo.String(), Slug: "sign-" + fbo.String()},
		"shop": {ID: shop.String(), Slug: "sign-" + shop.String()},
	}
	for id, uc := range map[uuid.UUID]string{fbo: "fbo", shop: "retail"} {
		if err := db.Tenant.Create().SetID(id).SetSlug("sign-" + id.String()).SetName("The Business").SetStatus("active").SetUseCase(uc).Exec(ctx); err != nil {
			t.Fatal(err)
		}
	}
	url, _, down := fakeAuth(t, tenants, map[string]string{"sign-" + fbo.String(): "Jane Wanjiku", "sign-" + shop.String(): "Shop Owner"})
	s := NewSigner(db, NewReach(url, "k"))

	*down = true
	if got := s.Name(ctx, fbo); got != "The Business" {
		t.Fatalf("auth-api down: %q", got)
	}
	*down = false
	expire := func() { s.known[fbo] = signature{name: s.known[fbo].name, until: time.Now().Add(-time.Second)} }
	expire()
	if got := s.Name(ctx, fbo); got != "Jane Wanjiku" {
		t.Fatalf("fbo signs as %q", got)
	}
	if got := s.Name(ctx, shop); got != "The Business" {
		t.Fatalf("shop signs as %q", got)
	}
	*down = true
	expire()
	if got := s.Name(ctx, fbo); got != "Jane Wanjiku" {
		t.Fatalf("the last name known is kept, got %q", got)
	}
	if got := s.Name(ctx, uuid.New()); got != "" {
		t.Fatalf("unknown business: %q", got)
	}
}
