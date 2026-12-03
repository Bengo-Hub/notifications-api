package main

import (
	"github.com/bengobox/notifications-api/internal/messaging"
	"github.com/bengobox/notifications-api/internal/modules/credits"
)

// whatsAppNumberTenant picks whose WhatsApp number a message goes from. Sender scope decides who
// pays and whether a plan can block the send; it does not decide the number. A tenant's messages to
// its own customers or staff (sign-in codes included, which are platform scope so no plan ever
// blocks a login) always go from that tenant's own number, never from Codevertex's (owner, 9 and
// 20 November 2026). Only the demo allowlist may borrow the platform number, which
// providers.Manager.GetWhatsAppProvider enforces. Codevertex's own notices to a tenant's admins
// (billing, plan expiry, credits) and to platform admins stay on the platform number.
func whatsAppNumberTenant(msg *messaging.Message, resolvedTenantID, platformID string) string {
	if msg.EffectiveSenderScope() != messaging.SenderScopePlatform {
		return resolvedTenantID
	}
	if resolvedTenantID == "" || resolvedTenantID == platformID {
		return platformID
	}
	switch msg.Target {
	case messaging.TargetTenantAdmin, messaging.TargetPlatformAdmin:
		return platformID
	default:
		return resolvedTenantID
	}
}

// whatsAppBilling says whether a WhatsApp send is charged to the tenant's credits and whether an
// empty balance may stop it.
type whatsAppBilling int

const (
	// whatsAppBillNone: the platform pays (its own notices from its own number).
	whatsAppBillNone whatsAppBilling = iota
	// whatsAppBillTenant: charged to the tenant; no credits of the kind means no send.
	whatsAppBillTenant
	// whatsAppBillTenantNeverBlock: charged to the tenant when it has credits, sent anyway when
	// it has none. Only one-time codes, so no customer is ever locked out of signing in.
	whatsAppBillTenantNeverBlock
)

// whatsAppTenantBilled decides who pays for a WhatsApp send. A tenant-scope message is the
// tenant's. A platform-scope message that goes from the tenant's own number (waTenantID, from
// whatsAppNumberTenant) is a conversation Meta bills on the tenant's line, so the tenant pays it
// as well (owner, 3 December 2026); today those are all one-time codes (Meta AUTHENTICATION
// category), which are never blocked. Only the platform's notices from its own number stay free.
func whatsAppTenantBilled(msg *messaging.Message, waTenantID, platformID string) whatsAppBilling {
	if msg.EffectiveSenderScope() != messaging.SenderScopePlatform {
		return whatsAppBillTenant
	}
	if waTenantID == "" || waTenantID == platformID {
		return whatsAppBillNone
	}
	if svc, _ := credits.WhatsAppServiceForMessage(*msg); svc == credits.ServiceWhatsAppAuthentication {
		return whatsAppBillTenantNeverBlock
	}
	return whatsAppBillTenant
}
