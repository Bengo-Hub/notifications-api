package main

import (
	"testing"

	"go.uber.org/zap"

	"github.com/bengobox/notifications-api/internal/messaging"
)

func TestWithDeliveryCorrelation(t *testing.T) {
	m := messaging.Correlate(nil, messaging.Reference{Service: "treasury", Type: "invoice", ID: "inv-1"})
	if m["source_service"] != "treasury" || m["reference_type"] != "invoice" || m["reference_id"] != "inv-1" {
		t.Fatalf("meta = %v", m)
	}
	keep := messaging.Correlate(map[string]any{"subject": "Invoice"}, messaging.Reference{Service: "treasury", Type: "invoice"})
	if _, tagged := messaging.ReferenceOf(keep); tagged || keep["subject"] != "Invoice" {
		t.Fatalf("an empty reference must not tag the message: %v", keep)
	}
	// Uncorrelated messages and a missing connection publish nothing (and do not panic).
	publishDeliveryStatus(nil, messaging.Message{Metadata: m}, "sent", nil, zap.NewNop())
}
