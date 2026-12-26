package events

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"go.uber.org/zap"

	"github.com/bengobox/notifications-api/internal/messaging"
)

// outboxParkedTemplate is the platform-ops email for <service>.outbox.parked.
const outboxParkedTemplate = "platform/outbox_parked"

// outboxParkedMessage builds the email for a service that gave up on an event (shared-events
// ParkedAlert). All alerts of one service in one hour carry the same event id, so they are one email.
func outboxParkedMessage(raw []byte, to []string) (messaging.Message, error) {
	var e struct {
		ID       string `json:"id"`
		TenantID string `json:"tenant_id"`
		Payload  struct {
			Service   string `json:"service"`
			EventID   string `json:"event_id"`
			EventType string `json:"event_type"`
			Reason    string `json:"reason"`
			CreatedAt string `json:"created_at"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(raw, &e); err != nil {
		return messaging.Message{}, err
	}
	p := e.Payload
	if e.ID == "" || p.Service == "" {
		return messaging.Message{}, fmt.Errorf("no event id or service")
	}
	return messaging.Message{
		TenantID:    e.TenantID,
		Channel:     "email",
		TemplateID:  outboxParkedTemplate,
		SenderScope: messaging.SenderScopePlatform,
		Target:      messaging.TargetPlatformAdmin,
		To:          to,
		Data: map[string]any{"service": p.Service, "event_id": p.EventID, "event_type": p.EventType,
			"reason": p.Reason, "created_at": p.CreatedAt},
		Metadata:       map[string]any{"subject": fmt.Sprintf("%s could not deliver an event: %s", p.Service, p.EventType)},
		RequestID:      uuid.NewString(),
		IdempotencyKey: "outbox-parked-" + e.ID,
		QueuedAt:       time.Now(),
	}, nil
}

// handleOutboxParked emails the platform alert recipients. The event was parked, so whatever depended on
// it (a reminder, a receipt, a ledger entry in another service) has not happened.
func (s *Subscriber) handleOutboxParked(msg *nats.Msg) {
	to := s.platformAlertRecipients()
	if len(to) == 0 {
		_ = msg.Ack() // alert deliberately disabled
		return
	}
	m, err := outboxParkedMessage(msg.Data, to)
	if err != nil {
		s.log.Warn("outbox_parked: unreadable alert", zap.Error(err))
		_ = msg.Ack() // it will never parse; retrying is pointless
		return
	}
	if _, err := messaging.Publish(context.Background(), s.nc, s.cfg, m); err != nil {
		s.log.Error("outbox_parked: alert not queued", zap.Error(err))
		_ = msg.NakWithDelay(30 * time.Second)
		return
	}
	_ = msg.Ack()
}
