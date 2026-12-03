package main

import (
	"testing"

	"github.com/bengobox/notifications-api/internal/messaging"
)

// A tenant's own WhatsApp never goes from the platform number (owner, 9 and 20 November 2026): a
// platform-scope message (free, never plan-gated) that a tenant sends to its own customers or
// staff, such as a sign-in code, still resolves to the tenant's number. Codevertex's own notices
// to a tenant's admins or to platform admins stay on the platform number.
func TestWhatsAppNumberTenant(t *testing.T) {
	const platform, hadia = "plat-id", "hadia-id"
	cases := []struct {
		name     string
		scope    string
		target   string
		resolved string
		want     string
	}{
		{"tenant scope uses tenant", messaging.SenderScopeTenant, messaging.TargetCustomer, hadia, hadia},
		{"platform otp to tenant customer uses tenant", messaging.SenderScopePlatform, messaging.TargetCustomer, hadia, hadia},
		{"platform notice to tenant staff uses tenant", messaging.SenderScopePlatform, messaging.TargetStaff, hadia, hadia},
		{"platform billing to tenant admin uses platform", messaging.SenderScopePlatform, messaging.TargetTenantAdmin, hadia, platform},
		{"platform ops alert uses platform", messaging.SenderScopePlatform, messaging.TargetPlatformAdmin, hadia, platform},
		{"platform tenant itself", messaging.SenderScopePlatform, messaging.TargetCustomer, platform, platform},
		{"no tenant resolved uses platform", messaging.SenderScopePlatform, messaging.TargetCustomer, "", platform},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			msg := &messaging.Message{SenderScope: c.scope, Target: c.target}
			if got := whatsAppNumberTenant(msg, c.resolved, platform); got != c.want {
				t.Fatalf("whatsAppNumberTenant = %q, want %q", got, c.want)
			}
		})
	}
}

// Who pays (owner, 3 December 2026): a code from the tenant's own number is charged to the
// tenant but never blocked; the platform's notices from its own number stay free; a tenant-scope
// message is the tenant's and blocks on an empty balance.
func TestWhatsAppTenantBilled(t *testing.T) {
	const platform, hadia = "plat-id", "hadia-id"
	otp := map[string]interface{}{"template_name": "auth_otp"}
	invoice := map[string]interface{}{"template_name": "subscription_invoice_ready_v1_btn"}
	cases := []struct {
		name   string
		scope  string
		meta   map[string]interface{}
		waFrom string
		want   whatsAppBilling
	}{
		{"tenant scope", messaging.SenderScopeTenant, invoice, hadia, whatsAppBillTenant},
		{"code from the tenant number", messaging.SenderScopePlatform, otp, hadia, whatsAppBillTenantNeverBlock},
		{"platform notice from the platform number", messaging.SenderScopePlatform, invoice, platform, whatsAppBillNone},
		{"code from the platform number", messaging.SenderScopePlatform, otp, platform, whatsAppBillNone},
		{"no sender number", messaging.SenderScopePlatform, otp, "", whatsAppBillNone},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			msg := &messaging.Message{Channel: "whatsapp", SenderScope: c.scope, TemplateID: "auth/otp", Metadata: c.meta}
			if got := whatsAppTenantBilled(msg, c.waFrom, platform); got != c.want {
				t.Fatalf("whatsAppTenantBilled = %d, want %d", got, c.want)
			}
		})
	}
}
