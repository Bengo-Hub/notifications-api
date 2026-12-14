package main

import (
	"context"
	"testing"

	"github.com/Bengo-Hub/shared-service-client/crm"
	"github.com/google/uuid"

	"github.com/bengobox/notifications-api/internal/modules/preferences"
)

const orderTenant = "11111111-1111-1111-1111-111111111111"

// A signed-in customer's order carries the account email and no phone. The CRM contact the order
// is linked to fills the phone, so the WhatsApp copy goes too; the event's own email stays.
func TestOrderRecipientFillsPhoneFromCRM(t *testing.T) {
	contactID := uuid.MustParse("22222222-2222-2222-2222-222222222222")
	res := crmServer(t, &crm.Contact{ID: contactID, FirstName: "Amina", LastName: "Wanjiru",
		Email: "amina@crm.example", Phone: "+254712345678"})
	data := map[string]interface{}{
		"customer_email": "amina@account.example",
		"crm_contact_id": contactID.String(),
	}
	got, err := orderRecipient(context.Background(), res, data, orderTenant, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got.Email != "amina@account.example" || got.Phone != "+254712345678" || got.Name != "Amina Wanjiru" {
		t.Fatalf("got %+v, want the event email with the CRM phone and name", got)
	}
}

// A guest order that already has email, phone and name never calls the CRM, even when it is down.
func TestOrderRecipientCompleteEventSkipsCRM(t *testing.T) {
	data := map[string]interface{}{
		"customer_email": "guest@example.com", "customer_phone": "+254700000001", "customer_name": "Guest",
		"crm_contact_id": "22222222-2222-2222-2222-222222222222",
	}
	got, err := orderRecipient(context.Background(), crmServer(t, nil), data, orderTenant, nil)
	if err != nil || got.Phone != "+254700000001" || got.Email != "guest@example.com" {
		t.Fatalf("got %+v err %v, want the event fields untouched", got, err)
	}
}

// With the CRM down and nothing in the event to send to, the error lets the consumer retry.
func TestOrderRecipientReportsCRMOutage(t *testing.T) {
	data := map[string]interface{}{"crm_contact_id": "22222222-2222-2222-2222-222222222222"}
	got, err := orderRecipient(context.Background(), crmServer(t, nil), data, orderTenant, nil)
	if err == nil || got.Email != "" || got.Phone != "" {
		t.Fatalf("got %+v err %v, want an empty recipient and an error", got, err)
	}
}

// No CRM link: the event fields are all there is.
func TestOrderRecipientWithoutCRMLink(t *testing.T) {
	data := map[string]interface{}{"customer_phone": "+254700000002"}
	got, err := orderRecipient(context.Background(), nil, data, orderTenant, nil)
	if err != nil || got.Phone != "+254700000002" || got.Email != "" {
		t.Fatalf("got %+v err %v", got, err)
	}
}

// Every customer order notice is transactional: on by default, never "optional" (which would need
// a tenant to opt in) and with no marketing-consent gate on the way. A tenant can still switch one
// off in its settings; that is a tenant choice, not consent.
func TestCustomerOrderNoticesAreEssential(t *testing.T) {
	for _, m := range orderMappings {
		ty, ok := preferences.Lookup(m.TemplateID)
		if !ok {
			t.Fatalf("%s is not in the preferences registry", m.TemplateID)
		}
		if ty.Class == preferences.ClassOptional || !preferences.DefaultEnabled(m.TemplateID) {
			t.Fatalf("%s is %s, want essential (default on)", m.TemplateID, ty.Class)
		}
	}
	// With no tenant override the gate lets every channel through (nil gate = registry default).
	targets := fanOutTargets(context.Background(), nil,
		map[string][]string{"ordering/order_placed": {"email", "whatsapp"}},
		orderTenant, "ordering/order_placed",
		map[string]string{"email": "a@example.com", "whatsapp": "+254700000003"})
	if targets["whatsapp"] == "" || targets["email"] == "" {
		t.Fatalf("targets %v, want email and whatsapp", targets)
	}
}
