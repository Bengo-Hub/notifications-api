package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	serviceclient "github.com/Bengo-Hub/shared-service-client"
	"go.uber.org/zap"

	"github.com/bengobox/notifications-api/internal/config"
)

// 24 December 2026: the expiry check called subscriptions-api with no service key, so every run
// answered 401 and no plan expiry warning ever went out.
func TestExpiryCheckSendsTheServiceKey(t *testing.T) {
	var gotKey string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotKey = r.Header.Get("X-API-Key")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[]`))
	}))
	defer srv.Close()
	const fakeServiceKey = "fake-service-key" // secret-scan:allow (test fixture, not a credential)
	cfg := &config.Config{}
	cfg.Security.APIKey = fakeServiceKey
	client := serviceclient.New(serviceclient.DefaultConfig(srv.URL, "subscriptions-api", zap.NewNop()))
	s := NewScheduledNotifier(zap.NewNop(), client, nil, cfg, nil, nil)
	s.sendExpiryWarnings(context.Background(), 7)
	if gotKey != fakeServiceKey {
		t.Fatalf("expiry check sent X-API-Key %q", gotKey)
	}
}
