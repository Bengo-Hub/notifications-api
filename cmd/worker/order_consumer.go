package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"

	eventslib "github.com/Bengo-Hub/shared-events"
	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"go.uber.org/zap"

	"github.com/bengobox/notifications-api/internal/config"
	"github.com/bengobox/notifications-api/internal/contacts"
	"github.com/bengobox/notifications-api/internal/messaging"
	"github.com/bengobox/notifications-api/internal/modules/preferences"
	"github.com/bengobox/notifications-api/internal/moneyfmt"
)

// orderEvent is the CloudEvents envelope from ordering-service.
// Ordering-backend publishes CloudEvents with "type"/"tenantId"/"data" fields
// (not shared-events "event_type"/"aggregate_type"/"tenant_id"/"payload").
type orderEvent struct {
	ID       string                 `json:"id"`
	Type     string                 `json:"type"`
	TenantID string                 `json:"tenantId"`
	Data     map[string]interface{} `json:"data"`
	// shared-events fallback fields (for forward compatibility)
	EventType     string                 `json:"event_type"`
	AggregateType string                 `json:"aggregate_type"`
	FallbackTID   string                 `json:"tenant_id"`
	Payload       map[string]interface{} `json:"payload"`
}

// resolvedType returns the event type, preferring CloudEvents "type" over shared-events "event_type".
func (e *orderEvent) resolvedType() string {
	if e.Type != "" {
		return e.Type
	}
	if e.AggregateType != "" && e.EventType != "" {
		return e.AggregateType + "." + e.EventType
	}
	return e.EventType
}

// resolvedTenantID returns the tenant ID from whichever field is populated.
func (e *orderEvent) resolvedTenantID() string {
	if e.TenantID != "" {
		return e.TenantID
	}
	return e.FallbackTID
}

// resolvedData returns the event data from whichever field is populated.
func (e *orderEvent) resolvedData() map[string]interface{} {
	if e.Data != nil {
		return e.Data
	}
	return e.Payload
}

// orderNotificationMapping maps event types to notification details.
type orderNotificationMapping struct {
	TemplateID   string
	EmailSubject string
	DataBuilder  func(data map[string]interface{}, orderAppURL string) map[string]interface{}
	// IdempotencyScope, when non-empty, overrides the default per-event-type
	// idempotency key with "order-<scope>-<orderID>". Distinct event types that
	// should produce a single deduplicated email share the same scope. The review
	// email is sent on BOTH ordering.order.delivered (delivery orders terminate at
	// "delivered") and ordering.order.completed (pickup/dine-in terminate at
	// "completed"); since the state machine also allows delivered→completed, an order
	// can emit both events — the shared "review" scope ensures only one review email.
	IdempotencyScope string
	// IdempotencyField names the event field that sets apart messages of one kind that can repeat
	// for an order (orderMessageKey).
	IdempotencyField string
	// WhatsAppTemplate, when non-empty, is the Meta-approved template name (see
	// internal/whatsapp/templatesync/templates.json) used for this notification's WhatsApp
	// send instead of the freeform text render. Meta only allows freeform business-initiated
	// text within an active 24h customer-service window; nearly every order notification is
	// sent outside that window, so without this every WhatsApp send here silently required the
	// customer to have messaged first. Left empty, the send falls back to freeform text (still
	// correct within an open window).
	WhatsAppTemplate string
	// WhatsAppParams builds the ordered {{1}}, {{2}}, ... positional values for WhatsAppTemplate
	// from the same msgData map DataBuilder already produced, in the exact order Meta's approved
	// template body expects them (see templates.json's "body"/"example" for each template name).
	// For a mapping with WhatsAppButtonTemplate set, this MUST end with the link value named by
	// WhatsAppLinkKey as its last element; the button send drops it (the link is the button).
	WhatsAppParams func(msgData map[string]interface{}) []string
	// WhatsAppButtonTemplate is the Meta-approved template with the link as a tappable URL button.
	//
	// LINK POLICY (docs/whatsapp-template-policy.md): a WhatsApp message never carries a raw URL
	// in its text. Any message with a link is sent with its "_btn" template; WhatsAppTemplate (the
	// plain sibling) is only for messages with no link at all (e.g. order_refunded). There is no
	// raw-link fallback: if the button template cannot be sent, WhatsApp is skipped for that
	// message (email/SMS still go).
	WhatsAppButtonTemplate string
	// WhatsAppLinkKey names the msgData key (e.g. "order_link", "review_link") holding the full
	// URL whose path becomes the button's dynamic suffix.
	WhatsAppLinkKey string
	// WhatsAppReviewTemplate is the two-button variant of WhatsAppButtonTemplate (order link and
	// the business's Google page, "View on Google"), sent when the business set a Google review
	// link. Until Meta approves it the approved two-button template is sent instead (superseded.go).
	WhatsAppReviewTemplate string
}

// sharedOrderingButtonPrefix is the fixed domain Meta bakes into every ordering "_btn" template's
// URL button at approval (templates.json); only the part after it varies per send.
const sharedOrderingButtonPrefix = "https://ordering.codevertexafrica.com/"

// googleReviewButtonSuffix is the Google button's path for a mapping that has a
// review template, when the business set a Google review link: "{business}/review/google", which
// the storefront forwards to that link (a template button can only open the store's domain).
// orderSuffix is the order button's path, which starts with the business slug.
func googleReviewButtonSuffix(mapping orderNotificationMapping, msgData map[string]interface{}, orderSuffix string) string {
	if mapping.WhatsAppReviewTemplate == "" {
		return ""
	}
	if u, _ := msgData["google_review_url"].(string); u == "" {
		return ""
	}
	slug, _, _ := strings.Cut(orderSuffix, "/")
	if slug == "" {
		return ""
	}
	return slug + "/review/google"
}

// whatsAppTemplateMetadata picks how a mapping's WhatsApp message is sent, per the link policy:
//   - a message with a link: its "_btn" template, the link path as the button suffix, never a raw
//     link in the text;
//   - a link that cannot become a button: an interactive message with a "View Order" button
//     (Meta allows it inside the customer's 24h reply window; outside it the send fails rather
//     than falling back to raw text);
//   - a message without a link: its plain template.
func whatsAppTemplateMetadata(mapping orderNotificationMapping, msgData map[string]interface{}) map[string]interface{} {
	out := map[string]interface{}{}
	if mapping.WhatsAppParams == nil {
		return out
	}
	params := mapping.WhatsAppParams(msgData)
	if mapping.WhatsAppButtonTemplate != "" && mapping.WhatsAppLinkKey != "" && len(params) > 0 {
		link := strings.TrimSpace(fmt.Sprintf("%v", msgData[mapping.WhatsAppLinkKey]))
		if suffix := buttonURLSuffix(link); suffix != "" {
			out["template_name"] = mapping.WhatsAppButtonTemplate
			out["template_language"] = "en_US"
			out["template_params"] = params[:len(params)-1] // the link is the button
			out["template_button_param"] = suffix
			if review := googleReviewButtonSuffix(mapping, msgData, suffix); review != "" {
				out["template_name"] = mapping.WhatsAppReviewTemplate
				out["template_button_params"] = []string{suffix, review}
				out["template_fallback_name"] = mapping.WhatsAppButtonTemplate
				out["template_fallback_params"] = params[:len(params)-1]
				out["template_fallback_button_param"] = suffix
			}
			return out
		}
		if strings.HasPrefix(link, "https://") {
			out["cta_button_text"] = "View Order"
			out["cta_button_url"] = link
		}
		return out
	}
	if mapping.WhatsAppTemplate != "" {
		out["template_name"] = mapping.WhatsAppTemplate
		out["template_language"] = "en_US"
		out["template_params"] = params
	}
	return out
}

// buttonURLSuffix returns the dynamic part of a "_btn" template's URL button for an order link.
// Order links are always "<base>/<tenant-slug>/orders/guest/<id>[?...]", and the shared ordering
// app serves every tenant's pages under its slug, so a tenant on its own domain gets the same
// path on the shared domain: every tenant gets a button, none gets a raw link. "" only when the
// value is not a usable link.
func buttonURLSuffix(fullURL string) string {
	fullURL = strings.TrimSpace(fullURL)
	if strings.HasPrefix(fullURL, sharedOrderingButtonPrefix) {
		return strings.TrimPrefix(fullURL, sharedOrderingButtonPrefix)
	}
	u, err := url.Parse(fullURL)
	if err != nil || u.Host == "" {
		return ""
	}
	suffix := strings.TrimPrefix(u.EscapedPath(), "/")
	if suffix == "" {
		return ""
	}
	if u.RawQuery != "" {
		suffix += "?" + u.RawQuery
	}
	return suffix
}

// waParam coerces a DataBuilder-produced value into a display string for a WhatsApp template
// positional parameter, falling back to def when empty/nil — Meta rejects an empty-string
// parameter, so every position must resolve to something visible.
func waParam(v interface{}, def string) string {
	s := fmt.Sprintf("%v", v)
	if v == nil || s == "" || s == "<nil>" {
		return def
	}
	return s
}

// formatMoney renders a raw amount + ISO currency code as "KES 2,450" (thousands-separated,
// no decimals when whole, 2 decimals otherwise) — matching the format Meta's approved order
// templates were drafted and approved against (see templates.json's "example" values). Amounts
// arrive as float64 off the wire (encoding/json decodes all JSON numbers that way).
// formatEventTime shows an RFC3339 time from an event as a date and time in Kenya (EAT), e.g.
// "12 Nov 2026, 6:00 PM". Ordering sends scheduled_for as a raw time.Time, which customers read as
// "2026-11-12T15:00:00Z". A value that does not parse is returned as it is.
func formatEventTime(v interface{}) string {
	s, _ := v.(string)
	if s == "" {
		return ""
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return s
	}
	return t.In(time.FixedZone("EAT", 3*3600)).Format("02 Jan 2006, 3:04 PM")
}

func formatMoney(amount interface{}, currency interface{}) string {
	amt, _ := amount.(float64)
	cur, _ := currency.(string)
	return moneyfmt.Format(amt, cur)
}

// orderAppBaseURL returns the ordering app URL for building "View Order" links.
func orderAppBaseURL(tenantSlug, tenantWebsite string) string {
	return serviceURLWithSlug("NOTIFICATIONS_ORDERING_APP_URL", tenantSlug, tenantWebsite)
}

// orderLink builds the public "View Order" URL for customer emails. It points at the
// tenant-scoped guest order page ({app}/{slug}/orders/guest/{id}), which opens without
// a login for both guest and authenticated-user orders — the unguessable order UUID is
// the access capability. orderAppURL may or may not already carry the slug (per-tenant
// config), so the slug is only appended when missing to avoid a doubled segment.
func orderLink(data map[string]interface{}, orderAppURL string) string {
	orderID, _ := data["order_id"].(string)
	slug, _ := data["tenant_slug"].(string)
	base := strings.TrimRight(orderAppURL, "/")
	if slug != "" && !strings.HasSuffix(base, "/"+slug) {
		base = base + "/" + slug
	}
	return fmt.Sprintf("%s/orders/guest/%s", base, orderID)
}

// reviewEmailDataBuilder builds the data for the post-delivery review/rating email.
// Shared by both ordering.order.completed (pickup/dine-in) and ordering.order.delivered
// (delivery), so the "Leave a rating / review" link is identical regardless of which
// terminal event fires.
func reviewEmailDataBuilder(data map[string]interface{}, orderAppURL string) map[string]interface{} {
	return map[string]interface{}{
		"name": clientName(data["customer_name"]),
		// order.completed (pickup/dine-in) carries no delivered_at; the delivered_at line in
		// order_delivered.html is guarded with {{ if }} specifically so this is fine when empty.
		"delivered_at": data["delivered_at"],
		"order_number": data["order_number"],
		"order_id":     data["order_id"],
		"order_link":   orderLink(data, orderAppURL),
		"review_link":  orderLink(data, orderAppURL) + "?rate=1",
		// The business's "Review us on Google" link, set on ordering's staff integrations
		// page. Email only: WhatsApp keeps its one approved button to the order page, which
		// shows the Google button too.
		"google_review_url": googleReviewURL(data),
	}
}

// googleReviewURL returns the event's google_review_url when it is an https link, else "".
func googleReviewURL(data map[string]interface{}) string {
	u, _ := data["google_review_url"].(string)
	u = strings.TrimSpace(u)
	if !strings.HasPrefix(u, "https://") {
		return ""
	}
	return u
}

var orderMappings = map[string]orderNotificationMapping{
	"ordering.order.created": {
		TemplateID: "ordering/order_placed",
		// Sent when the order is placed, which can be before an online payment lands or before the
		// outlet checks a manual M-Pesa code, so it must not claim the order is confirmed.
		EmailSubject: "We have received your order",
		DataBuilder: func(data map[string]interface{}, orderAppURL string) map[string]interface{} {
			return mergeDetails(map[string]interface{}{
				"name":                clientName(data["customer_name"]),
				"order_id":            data["order_id"],
				"order_number":        data["order_number"],
				"total_amount":        formatMoney(data["total_amount"], data["currency"]),
				"estimated_prep_time": data["estimated_prep_time"],
				"delivery_address":    data["delivery_address"],
				"order_link":          orderLink(data, orderAppURL),
				// "Pay Now" deep-link to the public guest order page with the Pay-Now modal
				// auto-opened (?pay=1). The order.created event carries no payment-status flag,
				// so we always provide the link; if the order is already paid the guest page
				// simply shows the order without prompting for payment.
				"pay_link": orderLink(data, orderAppURL) + "?pay=1",
				// Proof-of-delivery code (6-digit); empty for non-delivery orders.
				// The template only renders the PoD block when this is non-empty.
				"pod_code": data["pod_code"],
				// Pickup orders: the code to show at the counter (never labelled as a rider code).
				"collection_code": data["collection_code"],
				// Delivery area, distance and fee; a distance-priced delivery also asks the customer
				// to check them (the template only renders the block when these are present).
			}, orderDeliveryDetails(data))
		},
		// "Order received" (the outlet has not accepted it yet under manual acceptance). The older
		// placed templates say "has been confirmed", which is not true at this point; they remain
		// only as the fallback while ordering_order_received_v1 is in Meta review.
		WhatsAppButtonTemplate: "ordering_order_received_v1_btn",
		WhatsAppLinkKey:        "order_link",
		WhatsAppParams: func(d map[string]interface{}) []string {
			return []string{
				waParam(d["name"], "there"),
				waParam(d["order_number"], "your order"),
				waParam(d["total_amount"], "-"),
				waParam(d["order_link"], "-"),
			}
		},
	},
	// The outlet accepted the order (manual acceptance) or it was accepted automatically.
	"ordering.order.confirmed": {
		TemplateID:   "ordering/order_accepted",
		EmailSubject: "Your order has been accepted",
		DataBuilder: func(data map[string]interface{}, orderAppURL string) map[string]interface{} {
			return map[string]interface{}{
				"name":            clientName(data["customer_name"]),
				"order_id":        data["order_id"],
				"order_number":    data["order_number"],
				"order_link":      orderLink(data, orderAppURL),
				"collection_code": data["collection_code"],
			}
		},
		WhatsAppButtonTemplate: "ordering_order_accepted_v1_btn",
		WhatsAppLinkKey:        "order_link",
		WhatsAppParams: func(d map[string]interface{}) []string {
			return []string{
				waParam(d["name"], "there"),
				waParam(d["order_number"], "your order"),
				waParam(d["order_link"], "-"),
			}
		},
	},
	"ordering.order.ready": {
		TemplateID:   "ordering/order_ready",
		EmailSubject: "Your order is ready",
		DataBuilder: func(data map[string]interface{}, orderAppURL string) map[string]interface{} {
			return map[string]interface{}{
				"name":         clientName(data["customer_name"]),
				"order_id":     data["order_id"],
				"order_number": data["order_number"],
				"order_link":   orderLink(data, orderAppURL),
			}
		},
		WhatsAppButtonTemplate: "ordering_order_ready_v3_btn",
		WhatsAppLinkKey:        "order_link",
		WhatsAppParams: func(d map[string]interface{}) []string {
			return []string{
				waParam(d["name"], "there"),
				waParam(d["order_number"], "your order"),
				waParam(d["order_link"], ""),
			}
		},
	},
	"ordering.order.out_for_delivery": {
		TemplateID:   "ordering/order_out_for_delivery",
		EmailSubject: "Your order is out for delivery",
		DataBuilder: func(data map[string]interface{}, orderAppURL string) map[string]interface{} {
			return map[string]interface{}{
				"name":         clientName(data["customer_name"]),
				"order_id":     data["order_id"],
				"order_number": data["order_number"],
				"rider_name":   data["rider_name"],
				"rider_phone":  data["rider_phone"],
				"order_link":   orderLink(data, orderAppURL),
				"track_link":   orderLink(data, orderAppURL),
				// The delivery code again, for customers who only look at the latest message.
				"pod_code": data["pod_code"],
			}
		},
		WhatsAppButtonTemplate: "ordering_order_out_for_delivery_v3_btn",
		WhatsAppLinkKey:        "track_link",
		WhatsAppParams: func(d map[string]interface{}) []string {
			return []string{
				waParam(d["name"], "there"),
				waParam(d["order_number"], "your order"),
				waParam(d["rider_name"], "your rider"),
				waParam(d["rider_phone"], "-"),
				waParam(d["track_link"], ""),
			}
		},
	},
	// Pickup/dine-in orders terminate at "completed" and get the review/rating email. Worded as
	// complete, not delivered: the customer collected it or ate in. The WhatsApp templates are the
	// 17 November 2026 rewrites without "enjoy" and "thank you for choosing" (policy section 3)
	// and with factual buttons ("View Order", "View on Google") in place of "Leave Feedback" and
	// "Review us on Google" (section 3b); until Meta approves them each send falls back to
	// completed v1/v2 and delivered v3/v4 (internal/providers/whatsapp/superseded.go).
	"ordering.order.completed": {
		TemplateID:             "ordering/order_completed",
		EmailSubject:           "Your order is complete",
		DataBuilder:            reviewEmailDataBuilder,
		IdempotencyScope:       "review",
		WhatsAppButtonTemplate: "ordering_order_completed_v5_btn",
		WhatsAppReviewTemplate: "ordering_order_completed_v6_btn",
		WhatsAppLinkKey:        "review_link",
		WhatsAppParams: func(d map[string]interface{}) []string {
			return []string{
				waParam(d["name"], "there"),
				waParam(d["order_number"], "your order"),
				waParam(d["review_link"], ""),
			}
		},
	},
	// DELIVERY orders terminate at "delivered" (they never reach "completed"), so the
	// review/rating email must also fire here — using the same template, subject, and
	// builder as completed. The shared "review" idempotency scope prevents a second
	// review email if an order emits both delivered and completed (delivered→completed
	// is a permitted transition).
	"ordering.order.delivered": {
		TemplateID:             "ordering/order_delivered",
		EmailSubject:           "Your order has been delivered",
		DataBuilder:            reviewEmailDataBuilder,
		IdempotencyScope:       "review",
		WhatsAppButtonTemplate: "ordering_order_delivered_v7_btn",
		WhatsAppReviewTemplate: "ordering_order_delivered_v8_btn",
		WhatsAppLinkKey:        "review_link",
		WhatsAppParams: func(d map[string]interface{}) []string {
			return []string{
				waParam(d["name"], "there"),
				waParam(d["order_number"], "your order"),
				waParam(d["review_link"], ""),
			}
		},
	},
	"ordering.order.cancelled": {
		TemplateID:   "ordering/order_cancelled",
		EmailSubject: "Your order has been cancelled",
		DataBuilder: func(data map[string]interface{}, orderAppURL string) map[string]interface{} {
			return map[string]interface{}{
				"name":         clientName(data["customer_name"]),
				"order_id":     data["order_id"],
				"order_number": data["order_number"],
				// The event's own field is "reason" (see OrderCancelledData in
				// ordering-backend/internal/platform/events/publisher.go) — this previously read
				// "cancel_reason", a key that was never actually present in the event payload, so
				// the cancellation reason silently never appeared in any cancellation notification.
				"cancel_reason": data["reason"],
				"order_link":    orderLink(data, orderAppURL),
			}
		},
		WhatsAppButtonTemplate: "ordering_order_cancelled_v3_btn",
		WhatsAppLinkKey:        "order_link",
		WhatsAppParams: func(d map[string]interface{}) []string {
			return []string{
				waParam(d["name"], "there"),
				waParam(d["order_number"], "your order"),
				waParam(d["cancel_reason"], "Not specified"),
				waParam(d["order_link"], ""),
			}
		},
	},
	// The outlet changed the items of a placed order. The event goes out again when the balance of a
	// change is paid, with the same revision, so that is not a second message.
	"ordering.order.items_changed": {
		TemplateID:             "ordering/order_changed",
		EmailSubject:           "Your order was changed",
		DataBuilder:            itemsChangedData,
		IdempotencyField:       "revision",
		WhatsAppButtonTemplate: "ordering_order_changed_v1_btn",
		WhatsAppLinkKey:        "order_link",
		WhatsAppParams: func(d map[string]interface{}) []string {
			return []string{
				waParam(d["name"], "there"),
				waParam(d["order_number"], "your order"),
				waParam(d["total_amount"], "-"),
				waParam(d["balance_short"], "-"),
				waParam(d["order_link"], ""),
			}
		},
	},
	// The money of a refund went out. ordering.order.refunded is not mapped on purpose: it says that
	// staff refunded the order, and the money may still have to be sent from the till.
	"ordering.order.refund_paid": {
		TemplateID:       "ordering/order_refunded",
		EmailSubject:     "Your refund has been sent",
		DataBuilder:      refundPaidData,
		IdempotencyField: "transaction_id",
		WhatsAppTemplate: "ordering_order_refunded_v3",
		WhatsAppParams: func(d map[string]interface{}) []string {
			return []string{
				waParam(d["name"], "there"),
				waParam(d["amount"], "-"),
				waParam(d["order_number"], "your order"),
				waParam(d["reason"], "As agreed with the outlet"),
			}
		},
	},
	"ordering.order.scheduled": {
		TemplateID:   "ordering/order_scheduled",
		EmailSubject: "Your order has been scheduled",
		DataBuilder: func(data map[string]interface{}, orderAppURL string) map[string]interface{} {
			return map[string]interface{}{
				"name":          clientName(data["customer_name"]),
				"order_number":  data["order_number"],
				"scheduled_for": formatEventTime(data["scheduled_for"]),
				"total_amount":  formatMoney(data["total_amount"], data["currency"]),
				"order_link":    orderLink(data, orderAppURL),
			}
		},
		WhatsAppButtonTemplate: "ordering_order_scheduled_v3_btn",
		WhatsAppLinkKey:        "order_link",
		WhatsAppParams: func(d map[string]interface{}) []string {
			return []string{
				waParam(d["name"], "there"),
				waParam(d["order_number"], "your order"),
				waParam(d["scheduled_for"], "the scheduled time"),
				waParam(d["total_amount"], "-"),
				waParam(d["order_link"], ""),
			}
		},
	},
	"ordering.order.for_pickup": {
		TemplateID:   "ordering/order_for_pickup",
		EmailSubject: "Your order is ready for pickup",
		DataBuilder: func(data map[string]interface{}, orderAppURL string) map[string]interface{} {
			return map[string]interface{}{
				"name":            clientName(data["customer_name"]),
				"order_number":    data["order_number"],
				"outlet_name":     data["outlet_name"],
				"pickup_time":     data["pickup_time"],
				"order_link":      orderLink(data, orderAppURL),
				"collection_code": data["collection_code"],
			}
		},
		WhatsAppButtonTemplate: "ordering_order_for_pickup_v3_btn",
		WhatsAppLinkKey:        "order_link",
		WhatsAppParams: func(d map[string]interface{}) []string {
			return []string{
				waParam(d["name"], "there"),
				waParam(d["order_number"], "your order"),
				waParam(d["outlet_name"], "our store"),
				waParam(d["pickup_time"], "shortly"),
				waParam(d["order_link"], ""),
			}
		},
	},
}

// orderRecipient is the customer an order notice goes to. The event's customer_email,
// customer_phone and customer_name come first: they are what the customer gave for this order.
// When one is missing and the event carries crm_contact_id, the CRM contact fills it (a signed-in
// customer's account often has no phone, but the CRM has the number they paid with). The CRM is
// only asked when something is missing. The error is set when the CRM could not answer.
//
// Order notices are transactional: nothing here looks at marketing consent or the contact's
// subscribed_email / subscribed_sms flags, and it must not.
func orderRecipient(ctx context.Context, res *contacts.Resolver, data map[string]interface{}, tenantID string, ti *tenantInfo) (contacts.Recipient, error) {
	str := func(k string) string {
		s, _ := data[k].(string)
		return strings.TrimSpace(s)
	}
	rec := contacts.Recipient{Name: str("customer_name"), Email: str("customer_email"), Phone: str("customer_phone")}
	if rec.Email != "" && rec.Phone != "" && rec.Name != "" {
		return rec, nil
	}
	contactID := contacts.ParseID(str("crm_contact_id"))
	if res == nil || contactID == uuid.Nil {
		return rec, nil
	}
	tid := contacts.ParseID(tenantID)
	if ti != nil && ti.ID != uuid.Nil {
		tid = ti.ID
	}
	fromCRM, err := res.Lookup(ctx, tid, contactID, contacts.Recipient{})
	if rec.Name == "" {
		rec.Name = fromCRM.Name
	}
	if rec.Email == "" {
		rec.Email = fromCRM.Email
	}
	if rec.Phone == "" {
		rec.Phone = fromCRM.Phone
	}
	return rec, err
}

// startOrderConsumer subscribes to ordering.order.> events and dispatches
// customer notifications for order status changes.
func startOrderConsumer(ctx context.Context, nc *nats.Conn, js nats.JetStreamContext, cfg *config.Config, tr *tenantResolver, gate *preferences.Gate, templateChannels map[string][]string, crmContacts *contacts.Resolver, logg *zap.Logger) {
	if nc == nil || js == nil {
		logg.Warn("skipping order consumer: NATS not available")
		return
	}

	handler := func(m *nats.Msg) {
		var evt orderEvent
		if err := json.Unmarshal(m.Data, &evt); err != nil {
			logg.Error("order event: unmarshal failed", zap.Error(err))
			_ = m.Ack()
			return
		}

		evtType := evt.resolvedType()
		evtTenantID := evt.resolvedTenantID()
		evtData := evt.resolvedData()

		// The business hears about an order when there is something to do: accept it (manual
		// acceptance) or, under automatic acceptance, prepare it. Never for an unpaid order.
		if businessAlertEvents[evtType] {
			if ti, err := tr.resolve(ctx, evtTenantID); err == nil {
				sendBusinessNewOrderAlert(ctx, nc, cfg, ti, evtTenantID, evtData, logg)
			}
		}

		// A failed or cancelled delivery is a staff alert only; the customer hears from the outlet.
		if evtType == orderDeliveryFailedEvent {
			if ti, err := tr.resolve(ctx, evtTenantID); err == nil {
				sendBusinessDeliveryFailedAlert(ctx, nc, cfg, ti, evtTenantID, evtData, logg)
			} else {
				logg.Warn("delivery_failed: could not resolve tenant", zap.String("tenant_id", evtTenantID), zap.Error(err))
			}
			_ = m.Ack()
			return
		}

		mapping, ok := orderMappings[evtType]
		if !ok {
			logg.Debug("order event: unhandled type, skipping", zap.String("type", evtType))
			_ = m.Ack()
			return
		}

		// Resolve tenant info for building order links
		var ti *tenantInfo
		tenantWebsite := ""
		tenantSlug := ""
		if resolved, err := tr.resolve(ctx, evtTenantID); err == nil {
			ti = resolved
			tenantWebsite = ti.Website
			tenantSlug = ti.Slug
		} else {
			logg.Warn("order event: could not resolve tenant, using empty website", zap.String("tenant_id", evtTenantID), zap.Error(err))
		}

		// The customer's email and phone: the event's own fields (what the customer typed at
		// checkout), with the CRM contact filling whatever is missing. A signed-in customer's
		// order carried only the account email, so WhatsApp never went (14 Dec 2026).
		cust, lookupErr := orderRecipient(ctx, crmContacts, evtData, evtTenantID, ti)
		email, phone := cust.Email, cust.Phone
		if email == "" && phone == "" {
			contactID, _ := evtData["crm_contact_id"].(string)
			if lookupErr != nil {
				retryCRMLookup(m, logg, "ordering", evtType, evtTenantID, contactID)
				return
			}
			logg.Warn("order event: no customer email or phone, skipping",
				zap.String("type", evtType), zap.String("crm_contact_id", contactID))
			_ = m.Ack()
			return
		}
		if name, _ := evtData["customer_name"].(string); strings.TrimSpace(name) == "" && cust.Name != "" {
			evtData["customer_name"] = cust.Name
		}

		// Use per-tenant ordering app URL when available, otherwise fall back to env/website.
		appURL := ti.ServiceURL("ordering", "NOTIFICATIONS_ORDERING_APP_URL", orderAppBaseURL(tenantSlug, tenantWebsite))

		orderID, _ := evtData["order_id"].(string)

		idempotencyKey := orderMessageKey(mapping, evtType, orderID, evtData)

		// Expose the tenant slug to DataBuilders so order/review links can target the
		// tenant-scoped public guest order page ({app}/{slug}/orders/guest/{id}).
		if tenantSlug != "" {
			evtData["tenant_slug"] = tenantSlug
		}

		// Fan out to every channel the tenant has enabled for this notification type that
		// also has a drafted template and a recipient contact — not just email. A tenant that
		// only enabled WhatsApp for order updates gets only WhatsApp; one that enabled both
		// gets both. See fanOutTargets/publishFanOut (cmd/worker/fanout.go).
		recipients := map[string]string{}
		if email != "" {
			recipients["email"] = email
		}
		if phone != "" {
			recipients["sms"] = phone
			recipients["whatsapp"] = phone
		}
		msgData := mapping.DataBuilder(evtData, appURL)
		metadata := map[string]interface{}{
			"subject":    mapping.EmailSubject,
			"service_id": "ordering",
		}
		if ti != nil {
			if code := dialCodeForCountry(ti.Country); code != "" {
				metadata["default_dial_code"] = code
			}
		}
		// Attaching template_name/template_params here only changes the WhatsApp send path
		// (deliver()'s "whatsapp" case, internal/providers/whatsapp/metacloud.go's SendWhatsApp) —
		// email/SMS/push ignore these metadata keys and keep rendering the local template as
		// before. Meta requires a pre-approved template for any business-initiated message sent
		// outside an active 24h customer-service reply window, which is true for nearly every
		// order notification; without this, WhatsApp sends here only worked when the customer had
		// messaged the business first.
		for k, v := range whatsAppTemplateMetadata(mapping, msgData) {
			metadata[k] = v
		}
		base := messaging.Message{
			TenantID:       evtTenantID,
			TemplateID:     mapping.TemplateID,
			SenderScope:    messaging.SenderScopeTenant,
			Target:         messaging.TargetCustomer,
			Data:           msgData,
			Metadata:       messaging.EventOutlet(metadata, evtData),
			IdempotencyKey: idempotencyKey,
		}
		targets := fanOutTargets(ctx, gate, templateChannels, evtTenantID, mapping.TemplateID, recipients)

		// The business "new order" alert is sent from sendBusinessNewOrderAlert when the order is
		// actionable (awaiting acceptance / confirmed), not at creation: an online-payment order is
		// created before the customer pays and may never be paid.

		sentChannels := publishFanOut(ctx, nc, cfg, base, targets, logg)
		if len(sentChannels) == 0 {
			logg.Warn("order event: no channel dispatched (none enabled/templated for this tenant+type)",
				zap.String("type", evtType),
				zap.String("order_id", orderID),
			)
			_ = m.Ack()
			return
		}

		logg.Info("order notification dispatched",
			zap.String("type", evtType),
			zap.String("template", mapping.TemplateID),
			zap.String("order_id", orderID),
			zap.Strings("channels", sentChannels),
		)
		_ = m.Ack()
	}

	eventslib.SubscribeQueueWithRebind(logg, js, "ordering", "ordering.order.>", "notifications-ordering-status", handler,
		nats.BindStream("ordering"),
		nats.Durable("notifications-ordering-status"),
		nats.ManualAck(),
		nats.AckWait(30*time.Second),
		// Same count as crmRetryMaxDeliver (3): a notice whose recipient is in the CRM is retried
		// while the CRM is down and given up on the last delivery.
		nats.MaxDeliver(crmRetryMaxDeliver),
	)
}
