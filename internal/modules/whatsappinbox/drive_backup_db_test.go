package whatsappinbox

import (
	"context"
	"crypto/md5"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"

	"github.com/bengobox/notifications-api/internal/encryption"
	"github.com/bengobox/notifications-api/internal/ent/providersetting"
	"github.com/bengobox/notifications-api/internal/providers/gdrive"
	"github.com/bengobox/notifications-api/internal/testdb"
)

// fakeGoogle answers the OAuth and Drive calls the backup makes.
type fakeGoogle struct {
	*httptest.Server
	scope    string
	revoked  bool            // the account holder removed the access
	folders  map[string]bool // id -> in the bin
	uploads  map[string]string
	corrupt  bool
	revokeOK int
	pending  string
}

func newFakeGoogle(t *testing.T) *fakeGoogle {
	g := &fakeGoogle{scope: gdrive.Scope, folders: map[string]bool{}, uploads: map[string]string{}}
	write := func(w http.ResponseWriter, status int, v any) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.Form.Get("client_secret") != "s" || g.revoked || r.Form.Get("code") == "bad" {
			write(w, 400, map[string]string{"error": "invalid_grant"})
			return
		}
		out := map[string]string{"access_token": "access", "scope": g.scope}
		if r.Form.Get("grant_type") == "authorization_code" {
			out["refresh_token"] = "refresh-1"
		} else if r.Form.Get("refresh_token") != "refresh-1" {
			write(w, 400, map[string]string{"error": "invalid_grant"})
			return
		}
		write(w, 200, out)
	})
	mux.HandleFunc("POST /revoke", func(w http.ResponseWriter, _ *http.Request) { g.revokeOK++ })
	mux.HandleFunc("GET /drive/v3/about", func(w http.ResponseWriter, _ *http.Request) {
		write(w, 200, map[string]any{"user": map[string]string{"emailAddress": "owner@amani.test"}})
	})
	mux.HandleFunc("POST /drive/v3/files", func(w http.ResponseWriter, _ *http.Request) {
		id := fmt.Sprintf("folder-%d", len(g.folders)+1)
		g.folders[id] = false
		write(w, 200, map[string]string{"id": id})
	})
	mux.HandleFunc("GET /drive/v3/files/{id}", func(w http.ResponseWriter, r *http.Request) {
		trashed, ok := g.folders[r.PathValue("id")]
		if !ok {
			write(w, 404, map[string]string{})
			return
		}
		write(w, 200, map[string]bool{"trashed": trashed})
	})
	mux.HandleFunc("POST /upload/drive/v3/files", func(w http.ResponseWriter, r *http.Request) {
		var meta struct {
			Name    string   `json:"name"`
			Parents []string `json:"parents"`
		}
		_ = json.NewDecoder(r.Body).Decode(&meta)
		g.pending = meta.Parents[0] + "/" + meta.Name
		w.Header().Set("Location", g.URL+"/session")
	})
	mux.HandleFunc("PUT /session", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		sum := md5.Sum(b)
		g.uploads[g.pending] = string(b)
		if g.corrupt {
			sum[0]++
		}
		write(w, 200, map[string]string{"size": strconv.Itoa(len(b)), "md5Checksum": hex.EncodeToString(sum[:])})
	})
	g.Server = httptest.NewServer(mux)
	t.Cleanup(g.Close)
	return g
}

func newDriveBackup(t *testing.T, g *fakeGoogle) *DriveBackup {
	client := testdb.Open(t).Client
	return &DriveBackup{
		Client: client, Log: zap.NewNop(),
		Keys:  encryption.NewKeyProvider(client, base64.StdEncoding.EncodeToString([]byte(strings.Repeat("k", 32)))),
		Redis: redis.NewClient(&redis.Options{Addr: miniredis.RunT(t).Addr()}),
		Drive: &gdrive.Client{ClientID: "c", ClientSecret: "s", RedirectURL: "https://ui.test/whatsapp/backup", AuthBase: g.URL, TokenBase: g.URL, APIBase: g.URL},
	}
}

func startConsent(t *testing.T, b *DriveBackup, tenant, user uuid.UUID) string {
	t.Helper()
	raw, err := b.Start(context.Background(), tenant, user)
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(raw)
	if err != nil || u.Query().Get("access_type") != "offline" || u.Query().Get("scope") != gdrive.Scope || u.Query().Get("state") == "" {
		t.Fatalf("consent url %q %v", raw, err)
	}
	return u.Query().Get("state")
}

func TestDriveBackupConnectStoreDisconnect(t *testing.T) {
	g := newFakeGoogle(t)
	b := newDriveBackup(t, g)
	ctx := context.Background()
	tenant, user := uuid.New(), uuid.New()

	if st, err := b.Status(ctx, tenant); err != nil || !st.Available || st.Connected {
		t.Fatalf("before %+v %v", st, err)
	}
	if err := b.Finish(ctx, tenant, user, startConsent(t, b, tenant, user), "code"); err != nil {
		t.Fatal(err)
	}
	st, err := b.Status(ctx, tenant)
	if err != nil || !st.Connected || st.Account != "owner@amani.test" {
		t.Fatalf("connected %+v %v", st, err)
	}
	if other, _ := b.Status(ctx, uuid.New()); other.Connected {
		t.Fatal("another tenant sees the connection")
	}
	row, err := b.Client.ProviderSetting.Query().Where(providersetting.TenantID(tenant.String()), providersetting.KeyEQ(backupConnKey)).Only(ctx)
	if err != nil || strings.Contains(row.Value, "refresh-1") || !row.IsSecret || !row.IsEncrypted {
		t.Fatalf("the token is stored in plain text: %v", err)
	}

	if err := b.Save(ctx, tenant, "a.zip", []byte("one")); err != nil || g.uploads["folder-1/a.zip"] != "one" {
		t.Fatalf("save %v %v", err, g.uploads)
	}
	// A folder in the bin is not used: its files would be deleted with it.
	g.folders["folder-1"] = true
	if err := b.Save(ctx, tenant, "b.zip", []byte("two")); err != nil || g.uploads["folder-2/b.zip"] != "two" {
		t.Fatalf("binned folder %v %v", err, g.uploads)
	}
	if err := b.Save(ctx, tenant, "c.zip", []byte("three")); err != nil || g.uploads["folder-2/c.zip"] != "three" {
		t.Fatalf("new folder not kept %v %v", err, g.uploads)
	}
	g.corrupt = true
	if err := b.Save(ctx, tenant, "d.zip", []byte("four")); !errors.Is(err, gdrive.ErrUploadMismatch) {
		t.Fatalf("a wrong checksum passed: %v", err)
	}
	g.corrupt = false

	if err := b.Record(ctx, tenant, "2026-11", nil); err != nil {
		t.Fatal(err)
	}
	g.revoked = true
	err = b.Save(ctx, tenant, "e.zip", []byte("five"))
	if !errors.Is(err, gdrive.ErrAccessRevoked) {
		t.Fatalf("revoked: %v", err)
	}
	if err := b.Record(ctx, tenant, "2026-12", err); err != nil {
		t.Fatal(err)
	}
	if st, _ := b.Status(ctx, tenant); st.Problem != "reconnect" || st.LastMonth != "2026-11" {
		t.Fatalf("status %+v", st)
	}

	if err := b.Disconnect(ctx, tenant); err != nil || g.revokeOK != 1 {
		t.Fatalf("disconnect %v", err)
	}
	if ok, _, err := b.Connected(ctx, tenant); ok || err != nil {
		t.Fatalf("still connected %v", err)
	}
	if err := b.Save(ctx, tenant, "f.zip", nil); !errors.Is(err, ErrNoBackup) {
		t.Fatalf("save after disconnect: %v", err)
	}
}

// A consent works once, and only for the person and business that started it.
func TestDriveBackupConsentIsBound(t *testing.T) {
	g := newFakeGoogle(t)
	b := newDriveBackup(t, g)
	ctx := context.Background()
	tenant, user := uuid.New(), uuid.New()

	for name, who := range map[string][2]uuid.UUID{"other person": {tenant, uuid.New()}, "other business": {uuid.New(), user}} {
		state := startConsent(t, b, tenant, user)
		if err := b.Finish(ctx, who[0], who[1], state, "code"); !errors.Is(err, ErrBadBackupState) {
			t.Errorf("%s: %v", name, err)
		}
		if err := b.Finish(ctx, tenant, user, state, "code"); !errors.Is(err, ErrBadBackupState) {
			t.Errorf("%s: the state was still usable: %v", name, err)
		}
	}
	if err := b.Finish(ctx, tenant, user, "made-up", "code"); !errors.Is(err, ErrBadBackupState) {
		t.Fatalf("made-up state: %v", err)
	}
	g.scope = "openid"
	if err := b.Finish(ctx, tenant, user, startConsent(t, b, tenant, user), "code"); !errors.Is(err, gdrive.ErrScopeMissing) {
		t.Fatalf("permission not ticked: %v", err)
	}
	if st, _ := b.Status(ctx, tenant); st.Connected {
		t.Fatal("connected without the permission")
	}
	b.Drive.ClientID = ""
	if _, err := b.Start(ctx, tenant, user); !errors.Is(err, ErrBackupUnavailable) {
		t.Fatalf("no client: %v", err)
	}
}

// The client saved on the Platform Providers page is used without a restart and before the
// environment's; half a pair or one that is switched off is not used.
func TestDriveBackupUsesTheSavedClient(t *testing.T) {
	g := newFakeGoogle(t)
	b := newDriveBackup(t, g)
	ctx := context.Background()
	tenant, user := uuid.New(), uuid.New()
	b.Drive.ClientID, b.Drive.ClientSecret = "", ""

	save := func(key, value string, secret bool) {
		t.Helper()
		if secret {
			enc, ok, err := b.Keys.Encrypt(ctx, value)
			if err != nil || !ok {
				t.Fatalf("encrypt: %v %v", ok, err)
			}
			value = enc
		}
		if err := b.Client.ProviderSetting.Create().SetTenantID("platform").SetIsPlatform(true).SetEnvironment("production").
			SetProviderType(backupProviderType).SetProviderName(backupProviderName).
			SetKey(key).SetValue(value).SetIsEncrypted(secret).SetIsSecret(secret).Exec(ctx); err != nil {
			t.Fatal(err)
		}
	}
	save("client_id", " saved-id ", false)
	if st, err := b.Status(ctx, tenant); err != nil || st.Available {
		t.Fatalf("half a pair: %+v %v", st, err)
	}
	save("client_secret", "s", true)
	raw, err := b.Start(ctx, tenant, user)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(raw)
	if q := u.Query(); q.Get("client_id") != "saved-id" || q.Get("redirect_uri") != "https://ui.test/whatsapp/backup" {
		t.Fatalf("consent url %s", raw)
	}
	if err := b.Finish(ctx, tenant, user, u.Query().Get("state"), "code"); err != nil {
		t.Fatalf("finish with the saved secret: %v", err)
	}
	if ok, _, err := b.Connected(ctx, tenant); err != nil || !ok {
		t.Fatalf("connected: %v %v", ok, err)
	}
	if _, err := b.Client.ProviderSetting.Update().Where(providersetting.TenantID("platform")).SetIsActive(false).Save(ctx); err != nil {
		t.Fatal(err)
	}
	if st, _ := b.Status(ctx, tenant); st.Available {
		t.Fatal("a switched-off client was still used")
	}
}

func TestClientSecretIsStoredEncrypted(t *testing.T) {
	if !encryption.IsSecret("client_secret") {
		t.Fatal("client_secret would be saved in plain text")
	}
}
