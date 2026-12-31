package main

import (
	"github.com/nats-io/nats.go"
	"go.uber.org/zap"

	"github.com/bengobox/notifications-api/internal/messaging"
	"github.com/bengobox/notifications-api/internal/modules/deliverystatus"
)

// publishDeliveryStatus tells the producing service what became of a correlated message: sent,
// failed after the fallback provider, or skipped. Messages without a correlation publish nothing.
func publishDeliveryStatus(nc *nats.Conn, msg messaging.Message, status string, reason error, logg *zap.Logger) {
	ref, ok := messaging.ReferenceOf(msg.Metadata)
	if !ok {
		return
	}
	deliverystatus.Publish(nc, deliverystatus.Outcome{TenantID: msg.TenantID, Reference: ref, Channel: msg.Channel, Template: msg.TemplateID,
		Recipients: msg.To, Status: status, RequestID: msg.RequestID, Reason: deliveryReason(reason)}, logg)
}
