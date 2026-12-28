package whatsappinbox

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/bengobox/notifications-api/internal/ent/whatsappconversation"
	"github.com/bengobox/notifications-api/internal/ent/whatsappmessage"
)

// staffWindow is how long after a person's own reply the chat counts as theirs.
const staffWindow = 12 * time.Hour

// StaffAnswering reports whether somebody at the business replied to this customer by hand
// lately, so the assistant leaves the chat to them.
func (s *Service) StaffAnswering(ctx context.Context, tenantID uuid.UUID, phone string) bool {
	ok, err := s.client.WhatsAppMessage.Query().Where(
		whatsappmessage.TenantID(tenantID),
		whatsappmessage.DirectionEQ(whatsappmessage.DirectionOutbound),
		whatsappmessage.SentByUserIDNotNil(),
		whatsappmessage.CreatedAtGT(time.Now().Add(-staffWindow)),
		whatsappmessage.HasConversationWith(
			whatsappconversation.TenantID(tenantID),
			whatsappconversation.CustomerWaID(NormalizeWaID(phone)),
		),
	).Exist(ctx)
	return err == nil && ok
}

// RecordSent puts a message the platform sent for the business (the assistant's answer, a
// follow-up) in its chat with that customer, so whoever opens the inbox sees what was already
// said. sent_by_user_id stays empty: no person wrote it. A customer with no chat gets none.
func RecordSent(ctx context.Context, db *pgxpool.Pool, tenantID uuid.UUID, phone, body, waMessageID string) error {
	if db == nil || body == "" || waMessageID == "" {
		return nil
	}
	_, err := db.Exec(ctx, `
		WITH chat AS (
			SELECT id FROM whats_app_conversations
			WHERE tenant_id = $1 AND customer_wa_id = $2
			ORDER BY last_message_at DESC LIMIT 1
		), msg AS (
			INSERT INTO whats_app_messages (id, tenant_id, conversation_id, direction, message_type, body, wa_message_id, status, created_at)
			SELECT $3::uuid, $1, chat.id, 'outbound', 'text', $4::text, $5::text, 'sent', now() FROM chat
			ON CONFLICT (wa_message_id) DO NOTHING
			RETURNING conversation_id
		)
		UPDATE whats_app_conversations SET last_message_at = now(), last_message_preview = $6, updated_at = now()
		WHERE id IN (SELECT conversation_id FROM msg)`,
		tenantID, NormalizeWaID(phone), uuid.New(), body, waMessageID, truncateRunes(body, 140))
	return err
}
