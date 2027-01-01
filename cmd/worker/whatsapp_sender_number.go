package main

import "github.com/bengobox/notifications-api/internal/messaging"

// whatsAppNumberTenant picks whose WhatsApp number a message goes from; sender scope does not decide
// it. A tenant's messages to its own customers or staff (sign-in codes included, which are platform
// scope) always go from that tenant's own number, never from Codevertex's (owner, 9 and
// 20 November 2026), which providers.Manager.GetWhatsAppProvider enforces. Codevertex's own notices
// to a tenant's admins (billing, plan expiry, credits) and to platform admins stay on the platform
// number.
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

// whatsAppTenantBilled reports whether a WhatsApp send is charged to the tenant's credits; with no
// credits of its kind it is not sent. A tenant-scope message is the tenant's. A platform-scope
// message that goes from the tenant's own number (waTenantID, from whatsAppNumberTenant) is a
// conversation Meta bills on the tenant's line, so the tenant pays it as well (owner, 3 December
// 2026); today those are all one-time codes, which go by email when they cannot be paid for
// (code_not_sent.go). Only the platform's notices from its own number stay free.
func whatsAppTenantBilled(msg *messaging.Message, waTenantID, platformID string) bool {
	if msg.EffectiveSenderScope() != messaging.SenderScopePlatform {
		return true
	}
	return waTenantID != "" && waTenantID != platformID
}
