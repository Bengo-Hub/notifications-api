package handlers

import (
	"context"
	"time"

	"github.com/bengobox/notifications-api/internal/ent/providersetting"
	"github.com/bengobox/notifications-api/internal/modules/broadcasts"
	"github.com/bengobox/notifications-api/internal/modules/suppression"
	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"github.com/bengobox/notifications-api/internal/platform/outletview"
)

// SubjectWhatsAppInbound carries messages sent to the platform WhatsApp number to MarketFlow's
// WhatsApp assistant (Sprint 17). MarketFlow owns who the sender is and whether the text is for
// the assistant; this service only hands the message over, with no tenant in it, because a
// platform-number message belongs to no tenant until MarketFlow matches the sender.
const SubjectWhatsAppInbound = "notifications.whatsapp.inbound"

// WithAssistantInbound publishes platform-number messages on SubjectWhatsAppInbound.
func (h *WebhookHandler) WithAssistantInbound(nc *nats.Conn) *WebhookHandler {
	h.assistantNC = nc
	return h
}

// isPlatformNumber reports whether phoneNumberID is the platform's own WhatsApp number (the
// "platform" ProviderSetting row), as opposed to a tenant's number.
func (h *WebhookHandler) isPlatformNumber(ctx context.Context, phoneNumberID string) bool {
	if phoneNumberID == "" || h.client == nil {
		return false
	}
	ok, err := h.client.ProviderSetting.Query().
		Where(
			providersetting.TenantID("platform"),
			providersetting.ProviderType("whatsapp"),
			providersetting.ProviderName("meta_cloud"),
			providersetting.Key("phone_number_id"),
			providersetting.Value(phoneNumberID),
		).
		Exist(ctx)
	return err == nil && ok
}

// assistantInbound is the event body; the wa_message_id is the consumer's dedupe key. reply_id
// is set for a tapped reply button or list row (the id MarketFlow gave it), so the tap is
// handled by what it means and not by its title.
func assistantInbound(phoneNumberID string, m waInboundMessage, text, contactName string) map[string]any {
	p := map[string]any{
		"phone_number_id": phoneNumberID,
		"wa_message_id":   m.ID,
		"from":            m.From,
		"type":            m.Type,
		"text":            text,
		"contact_name":    contactName,
		"received_at":     time.Now().UTC().Format(time.RFC3339),
	}
	if id := inboundReplyID(m); id != "" {
		p["reply_id"] = id
	}
	return p
}

// publishAssistantInbound hands one platform-number message to MarketFlow. A STOP reply and a
// message with no text (media, location) are not for the assistant. Best effort: the message is
// still acked to Meta, and a lost event costs one unanswered message, never a wrong action.
func (h *WebhookHandler) publishAssistantInbound(ctx context.Context, tenantID, phoneNumberID string, m waInboundMessage, text, contactName string) {
	if h.assistantNC == nil || tenantID != "" || text == "" || suppression.IsStopReply(text) {
		return
	}
	if !h.isPlatformNumber(ctx, phoneNumberID) {
		return
	}
	id, err := uuid.NewRandom()
	if err != nil {
		return
	}
	broadcasts.PublishEvent(h.assistantNC, h.log, SubjectWhatsAppInbound, "whatsapp.inbound", nil, id,
		assistantInbound(phoneNumberID, m, text, contactName))
}

// SubjectWhatsAppTenantInbound carries each message sent to a tenant's own WhatsApp number, after
// it is stored in the tenant's inbox, so other services can act on it (ticketing opens or threads a
// support ticket when the tenant turned that on). The wa_message_id is the consumer's dedupe key;
// Meta redelivers webhooks, so the same message can arrive twice.
const SubjectWhatsAppTenantInbound = "notifications.whatsapp.tenant_inbound"

// publishTenantInbound hands one tenant-number message on. A message with no text (media,
// location) and a STOP reply are not published.
func (h *WebhookHandler) publishTenantInbound(tenantID uuid.UUID, phoneNumberID string, m waInboundMessage, text, contactName string) {
	if h.assistantNC == nil || tenantID == uuid.Nil || text == "" || suppression.IsStopReply(text) {
		return
	}
	event := tenantInbound(tenantID, phoneNumberID, m, text, contactName)
	if outlet := outletview.OfNumber(context.Background(), h.client, phoneNumberID); outlet != "" {
		event[outletview.Key] = outlet
	}
	broadcasts.PublishEvent(h.assistantNC, h.log, SubjectWhatsAppTenantInbound, "whatsapp.tenant_inbound", &tenantID, uuid.New(), event)
}

// PublishFiledInbound hands on a message filed in a business's inbox after the fact: one sent to
// the shared number before the person said which business they meant.
func (h *WebhookHandler) PublishFiledInbound(tenantID uuid.UUID, phoneNumberID, waMessageID, from, msgType, text, contactName string) {
	h.publishTenantInbound(tenantID, phoneNumberID, waInboundMessage{ID: waMessageID, From: from, Type: msgType}, text, contactName)
}

// tenantInbound is the SubjectWhatsAppTenantInbound event body.
func tenantInbound(tenantID uuid.UUID, phoneNumberID string, m waInboundMessage, text, contactName string) map[string]any {
	p := map[string]any{
		"tenant_id":       tenantID.String(),
		"phone_number_id": phoneNumberID,
		"wa_message_id":   m.ID,
		"from":            m.From,
		"type":            m.Type,
		"text":            text,
		"contact_name":    contactName,
		"received_at":     time.Now().UTC().Format(time.RFC3339),
	}
	if id := inboundReplyID(m); id != "" {
		p["reply_id"] = id
	}
	return p
}

// SubjectWhatsAppReferral carries the click id of a message that came from a click-to-WhatsApp
// ad (Sprint 18), so MarketFlow can attribute the lead to the ad and report the sale back to Meta.
const SubjectWhatsAppReferral = "notifications.whatsapp.referral"

// publishAdReferral hands over a tenant-number message that carries an ad referral. Only a
// referral with a click id from an ad counts; organic messages publish nothing.
func (h *WebhookHandler) publishAdReferral(ctx context.Context, tenantID, phoneNumberID string, m waInboundMessage, contactName string) {
	if h.assistantNC == nil || tenantID == "" || m.Referral == nil || m.Referral.CtwaClid == "" || m.Referral.SourceType != "ad" {
		return
	}
	tid, err := uuid.Parse(tenantID)
	if err != nil {
		return
	}
	broadcasts.PublishEvent(h.assistantNC, h.log, SubjectWhatsAppReferral, "whatsapp.referral", &tid, uuid.New(), map[string]any{
		"tenant_id": tenantID, "phone_number_id": phoneNumberID, "wa_message_id": m.ID, "from": m.From,
		"contact_name": contactName, "ctwa_clid": m.Referral.CtwaClid, "ad_id": m.Referral.SourceID,
		"headline": m.Referral.Headline, "source_url": m.Referral.SourceURL,
		"received_at": time.Now().UTC().Format(time.RFC3339),
	})
}
