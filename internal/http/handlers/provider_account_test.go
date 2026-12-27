package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.uber.org/zap"

	"github.com/bengobox/notifications-api/internal/encryption"
	"github.com/bengobox/notifications-api/internal/ent/providersetting"
	"github.com/bengobox/notifications-api/internal/testdb"
)

func TestPlatformProviderSaveIsAllOrNothingAndListsWhatIsOn(t *testing.T) {
	db := testdb.Open(t).Client
	ctx := context.Background()
	keys := encryption.NewKeyProvider(db, strings.Repeat("k", 32))
	h := NewPlatformProviders(db, zap.NewNop(), keys, nil)
	configure := func(settings map[string]string) int {
		t.Helper()
		body, _ := json.Marshal(configureProviderRequest{ProviderType: "sms", ProviderName: "africastalking", Environment: "production", Settings: settings})
		w := httptest.NewRecorder()
		h.ConfigureProvider(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(string(body))))
		return w.Code
	}
	value := func(key string) string {
		t.Helper()
		row, err := db.ProviderSetting.Query().Where(providersetting.Key(key)).Only(ctx)
		if err != nil {
			t.Fatalf("%s: %v", key, err)
		}
		if row.IsEncrypted {
			return keys.Decrypt(ctx, row.Value)
		}
		return row.Value
	}
	listed := func() []providerResponse {
		t.Helper()
		w := httptest.NewRecorder()
		h.ListProviders(w, httptest.NewRequest(http.MethodGet, "/", nil))
		var out struct {
			Providers []providerResponse `json:"providers"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out.Providers
	}

	if code := configure(map[string]string{"username": "shop", "api_key": "first"}); code != http.StatusCreated {
		t.Fatalf("configure: %d", code)
	}
	marker := listed()[0].ID
	// A password sent back masked keeps its value, and the entry keeps its ID.
	if code := configure(map[string]string{"username": "store", "api_key": maskedValue}); code != http.StatusCreated {
		t.Fatalf("configure again: %d", code)
	}
	if value("username") != "store" || value("api_key") != "first" || listed()[0].ID != marker {
		t.Fatalf("username %q, key kept %v, id kept %v", value("username"), value("api_key") == "first", listed()[0].ID == marker)
	}
	// Postgres refuses a NUL character, so this save fails after the old rows were removed.
	if code := configure(map[string]string{"username": "bad\x00name"}); code != http.StatusInternalServerError {
		t.Fatalf("a failed save answered %d", code)
	}
	if value("username") != "store" || value("api_key") != "first" {
		t.Fatal("a failed save must leave the saved settings as they were")
	}

	// The credentials decide what is on, not a marker row that was left off.
	db.ProviderSetting.Update().Where(providersetting.Key("_config")).SetIsActive(false).SetStatus("inactive").ExecX(ctx)
	if got := listed(); len(got) != 1 || !got[0].IsActive || got[0].Status != "active" {
		t.Fatalf("listed %+v", got)
	}
	db.ProviderSetting.Update().Where(providersetting.KeyNEQ("_config")).SetIsActive(false).ExecX(ctx)
	if got := listed(); got[0].IsActive || got[0].Status != "inactive" {
		t.Fatalf("switched off, listed %+v", got)
	}
}
