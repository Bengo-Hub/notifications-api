package whatsappinbox

import (
	"context"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/bengobox/notifications-api/internal/ent"
	"github.com/bengobox/notifications-api/internal/ent/whatsappconversation"
	"github.com/bengobox/notifications-api/internal/ent/whatsappmessage"
)

const (
	maxWaitingChats = 50
	// maxWaitingLines is how many of a person's last messages one answer covers.
	maxWaitingLines = 5
)

// WaitingChat is a chat whose customer wrote last and got no answer. Text is what they wrote since
// the business's last message, and MessageID is their latest message.
type WaitingChat struct {
	MessageID, From, ContactName, Text string
}

// WaitingChats are the business's unanswered chats on one number that WhatsApp still lets it
// reply to, latest first. A reply that failed to send is no answer.
func (s *Service) WaitingChats(ctx context.Context, tenantID uuid.UUID, phoneNumberID string) ([]WaitingChat, error) {
	since := time.Now().Add(-ReplyWindow)
	convs, err := s.client.WhatsAppConversation.Query().Where(
		whatsappconversation.TenantID(tenantID),
		whatsappconversation.PhoneNumberID(phoneNumberID),
		whatsappconversation.LastInboundAtGT(since),
	).Order(ent.Desc(whatsappconversation.FieldLastInboundAt)).Limit(maxWaitingChats).All(ctx)
	if err != nil || len(convs) == 0 {
		return nil, err
	}
	ids := make([]uuid.UUID, len(convs))
	for i, c := range convs {
		ids[i] = c.ID
	}
	msgs, err := s.client.WhatsAppMessage.Query().Where(
		whatsappmessage.TenantID(tenantID),
		whatsappmessage.ConversationIDIn(ids...),
		whatsappmessage.CreatedAtGT(since),
		whatsappmessage.StatusNEQ("failed"),
	).Order(ent.Asc(whatsappmessage.FieldCreatedAt)).All(ctx)
	if err != nil {
		return nil, err
	}
	unanswered := map[uuid.UUID][]*ent.WhatsAppMessage{}
	for _, m := range msgs {
		switch {
		case m.Direction == whatsappmessage.DirectionOutbound:
			delete(unanswered, m.ConversationID)
		case m.Body != inboundPlaceholder(m.MessageType): // a photo or voice note with no words
			unanswered[m.ConversationID] = append(unanswered[m.ConversationID], m)
		}
	}
	var out []WaitingChat
	for _, c := range convs {
		lines := unanswered[c.ID]
		if len(lines) == 0 {
			continue
		}
		lines = lines[max(0, len(lines)-maxWaitingLines):]
		texts := make([]string, len(lines))
		for i, m := range lines {
			texts[i] = m.Body
		}
		out = append(out, WaitingChat{MessageID: lines[len(lines)-1].WaMessageID, From: c.CustomerWaID,
			ContactName: c.CustomerName, Text: strings.Join(texts, "\n")})
	}
	return out, nil
}
