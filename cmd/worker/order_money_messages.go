package main

import (
	"fmt"
	"strings"
)

// changedLineNames turns the removed or added lines of ordering.order.items_changed into
// "2 x Juice, 1 x Pasta".
func changedLineNames(v interface{}) string {
	lines, _ := v.([]interface{})
	names := make([]string, 0, len(lines))
	for _, l := range lines {
		line, _ := l.(map[string]interface{})
		name, _ := line["name"].(string)
		if name = strings.TrimSpace(name); name == "" {
			continue
		}
		qty, _ := line["quantity"].(float64)
		names = append(names, fmt.Sprintf("%g x %s", max(qty, 1), name))
	}
	return strings.Join(names, ", ")
}

// changedOrderBalance says what a change of items means for the customer's money: note is the
// sentence for email and SMS, short the value of the WhatsApp template's "Balance" line.
//
// settlement.kind is ordering-backend's: refund, store_credit, collect or none. collect is both the
// balance of a paid order, which can be paid online, and the total of a pay on collection order,
// which cannot; payment_status tells them apart.
func changedOrderBalance(data map[string]interface{}) (note, short string) {
	settlement, _ := data["settlement"].(map[string]interface{})
	kind, _ := settlement["kind"].(string)
	amount := formatMoney(settlement["amount"], data["currency"])
	positive := func(v interface{}) bool { f, _ := v.(float64); return f > 0 }

	switch {
	case kind == "refund" && positive(settlement["amount"]):
		return amount + " will be refunded to you.", amount + " to be refunded"
	case kind == "store_credit" && positive(settlement["amount"]):
		return amount + " goes to your store credit.", amount + " to your store credit"
	case data["payment_status"] == "paid" && positive(data["amount_due"]):
		due := formatMoney(data["amount_due"], data["currency"])
		return due + " is still to pay. Pay on the order page or when you get your order.", due + " to pay"
	case positive(data["amount_due"]):
		due := formatMoney(data["amount_due"], data["currency"])
		return "You pay " + due + " when you get your order.", due + " to pay on receipt"
	}
	return "There is nothing more to pay.", "nothing more to pay"
}

// itemsChangedData builds the "your order was changed" message.
func itemsChangedData(data map[string]interface{}, orderAppURL string) map[string]interface{} {
	note, short := changedOrderBalance(data)
	return map[string]interface{}{
		"name":          data["customer_name"],
		"order_id":      data["order_id"],
		"order_number":  data["order_number"],
		"removed":       changedLineNames(data["removed"]),
		"added":         changedLineNames(data["added"]),
		"total_amount":  formatMoney(data["grand_total"], data["currency"]),
		"balance_note":  note,
		"balance_short": short,
		"order_link":    orderLink(data, orderAppURL),
	}
}

// refundPaidData builds the refund message of an online order. ordering sends the event only when
// the money has gone out, with the amount of that refund.
func refundPaidData(data map[string]interface{}, orderAppURL string) map[string]interface{} {
	return map[string]interface{}{
		"name":         clientName(data["customer_name"]),
		"order_id":     data["order_id"],
		"order_number": data["order_number"],
		"amount":       formatMoney(data["amount"], data["currency"]),
		"reason":       data["reason"],
		"order_link":   orderLink(data, orderAppURL),
	}
}

// orderMessageKey is the idempotency key of an order message. By default an order gets each kind of
// message once. IdempotencyScope lets two kinds share one key, IdempotencyField tells apart the
// messages of one kind that can repeat for an order (each change of items, each refund).
func orderMessageKey(mapping orderNotificationMapping, evtType, orderID string, data map[string]interface{}) string {
	scope := evtType
	if mapping.IdempotencyScope != "" {
		scope = mapping.IdempotencyScope
	}
	key := fmt.Sprintf("order-%s-%s", scope, orderID)
	if mapping.IdempotencyField != "" {
		key += fmt.Sprintf("-%v", data[mapping.IdempotencyField])
	}
	return key
}

// orderingOwnsRefundMessage reports whether a treasury refund belongs to an online order.
// ordering-backend tells that customer itself (ordering.order.refund_paid): it knows the order
// number, the phone and the order page, which treasury's event does not carry.
func orderingOwnsRefundMessage(eventType string, payload map[string]any) bool {
	refType, _ := payload["reference_type"].(string)
	return eventType == "refund.completed" && refType == "order"
}

// treasuryMessageKey is the idempotency key of a treasury message. A payment can be refunded in
// parts, so each refund has its own key, and so has each budget alert.
func treasuryMessageKey(eventType, aggregateID string, payload map[string]any) string {
	if eventType == budgetThresholdEvent || eventType == salesBehindTargetEvent {
		return budgetAlertKey(eventType, payload)
	}
	id := aggregateID
	if eventType == "refund.completed" {
		if txn, _ := payload["transaction_id"].(string); txn != "" {
			id = txn
		}
	}
	return fmt.Sprintf("treasury-%s-%s", eventType, id)
}
