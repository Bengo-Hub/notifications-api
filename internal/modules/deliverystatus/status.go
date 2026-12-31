// Package deliverystatus tells the service that asked for a message how it went. The worker reports
// what happened when it sent the message, the API a bounce the mail server reports later.
package deliverystatus

import (
	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"go.uber.org/zap"

	eventslib "github.com/Bengo-Hub/shared-events"

	"github.com/bengobox/notifications-api/internal/messaging"
)

// Subject carries the outcome of a message that named a source document.
const Subject = "notifications.delivery.status"

// Outcomes. Bounced can follow Sent: the recipient's mail server refused the message afterwards.
const (
	Sent    = "sent"
	Failed  = "failed"
	Skipped = "skipped" // never sent: no usable address, or the notice is switched off
	Bounced = "bounced"
)

// Outcome is what became of one message.
type Outcome struct {
	TenantID   string
	Reference  messaging.Reference
	Channel    string
	Template   string
	Recipients []string
	Status     string
	RequestID  string
	Reason     string // why it was not sent, "" when it was
}

func (o Outcome) payload() map[string]any {
	p := map[string]any{
		"tenant_id": o.TenantID, messaging.MetaSourceService: o.Reference.Service, messaging.MetaReferenceType: o.Reference.Type,
		messaging.MetaReferenceID: o.Reference.ID, "channel": o.Channel, "template": o.Template, "recipients": o.Recipients,
		"status": o.Status, "request_id": o.RequestID,
	}
	if o.Reason != "" {
		p["error"] = o.Reason
	}
	return p
}

// Publish reports an outcome. Best effort: a failed publish is logged, never retried into a second
// send.
func Publish(nc *nats.Conn, o Outcome, log *zap.Logger) {
	if nc == nil {
		return
	}
	tenantID, _ := uuid.Parse(o.TenantID)
	ev := eventslib.NewEvent("delivery.status", "notification", uuid.New(), tenantID, o.payload())
	data, err := ev.ToJSON()
	if err != nil {
		return
	}
	js, err := nc.JetStream()
	if err != nil {
		log.Warn("delivery status: jetstream unavailable", zap.Error(err))
		return
	}
	out := nats.NewMsg(Subject)
	out.Data = data
	out.Header = nats.Header{}
	out.Header.Set("event-id", ev.ID.String())
	if _, err := js.PublishMsg(out); err != nil {
		log.Warn("delivery status: publish failed", zap.String("reference_id", o.Reference.ID), zap.Error(err))
	}
}
