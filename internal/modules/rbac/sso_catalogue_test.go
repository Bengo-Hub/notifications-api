package rbac

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bengobox/notifications-api/internal/rolesync"
)

// authSyncRequest is a verbatim copy of auth-api's syncServiceRolesRequest
// (internal/httpapi/handlers/rbac_handler.go). DisallowUnknownFields proves every field sent is one
// auth reads.
type authSyncRequest struct {
	Service  string `json:"service"`
	Complete bool   `json:"complete"`
	Roles    []struct {
		RoleCode    string   `json:"role_code"`
		Name        string   `json:"name"`
		Description string   `json:"description"`
		Scope       string   `json:"scope"`
		Permissions []string `json:"permissions"`
		Customer    bool     `json:"customer"`
	} `json:"roles"`
}

func decodeAuthSync(t *testing.T, body []byte) authSyncRequest {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	var req authSyncRequest
	if err := dec.Decode(&req); err != nil {
		t.Fatalf("auth would not decode the payload: %v\n%s", err, body)
	}
	return req
}

// The push is notifications_admin and operator, scope notifications, complete, each with its
// notifications.* codes; viewer, auth's core role, is not pushed.
func TestSSOCataloguePayload(t *testing.T) {
	body, err := rolesync.Payload(ServiceTag, SSOCatalogue())
	if err != nil {
		t.Fatal(err)
	}
	req := decodeAuthSync(t, body)
	if req.Service != "notifications" || !req.Complete || len(req.Roles) != 2 {
		t.Fatalf("request = %+v", req)
	}
	if req.Roles[0].RoleCode != "notifications_admin" || req.Roles[1].RoleCode != "operator" {
		t.Fatalf("roles %+v", req.Roles)
	}
	for _, r := range req.Roles {
		if r.Scope != "notifications" || r.Customer || r.Name == "" || r.Description == "" || len(r.Permissions) == 0 {
			t.Errorf("role %+v", r)
		}
		for _, p := range r.Permissions {
			if !strings.HasPrefix(p, "notifications.") {
				t.Errorf("%s: %s is not a notifications code", r.RoleCode, p)
			}
		}
	}
	admin, op := req.Roles[0].Permissions, req.Roles[1].Permissions
	for _, p := range []string{"notifications.broadcasts.approve", "notifications.billing.manage", "notifications.users.manage"} {
		if !slices.Contains(admin, p) || slices.Contains(op, p) {
			t.Errorf("%s: admin %v operator %v", p, slices.Contains(admin, p), slices.Contains(op, p))
		}
	}
	if !slices.Contains(op, "notifications.notifications.add") || !slices.Contains(op, "notifications.whatsapp_inbox.reply") {
		t.Errorf("operator permissions %v", op)
	}
}

// SystemRoles hands out copies: a caller changing them cannot change the catalogue.
func TestSystemRolesAreCopies(t *testing.T) {
	roles := SystemRoles()
	roles[0].Permissions[0] = "changed"
	if SystemRoles()[0].Permissions[0] == "changed" {
		t.Fatal("SystemRoles shares its slices")
	}
}

// fakeAPIKey is a test fixture, not a credential.
const fakeAPIKey = "fixture-key" // secret-scan:allow

func catalogueSyncer(url string, attempts int) *rolesync.Syncer {
	return rolesync.New(rolesync.Config{AuthURL: url, APIKey: fakeAPIKey, Service: ServiceTag, MaxAttempts: attempts,
		BaseDelay: time.Millisecond, MaxDelay: 2 * time.Millisecond, CallTimeout: time.Second},
		func(context.Context) ([]rolesync.Role, error) { return SSOCatalogue(), nil })
}

// A failing auth is retried with the key and a decodable body each time, then the push succeeds.
func TestSSOCatalogueSyncRetries(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != rolesync.SyncPath || r.Header.Get("X-API-Key") != fakeAPIKey {
			t.Errorf("bad request %s key=%q", r.URL.Path, r.Header.Get("X-API-Key"))
		}
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(r.Body)
		decodeAuthSync(t, buf.Bytes())
		if atomic.AddInt32(&calls, 1) < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(`{"synced":true}`))
	}))
	defer srv.Close()
	if err := catalogueSyncer(srv.URL, 6).Sync(context.Background()); err != nil || calls != 3 {
		t.Fatalf("err=%v calls=%d", err, calls)
	}
}

// An auth that never recovers gets exactly the configured attempts, then an error; a 401 is not retried.
func TestSSOCatalogueSyncGivesUp(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	if err := catalogueSyncer(srv.URL, 4).Sync(context.Background()); err == nil || calls != 4 {
		t.Fatalf("err=%v calls=%d", err, calls)
	}

	var denied int32
	srv401 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&denied, 1)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv401.Close()
	if err := catalogueSyncer(srv401.URL, 4).Sync(context.Background()); err == nil || denied != 1 {
		t.Fatalf("err=%v calls=%d", err, denied)
	}
}
