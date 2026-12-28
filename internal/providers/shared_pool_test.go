package providers

import (
	"context"
	"testing"

	pcfg "github.com/bengobox/notifications-api/internal/providers/config"
)

func TestSharedPoolOnlyForMembersWithoutTheirOwnNumber(t *testing.T) {
	const cfg = `{"phone_number_id":"150","waba_id":"263","use_cases":["fbo"]}`
	useCases := map[string]string{"shop": "retail"}
	own := map[string]pcfg.Settings{
		"fbo-own":     {"phone_number_id": "999", "waba_id": "998", "access_token": "token"},
		"fbo-managed": {"phone_number_id": "997", "waba_id": "996", TokenSourceKey: TokenSourcePlatform},
		"fbo-saved":   {"phone_number_id": "995"}, // typed in, never linked: it cannot send
	}
	m := &Manager{PlatformID: "platform"}
	m.tenantOnlyWhatsApp = func(_ context.Context, id string) (pcfg.Settings, error) { return own[id], nil }
	m.sharedPool = func(_ context.Context, id string) (string, string, error) {
		if useCase, ok := useCases[id]; ok {
			return cfg, useCase, nil
		}
		return cfg, "fbo", nil
	}
	ctx := context.Background()
	onShared := WithChatNumber(ctx, "150")

	for id, want := range map[string]struct{ sends, answers bool }{
		"fbo-1":       {true, true},
		"fbo-saved":   {true, true},
		"fbo-own":     {false, true}, // a chat still on the shared number can only be answered from it
		"fbo-managed": {false, true},
		"shop":        {false, false},
		"platform":    {false, false},
		"":            {false, false},
	} {
		if _, got := m.SharedPool(ctx, id); got != want.sends {
			t.Errorf("%q sends from the shared number: %v, want %v", id, got, want.sends)
		}
		if _, got := m.SharedPool(onShared, id); got != want.answers {
			t.Errorf("%q answers a shared chat from it: %v, want %v", id, got, want.answers)
		}
	}
	// A chat on the business's own number stays there.
	if _, got := m.SharedPool(WithChatNumber(ctx, "999"), "fbo-own"); got {
		t.Error("a chat on the own number must not be answered from the shared one")
	}
}
