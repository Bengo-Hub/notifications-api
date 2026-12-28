package handlers

import (
	"context"

	"github.com/Bengo-Hub/httpware/pii"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/bengobox/notifications-api/internal/ent/serviceconfig"
	"github.com/bengobox/notifications-api/internal/modules/broadcasts"
	"github.com/bengobox/notifications-api/internal/modules/wapool"
	"github.com/bengobox/notifications-api/internal/modules/whatsappinbox"
)

// SubjectWhatsAppPoolInbound carries a message on the shared number to the asker (package wapool),
// which files it with the business it is for.
const SubjectWhatsAppPoolInbound = "notifications.whatsapp.pool_inbound"

// SubjectWhatsAppNoCredits says a person wrote to a business on the shared number that has no
// WhatsApp credits to answer them; the worker tells the business.
const SubjectWhatsAppNoCredits = "notifications.whatsapp.no_credits"

// mediaMessages are the message types a person sends that may carry no text. Reactions and the
// like are left out: nobody is asked a question about a thumbs up.
var mediaMessages = map[string]bool{"image": true, "video": true, "audio": true, "voice": true, "document": true,
	"sticker": true, "location": true, "contacts": true}

func (h *WebhookHandler) onSharedNumber(ctx context.Context, phoneNumberID string) bool {
	if h.pool == nil || h.client == nil || phoneNumberID == "" {
		return false
	}
	row, err := h.client.ServiceConfig.Query().
		Where(serviceconfig.ConfigKey(wapool.ConfigKey), serviceconfig.TenantIDIsNil()).
		First(ctx)
	if err != nil {
		return false
	}
	c, ok := wapool.ParseConfig(row.ConfigValue)
	return ok && c.PhoneNumberID == phoneNumberID
}

// optOutShared records a STOP against the shared number itself.
func (h *WebhookHandler) optOutShared(ctx context.Context, from string) {
	if h.optOut == nil || from == "" {
		return
	}
	phone := "+" + whatsappinbox.NormalizeWaID(from)
	if err := h.optOut.OptOut(ctx, &wapool.OptOutTenant, "whatsapp", phone, pii.HashAddress(phone), "stop_reply", "whatsapp_reply"); err != nil {
		h.log.Warn("shared number opt-out failed", zap.Error(err))
	}
}

// publishPoolInbound hands a shared-number message to the asker. current is the business the
// person is in a chat with, "" for none, and sure whether they replied to its own message. False
// means the asker does not have it: a file with no words in an ongoing chat, or a failed publish.
func (h *WebhookHandler) publishPoolInbound(phoneNumberID string, m waInboundMessage, text, contactName, current string, sure bool) bool {
	if text == "" && (current != "" || !mediaMessages[m.Type]) {
		return false
	}
	p := assistantInbound(phoneNumberID, m, text, contactName)
	if current != "" {
		p["tenant_id"], p["sure"] = current, sure
	}
	return broadcasts.PublishEvent(h.assistantNC, h.log, SubjectWhatsAppPoolInbound, "whatsapp.pool_inbound", nil, uuid.New(), p)
}

// PublishSharedInbound hands on what a person wrote to a business on the shared number, once it
// is in that business's inbox. canReply is false when the business has no credits to answer.
func (h *WebhookHandler) PublishSharedInbound(ctx context.Context, tenantID uuid.UUID, m wapool.Inbound, canReply bool) {
	if m.Text == "" {
		return
	}
	event := tenantInbound(tenantID, m.PhoneNumberID, waInboundMessage{ID: m.MessageID, From: m.From, Type: m.Type}, m.Text, m.ContactName)
	event["shared_number"], event["can_reply"], event["connected_as"] = true, canReply, m.ConnectedAs
	event["staff_answering"] = h.inbox != nil && h.inbox.StaffAnswering(ctx, tenantID, m.From)
	broadcasts.PublishEvent(h.assistantNC, h.log, SubjectWhatsAppTenantInbound, "whatsapp.tenant_inbound", &tenantID, uuid.New(), event)
	if !canReply {
		broadcasts.PublishEvent(h.assistantNC, h.log, SubjectWhatsAppNoCredits, "whatsapp.no_credits", &tenantID, uuid.New(), event)
	}
}
