package providers

import (
	"context"
	"testing"

	pcfg "github.com/bengobox/notifications-api/internal/providers/config"
)

func TestSharedPoolOnlyForMembersWithoutTheirOwnNumber(t *testing.T) {
	const cfg = `{"phone_number_id":"150","waba_id":"263","use_cases":["fbo"]}`
	useCases := map[string]string{"fbo-1": "fbo", "shop": "retail", "fbo-own": "fbo"}
	m := &Manager{PlatformID: "platform"}
	m.tenantOnlyWhatsApp = func(_ context.Context, id string) (pcfg.Settings, error) {
		if id == "fbo-own" {
			return pcfg.Settings{"phone_number_id": "999"}, nil
		}
		return pcfg.Settings{}, nil
	}
	m.sharedPool = func(_ context.Context, id string) (string, string, error) { return cfg, useCases[id], nil }

	for id, want := range map[string]bool{"fbo-1": true, "shop": false, "fbo-own": false, "platform": false, "": false} {
		if _, got := m.SharedPool(context.Background(), id); got != want {
			t.Errorf("%q: got %v, want %v", id, got, want)
		}
	}
}
