package broadcasts

import (
	"testing"

	"github.com/google/uuid"

	"github.com/bengobox/notifications-api/internal/ent"
	entbroadcast "github.com/bengobox/notifications-api/internal/ent/broadcast"
)

// A Year in Review WhatsApp send puts the person's own page on the URL button, never in the text.
func TestWhatsAppButtonTakesTheLinkPath(t *testing.T) {
	tenant := uuid.New()
	b := &ent.Broadcast{ID: uuid.New(), TenantID: &tenant, Class: entbroadcast.ClassMarketing}
	content := Content{WhatsApp: &WhatsAppContent{Template: "broadcast_year_recap_v1",
		Params: []string{"first_name", "sender_name"}, Buttons: []string{"link_path"}}}
	e := &Engine{}
	vars := Vars{FirstName: "Amina", SenderName: "Urban Loft", Link: "https://marketflow.codevertexafrica.com/r/tok_123"}.Map()

	msg, err := e.buildMessage(b, content, claimedRow{ID: uuid.New(), Channel: "whatsapp", Address: "+254712345678", Vars: vars})
	if err != nil {
		t.Fatal(err)
	}
	buttons, _ := msg.Metadata["template_button_params"].([]string)
	if len(buttons) != 1 || buttons[0] != "r/tok_123" {
		t.Fatalf("button params = %v", msg.Metadata["template_button_params"])
	}
	params, _ := msg.Metadata["template_params"].([]string)
	if len(params) != 2 || params[0] != "Amina" || params[1] != "Urban Loft" {
		t.Fatalf("template params = %v", params)
	}

	// A recipient whose link is not a page cannot be sent the button.
	bad := Vars{FirstName: "Amina", Link: "r/tok_123"}.Map()
	if _, err := e.buildMessage(b, content, claimedRow{ID: uuid.New(), Channel: "whatsapp", Address: "+254712345678", Vars: bad}); err == nil {
		t.Fatal("a link without a host must not be sent")
	}
}
