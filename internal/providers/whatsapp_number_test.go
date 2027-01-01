package providers

import (
	"context"
	"errors"
	"testing"

	pcfg "github.com/bengobox/notifications-api/internal/providers/config"
)

// No tenant sends its own WhatsApp from Codevertex's number, the demo included (owner, 1 January 2027:
// "only send messages if the tenant has connected their whatsapp number"). The demo borrowed it until
// then, with a password anyone can read on our site.
func TestDemoTenantNeedsItsOwnNumber(t *testing.T) {
	const demo = "982ffb25-0e07-4bbb-8e04-c4c2af2550b6"
	m, reads := managerWith(pcfg.Settings{}, platformMetaRow)
	if _, err := m.GetWhatsAppProvider(context.Background(), demo, ""); !errors.Is(err, ErrNoWhatsAppNumber) {
		t.Fatalf("err = %v, want ErrNoWhatsAppNumber", err)
	}
	if *reads != 0 {
		t.Fatalf("platform credentials read %d times for the demo", *reads)
	}
}
