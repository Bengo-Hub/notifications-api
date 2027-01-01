package main

import (
	"encoding/json"
	"strings"
	"testing"
)

// changedEvent is ordering.order.items_changed as ordering-backend sends it (itemsChangedPayload):
// a pizza swapped for a pasta, one juice less.
func changedEvent(t *testing.T, money string) map[string]interface{} {
	t.Helper()
	var data map[string]interface{}
	if err := json.Unmarshal([]byte(`{
		"order_id": "o1", "order_number": "000042", "revision": 1, "currency": "KES", "customer_name": "Amina", "tenant_slug": "urban-loft",
		"removed": [{"line_id": "a", "name": "Pizza", "quantity": 1}, {"line_id": "b", "name": "Juice", "quantity": 1}],
		"added": [{"line_id": "c", "name": "Pasta", "quantity": 1}],
		`+money+`}`), &data); err != nil {
		t.Fatal(err)
	}
	return data
}

func TestChangedOrderMessageSaysWhatHappensWithTheMoney(t *testing.T) {
	m := orderMappings["ordering.order.items_changed"]
	for name, c := range map[string]struct{ money, note, short string }{
		"cheaper, refund": {`"grand_total": 1200, "amount_due": 0, "settlement": {"kind": "refund", "amount": 200}`,
			"KES 200 will be refunded to you.", "KES 200 to be refunded"},
		"cheaper, store credit": {`"grand_total": 1200, "amount_due": 0, "settlement": {"kind": "store_credit", "amount": 200}`,
			"KES 200 goes to your store credit.", "KES 200 to your store credit"},
		"dearer": {`"payment_status": "paid", "grand_total": 1600, "amount_due": 200, "cash_on_delivery": 200, "settlement": {"kind": "collect", "amount": 200}`,
			"KES 200 is still to pay.", "KES 200 to pay"},
		"same price": {`"grand_total": 1400, "amount_due": 0, "settlement": {"kind": "none"}`,
			"There is nothing more to pay.", "nothing more to pay"},
		"pay on collection": {`"payment_status": "cod_pending", "grand_total": 1600, "amount_due": 1600, "cash_on_delivery": 1600, "settlement": {"kind": "collect", "amount": 1600}`,
			"You pay KES 1,600 when you get your order.", "KES 1,600 to pay on receipt"},
	} {
		data := m.DataBuilder(changedEvent(t, c.money), "https://ordering.example")
		mustContain(t, name, renderEmail(t, m.TemplateID, data), "1 x Pizza, 1 x Juice", "1 x Pasta", "000042", c.note)
		if params := m.WhatsAppParams(data); params[3] != c.short {
			t.Errorf("%s: WhatsApp balance = %q, want %q", name, params[3], c.short)
		}
	}
}

func TestRefundMessageSaysTheAmountOnce(t *testing.T) {
	m := orderMappings["ordering.order.refund_paid"]
	data := m.DataBuilder(map[string]interface{}{"order_id": "o1", "order_number": "000042", "amount": 2450.0, "currency": "KES"}, "https://ordering.example")
	out := renderEmail(t, m.TemplateID, data)
	mustContain(t, "refund", out, "KES 2,450", "Hello esteemed client")
	if strings.Contains(out, "KES KES") {
		t.Fatalf("the currency shows twice:\n%s", out)
	}
	// Staff refunding an order is not yet money on its way.
	if _, mapped := orderMappings["ordering.order.refunded"]; mapped {
		t.Fatal("ordering.order.refunded must not tell the customer that the money was sent")
	}
}

// An order can be changed and refunded more than once. Each time is its own message, a repeated
// event is not.
func TestOrderMessageKeys(t *testing.T) {
	key := func(event string, data map[string]interface{}) string {
		return orderMessageKey(orderMappings[event], event, "o1", data)
	}
	first, second := map[string]interface{}{"revision": 1.0}, map[string]interface{}{"revision": 2.0}
	if a, b := key("ordering.order.items_changed", first), key("ordering.order.items_changed", second); a == b || a != "order-ordering.order.items_changed-o1-1" {
		t.Errorf("change keys %q and %q", a, b)
	}
	if a, b := key("ordering.order.refund_paid", map[string]interface{}{"transaction_id": "t1"}), key("ordering.order.refund_paid", map[string]interface{}{"transaction_id": "t2"}); a == b {
		t.Errorf("two refunds share the key %q", a)
	}
	if a, b := key("ordering.order.delivered", nil), key("ordering.order.completed", nil); a != b || a != "order-review-o1" {
		t.Errorf("review keys %q and %q", a, b)
	}
	if got := key("ordering.order.ready", nil); got != "order-ordering.order.ready-o1" {
		t.Errorf("ready key %q", got)
	}
}

func TestTreasuryRefundMessages(t *testing.T) {
	online := map[string]any{"reference_type": "order", "transaction_id": "t1"}
	if !orderingOwnsRefundMessage("refund.completed", online) {
		t.Error("the refund of an online order is told by ordering, with the order number and the phone")
	}
	if orderingOwnsRefundMessage("refund.completed", map[string]any{"reference_type": "pos_order"}) || orderingOwnsRefundMessage("payment.succeeded", online) {
		t.Error("only refunds of online orders are left to ordering")
	}
	if a, b := treasuryMessageKey("refund.completed", "intent", online), treasuryMessageKey("refund.completed", "intent", map[string]any{"transaction_id": "t2"}); a == b {
		t.Errorf("two refunds of one payment share the key %q", a)
	}
	if got := treasuryMessageKey("payment.succeeded", "intent", online); got != "treasury-payment.succeeded-intent" {
		t.Errorf("payment key %q", got)
	}
}
