package handlers

import (
	"context"

	"github.com/Bengo-Hub/httpware/pii"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/bengobox/notifications-api/internal/ent/serviceconfig"
	"github.com/bengobox/notifications-api/internal/modules/broadcasts"
	"github.com/bengobox/notifications-api/internal/modules/whatsappinbox"
	"github.com/bengobox/notifications-api/internal/modules/wapool"
)

// SubjectWhatsAppPoolInbound carries a message on the shared number that belongs to no business
// yet, for MarketFlow to ask the person which one they mean. It carries no tenant data.
const SubjectWhatsAppPoolInbound = "notifications.whatsapp.pool_inbound"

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

func (h *WebhookHandler) publishPoolInbound(phoneNumberID string, m waInboundMessage, text, contactName string) {
	if h.assistantNC == nil || text == "" {
		return
	}
	broadcasts.PublishEvent(h.assistantNC, h.log, SubjectWhatsAppPoolInbound, "whatsapp.pool_inbound", nil, uuid.New(),
		assistantInbound(phoneNumberID, m, text, contactName))
}
