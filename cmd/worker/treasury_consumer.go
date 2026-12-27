package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	eventslib "github.com/Bengo-Hub/shared-events"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"
	"go.uber.org/zap"

	"github.com/bengobox/notifications-api/internal/config"
	"github.com/bengobox/notifications-api/internal/messaging"
	"github.com/bengobox/notifications-api/internal/modules/preferences"
	"github.com/bengobox/notifications-api/internal/providers"
)

// treasuryEvent is the outbox envelope from treasury-api.
// The shared-events publisher marshals OutboxRecord.Payload (which is the JSON
// of the event data map) and publishes to subject "treasury.{eventType}".
type treasuryEvent struct {
	ID            string         `json:"id"`
	TenantID      string         `json:"tenant_id"`
	AggregateType string         `json:"aggregate_type"`
	AggregateID   string         `json:"aggregate_id"`
	EventType     string         `json:"event_type"`
	Payload       map[string]any `json:"payload"`
	Timestamp     string         `json:"timestamp"`
	Version       string         `json:"version"`
}

// treasuryNotificationMapping maps event types to notification details.
type treasuryNotificationMapping struct {
	TemplateID   string
	EmailSubject string
	DataBuilder  func(payload map[string]any, tenantWebsite string) map[string]any
}

var payoutUnresolvedMapping = treasuryNotificationMapping{
	TemplateID:   "finance/payout_unresolved",
	EmailSubject: "A payout needs checking before anyone pays it again",
	DataBuilder: func(payload map[string]any, _ string) map[string]any {
		return payoutUnresolvedData(payload)
	},
}

var treasuryMappings = map[string]treasuryNotificationMapping{
	"payment.succeeded": {
		TemplateID:   "finance/payment_success",
		EmailSubject: "Payment successful",
		DataBuilder: func(payload map[string]any, tenantWebsite string) map[string]any {
			return map[string]any{
				"name":       "Customer",
				"amount":     fmt.Sprintf("%s %s", payload["amount"], payload["currency"]),
				"order_id":   payload["reference_id"],
				"order_link": fmt.Sprintf("%s/orders/%s", serviceURL("NOTIFICATIONS_ORDERING_APP_URL", tenantWebsite), payload["reference_id"]),
			}
		},
	},
	"payment.failed": {
		TemplateID:   "finance/payment_failed",
		EmailSubject: "Payment failed",
		DataBuilder: func(payload map[string]any, tenantWebsite string) map[string]any {
			return map[string]any{
				"name":       "Customer",
				"order_id":   payload["reference_id"],
				"retry_link": fmt.Sprintf("%s/orders/%s/pay", serviceURL("NOTIFICATIONS_ORDERING_APP_URL", tenantWebsite), payload["reference_id"]),
			}
		},
	},
	// NOTE: payment.created (intent creation, "invoice only") intentionally sends NO email.
	// A "payment receipt" at intent creation is misleading — the payment_method and status
	// are still "pending" because no charge has occurred yet. The customer receives the real
	// confirmation via finance/payment_success on the actual payment.succeeded event below.
	"payout.completed": {
		TemplateID:   "finance/payout_completed",
		EmailSubject: "Your payout has been processed",
		DataBuilder: func(payload map[string]any, tenantWebsite string) map[string]any {
			return map[string]any{
				"name":             "Admin",
				"amount":           fmt.Sprintf("%s %s", payload["net_amount"], payload["currency"]),
				"payout_id":        payload["reference"],
				"payout_method":    "Bank Transfer",
				"reference_number": payload["transfer_code"],
				// treasury-api sends no completion time on payout.completed; the settlement covers
				// period_start to period_end, so the email shows the period end.
				"payout_date": formatEventDate(firstNonEmpty(payload["completed_at"], payload["period_end"])),
				"payout_link": fmt.Sprintf("%s/dashboard/settlements", serviceURL("NOTIFICATIONS_TREASURY_APP_URL", tenantWebsite)),
			}
		},
	},
	"refund.completed": {
		TemplateID:   "finance/refund_completed",
		EmailSubject: "Your refund has been processed",
		DataBuilder: func(payload map[string]any, tenantWebsite string) map[string]any {
			return map[string]any{
				// treasury-api sends no customer name on refund.completed.
				"name":           firstNonEmpty(payload["customer_name"], "there"),
				"amount":         payload["amount"],
				"currency":       payload["currency"],
				"reference_type": payload["reference_type"],
				"reference_id":   payload["reference_id"],
				"reason":         payload["reason"],
				// No link: treasury's payments page is for staff, and this goes to the customer.
			}
		},
	},
	// Explicit "Send Payment Received Notification" (invoice View Payments modal action) —
	// confirms ONE recorded payment to the customer. Reuses the payment-receipt template.
	// NOTE: the automatic treasury.payment_received event (now fired for partials too) is
	// deliberately NOT mapped — customer comms stay an explicit action, not per-payment spam.
	"payment_received_notification": {
		TemplateID:   "finance/payment_receipt",
		EmailSubject: "Payment received — thank you",
		DataBuilder: func(payload map[string]any, tenantWebsite string) map[string]any {
			name, _ := payload["customer_name"].(string)
			if name == "" {
				name = "Customer"
			}
			return map[string]any{
				"name":           name,
				"amount":         fmt.Sprintf("%v %v", payload["currency"], payload["amount"]),
				"transaction_id": payload["reference"],
				"payment_method": payload["method"],
				"payment_date":   formatEventDate(payload["paid_at"]),
				"invoice_number": payload["invoice_number"],
				"receipt_link":   fmt.Sprintf("%s/invoices/%s", serviceURL("NOTIFICATIONS_TREASURY_APP_URL", tenantWebsite), payload["invoice_id"]),
			}
		},
	},
	// OTP second factor for money-movement approvals (REQ-004): emails the 6-digit code to
	// the APPROVER (payload approver_email — normalized onto customer_email pre-dispatch).
	// Reuses the auth OTP template (same 5-minute-expiry wording).
	"approval_otp_requested": {
		TemplateID:   "auth/otp_verification",
		EmailSubject: "Your approval verification code",
		DataBuilder: func(payload map[string]any, _ string) map[string]any {
			return map[string]any{
				"name": "Approver",
				"otp":  payload["otp_code"],
			}
		},
	},
	// Invoice issuance: treasury's SendInvoice publishes this on every "Send" action, but until
	// now nothing in this table handled it — the event was silently dropped ("unhandled type,
	// skipping"), so a document showing status "sent" was never actually emailed to the
	// customer even though the finance/invoice_sent template already existed unused. pdf_url is
	// the public, unauthenticated branded PDF (SendInvoice's own comment: "serves the branded
	// invoice without auth"); pay_url is the public Paystack checkout link — both only present
	// when treasury's PUBLIC_UI_BASE/PUBLIC_API_BASE are configured, hence the template's own
	// `{{ if .payment_link }}` guard and invoice_link falling back to a treasury-ui deep link.
	"invoice_sent": {
		TemplateID:   "finance/invoice_sent",
		EmailSubject: "Invoice sent",
		DataBuilder: func(payload map[string]any, tenantWebsite string) map[string]any {
			name, _ := payload["customer_name"].(string)
			if name == "" {
				name = "Customer"
			}
			invoiceLink, _ := payload["pdf_url"].(string)
			if invoiceLink == "" {
				invoiceLink = fmt.Sprintf("%s/invoices/%s", serviceURL("NOTIFICATIONS_TREASURY_APP_URL", tenantWebsite), payload["invoice_id"])
			}
			return map[string]any{
				"name":           name,
				"invoice_number": payload["invoice_number"],
				"amount":         fmt.Sprintf("%v %v", payload["currency"], payload["amount"]),
				"due_date":       formatEventDate(payload["due_date"]),
				"invoice_link":   invoiceLink,
				"payment_link":   payload["pay_url"],
			}
		},
	},
	// Scheduled report: treasury's report schedule job emits one per recipient with a link to the
	// stored file (valid seven days).
	"report.ready": {
		TemplateID:   "finance/report_ready",
		EmailSubject: "Your scheduled report is ready",
		DataBuilder: func(payload map[string]any, _ string) map[string]any {
			period := ""
			if f, _ := payload["period_from"].(string); f != "" {
				t, _ := payload["period_to"].(string)
				period = f + " to " + t
			}
			return map[string]any{
				"report_name":     payload["report_name"],
				"download_url":    payload["download_url"],
				"expires_in_days": payload["expires_in_days"],
				"period":          period,
			}
		},
	},
	// Tax filing deadline: treasury's daily job emits one per obligation falling due within three
	// days. Admin-facing, so it may fall back to the tenant contact email.
	"tax.deadline_reminder": {
		TemplateID:   "finance/tax_deadline",
		EmailSubject: "Tax filing due soon",
		DataBuilder: func(payload map[string]any, tenantWebsite string) map[string]any {
			name, _ := payload["customer_name"].(string)
			if name == "" {
				name = "there"
			}
			return map[string]any{
				"name":          name,
				"obligation":    payload["obligation"],
				"due_date":      payload["due_date"],
				"days_left":     payload["days_left"],
				"note":          payload["note"],
				"calendar_link": fmt.Sprintf("%s/tax/calendar", serviceURL("NOTIFICATIONS_TREASURY_APP_URL", tenantWebsite)),
			}
		},
	},
	// Tax advisor: treasury's weekly tax source watch found rate or guidance changes waiting for
	// the platform owner's approval (2026-11-17). Platform-facing: sent to PLATFORM_ALERT_EMAILS,
	// never to a tenant contact (handled before the customer email logic below).
	taxProposalsPendingEvent: {
		TemplateID:   "finance/tax_proposals_pending",
		EmailSubject: "Tax rate changes waiting for your approval",
		DataBuilder: func(payload map[string]any, _ string) map[string]any {
			return taxProposalsData(payload)
		},
	},
	// The other platform notices (treasuryPlatformNotices), delivered by sendPlatformNotice as well.
	taxSourcesFailingEvent: {
		TemplateID:   "finance/tax_sources_failing",
		EmailSubject: "Some tax pages cannot be read",
		DataBuilder: func(payload map[string]any, _ string) map[string]any {
			return taxSourcesFailingData(payload)
		},
	},
	payoutUnresolvedEvent:       payoutUnresolvedMapping,
	escrowPayoutUnresolvedEvent: payoutUnresolvedMapping,
	// Customer refund paid from a branch account: delivered by sendRefundNotice to the recipients
	// in the payload (handled before the customer email logic below).
	refundNoticeEvent: {
		TemplateID:   refundNoticeTemplate,
		EmailSubject: "Customer refund",
		DataBuilder: func(payload map[string]any, _ string) map[string]any {
			return map[string]any{"title": payload["title"], "message": payload["message"]}
		},
	},
	// AR dunning: treasury's dunning worker emits one reminder per invoice per overdue tier.
	// Reuses the existing invoice_overdue template (same fields). Recipient is the invoice's
	// customer_email (carried in the event payload). pay_url/pdf_url are the same durable public
	// links treasury.invoice_sent carries (only present once treasury's PUBLIC_UI_BASE/
	// PUBLIC_API_BASE are configured) — prefer them so the reminder, the one message most in need
	// of a working "pay now" link, doesn't fall back to an authenticated treasury-ui route the
	// customer can't actually open.
	"dunning.reminder_sent": {
		TemplateID:   "finance/invoice_overdue",
		EmailSubject: "Payment reminder: invoice overdue",
		DataBuilder: func(payload map[string]any, tenantWebsite string) map[string]any {
			name, _ := payload["customer_name"].(string)
			if name == "" {
				name = "Customer"
			}
			paymentLink, _ := payload["pay_url"].(string)
			if paymentLink == "" {
				paymentLink = fmt.Sprintf("%s/invoices/%s", serviceURL("NOTIFICATIONS_TREASURY_APP_URL", tenantWebsite), payload["invoice_id"])
			}
			return map[string]any{
				"name":           name,
				"invoice_number": payload["invoice_number"],
				"amount":         payload["amount"],
				"due_date":       payload["due_date"],
				"days_overdue":   payload["days_overdue"],
				"payment_link":   paymentLink,
				"invoice_link":   payload["pdf_url"],
			}
		},
	},
}

// formatEventDate renders an RFC3339 timestamp (as emitted by Go's time.Time JSON
// marshaling) into a friendly date for emails. Falls back to the raw value. Shared
// across consumers in this package (e.g. subscription invoice_generated).
func formatEventDate(v any) string {
	s, _ := v.(string)
	if s == "" {
		return ""
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.Format("02 Jan 2006")
	}
	return s
}

// startTreasuryConsumer subscribes to treasury.> events from the treasury-api
// JetStream stream and dispatches payment notification emails. SMS and WhatsApp purchases are
// settled by subscriptions-api, not here.
func startTreasuryConsumer(ctx context.Context, nc *nats.Conn, js nats.JetStreamContext, cfg *config.Config, tr *tenantResolver, pm *providers.Manager, dbPool *pgxpool.Pool, gate *preferences.Gate, templateChannels map[string][]string, logg *zap.Logger) {
	if nc == nil || js == nil {
		logg.Warn("skipping treasury consumer: NATS not available")
		return
	}

	handler := func(m *nats.Msg) {
		// Treasury outbox publisher sends raw payload bytes — try parsing as
		// the event data map directly first, fall back to envelope.
		var payload map[string]any
		var eventType string
		var tenantID string
		var aggregateID string

		// Try envelope first
		var evt treasuryEvent
		if err := json.Unmarshal(m.Data, &evt); err == nil && evt.EventType != "" {
			eventType = evt.EventType
			tenantID = evt.TenantID
			aggregateID = evt.AggregateID
			payload = evt.Payload
			if payload == nil {
				payload = make(map[string]any)
			}
		} else {
			// Try raw payload map
			if err := json.Unmarshal(m.Data, &payload); err != nil {
				logg.Error("treasury event: unmarshal failed", zap.Error(err))
				_ = m.Ack()
				return
			}
			eventType, _ = payload["event_type"].(string)
			tenantID, _ = payload["tenant_id"].(string)
			aggregateID, _ = payload["aggregate_id"].(string)
		}

		// Digitika enrollment payments are handled by codevertex-website's treasury
		// webhook which sends enriched emails (student name, course, portal link).
		// Skip here to avoid duplicate generic payment emails.
		referenceType, _ := payload["reference_type"].(string)
		if referenceType == "digitika_enrollment" {
			logg.Debug("treasury event: digitika_enrollment handled by codevertex-website webhook, skipping", zap.String("type", eventType))
			_ = m.Ack()
			return
		}

		if orderingOwnsRefundMessage(eventType, payload) {
			_ = m.Ack()
			return
		}

		mapping, ok := treasuryMappings[eventType]
		if !ok {
			logg.Debug("treasury event: unhandled type, skipping", zap.String("type", eventType))
			_ = m.Ack()
			return
		}

		if treasuryPlatformNotices[eventType] {
			if err := sendPlatformNotice(ctx, nc, cfg, eventType, mapping, payload, tenantID, evt.ID, logg); err != nil {
				logg.Error("platform notice failed", zap.String("type", eventType), zap.Error(err))
				_ = m.Nak()
				return
			}
			_ = m.Ack()
			return
		}

		if tenantID == "" {
			logg.Warn("treasury event: no tenant_id, skipping", zap.String("type", eventType))
			_ = m.Ack()
			return
		}

		// Refund notices go to the people the tenant named in treasury's refund setting, on the
		// channels it chose; never to the customer or the tenant fallback contact.
		if eventType == refundNoticeEvent {
			n := sendRefundNotice(ctx, nc, cfg, tr.client, gate, templateChannels, tenantID, aggregateID, payload, logg)
			logg.Info("refund notice dispatched", zap.String("tenant_id", tenantID), zap.Int("recipients", n))
			_ = m.Ack()
			return
		}

		// Approval OTPs go to the APPROVER, never a customer or the tenant fallback contact —
		// delivering a second factor to the wrong inbox defeats it. Drop when absent.
		if eventType == "approval_otp_requested" {
			if ae, _ := payload["approver_email"].(string); ae != "" {
				payload["customer_email"] = ae
			} else {
				logg.Warn("approval otp: no approver_email in payload — dropping", zap.String("tenant_id", tenantID))
				_ = m.Ack()
				return
			}
		}

		// Automatic per-payment result emails are OPT-IN: treasury embeds
		// notification.enabled from the tenant's config. Absent or false means the tenant
		// never opted in — skip. Without this gate every POS sale generated a
		// "Payment successful" email, flooding the shared SMTP account (and, before the
		// fallback fix below, all of them landed in the tenant admin's inbox).
		if eventType == "payment.succeeded" || eventType == "payment.failed" {
			notif, _ := payload["notification"].(map[string]any)
			if enabled, _ := notif["enabled"].(bool); !enabled {
				logg.Debug("treasury event: payment emails not enabled for tenant, skipping",
					zap.String("tenant_id", tenantID), zap.String("type", eventType))
				_ = m.Ack()
				return
			}
		}

		// Get customer email from the event payload (immediate-settle events carry it as
		// notification.recipient_email instead of top-level customer_email). Customer-facing
		// events must NEVER fall back to the tenant contact: a walk-in POS payment has no
		// customer email, and mailing the tenant admin instead is pure spam. Only
		// admin-facing events (payouts) may fall back to the tenant contact.
		customerEmail, _ := payload["customer_email"].(string)
		if customerEmail == "" {
			if notif, _ := payload["notification"].(map[string]any); notif != nil {
				customerEmail, _ = notif["recipient_email"].(string)
			}
		}
		if customerEmail == "" {
			if eventType != "payout.completed" && eventType != "tax.deadline_reminder" {
				logg.Debug("treasury event: no customer_email on customer-facing event, skipping",
					zap.String("tenant_id", tenantID), zap.String("type", eventType))
				_ = m.Ack()
				return
			}
			ti, err := tr.resolve(ctx, tenantID)
			if err != nil {
				// A non-existent / deleted tenant will never resolve, so Nak-looping the message
				// poison-pills the consumer forever. Ack-drop on "not found"; only Nak (retry)
				// genuinely transient failures.
				if strings.Contains(err.Error(), "not found") {
					logg.Warn("treasury event: tenant not found, dropping", zap.String("tenant_id", tenantID), zap.String("type", eventType))
					_ = m.Ack()
					return
				}
				logg.Error("treasury event: failed to resolve tenant", zap.String("tenant_id", tenantID), zap.Error(err))
				_ = m.Nak()
				return
			}
			customerEmail = ti.ContactEmail
		}

		if customerEmail == "" {
			logg.Warn("treasury event: no recipient email, skipping", zap.String("type", eventType))
			_ = m.Ack()
			return
		}

		// Resolve tenant website for links
		tenantWebsite := ""
		if ti, err := tr.resolve(ctx, tenantID); err == nil {
			tenantWebsite = ti.Website
		}

		// Determine sender scope and target based on event type:
		// - Payments: tenant sends to customer
		// - Payouts: tenant sends to tenant admin
		senderScope := messaging.SenderScopeTenant
		target := messaging.TargetCustomer
		if eventType == "payout.completed" || eventType == "approval_otp_requested" {
			target = messaging.TargetTenantAdmin
		}

		// Payment success/failure/refund are the genuinely customer-facing payment events —
		// fan out to every channel the tenant has enabled, using the phone number treasury-api
		// already threads into intent.Metadata (and now, since the payment.succeeded/failed
		// metadata-forwarding fix, into this event's payload) when the payment intent was
		// created with one. Deliberately NOT applied to payouts (tenant-admin, email is the
		// right channel), approval OTPs (must go to the specific approver's email, not a
		// broadcast), or dunning (its own escalation-tier template logic below) — those stay
		// email-only, unchanged.
		if eventType == "payment.succeeded" || eventType == "payment.failed" || eventType == "refund.completed" {
			phone := ""
			if meta, _ := payload["metadata"].(map[string]any); meta != nil {
				phone, _ = meta["customer_phone"].(string)
			}
			recipients := map[string]string{"email": customerEmail}
			if phone != "" {
				recipients["sms"] = phone
				recipients["whatsapp"] = phone
			}
			base := messaging.Message{
				TenantID:    tenantID,
				TemplateID:  mapping.TemplateID,
				SenderScope: senderScope,
				Target:      target,
				Data:        mapping.DataBuilder(payload, tenantWebsite),
				Metadata: messaging.EventOutlet(map[string]any{
					"subject": mapping.EmailSubject,
				}, payload),
				IdempotencyKey: treasuryMessageKey(eventType, aggregateID, payload),
			}
			targets := fanOutTargets(ctx, gate, templateChannels, tenantID, mapping.TemplateID, recipients)
			sentChannels := publishFanOut(ctx, nc, cfg, base, targets, logg)
			if len(sentChannels) == 0 {
				logg.Warn("treasury event: no channel dispatched (none enabled/templated for this tenant+type)",
					zap.String("type", eventType), zap.String("tenant_id", tenantID))
			} else {
				logg.Info("treasury notification dispatched",
					zap.String("type", eventType), zap.String("template", mapping.TemplateID), zap.Strings("channels", sentChannels))
			}
			_ = m.Ack()
			return
		}

		msg := messaging.Message{
			TenantID:    tenantID,
			Channel:     "email",
			TemplateID:  mapping.TemplateID,
			SenderScope: senderScope,
			Target:      target,
			To:          []string{customerEmail},
			Data:        mapping.DataBuilder(payload, tenantWebsite),
			Metadata: messaging.EventOutlet(map[string]any{
				"subject": mapping.EmailSubject,
			}, payload),
			RequestID:      uuid.New().String(),
			IdempotencyKey: fmt.Sprintf("treasury-%s-%s", eventType, aggregateID),
			QueuedAt:       time.Now(),
		}
		// Invoice emails (issue and dunning) report their final outcome back to treasury, which
		// shows it on the invoice (notifications.delivery.status).
		if eventType == "invoice_sent" || eventType == "dunning.reminder_sent" {
			invoiceRef, _ := payload["invoice_id"].(string)
			if invoiceRef == "" {
				invoiceRef = aggregateID
			}
			msg.Metadata = withDeliveryCorrelation(msg.Metadata, "treasury", "invoice", invoiceRef)
		}

		// Dunning fires up to 3 tiers for the same invoice — key each tier independently so a later
		// tier isn't mistaken for a duplicate of the first.
		if eventType == "dunning.reminder_sent" {
			msg.IdempotencyKey = fmt.Sprintf("treasury-dunning-%s-%v", aggregateID, payload["reminder_number"])
			// Escalate the wording by tier (gentle/firm/urgent) using the schedule's template name;
			// any other/empty value keeps the default invoice_overdue template.
			if t, _ := payload["template"].(string); t == "gentle" || t == "firm" || t == "urgent" {
				msg.TemplateID = "finance/dunning_" + t
			}
		}

		if _, err := messaging.Publish(ctx, nc, cfg.Events, msg); err != nil {
			logg.Error("treasury event: failed to dispatch notification",
				zap.String("type", eventType),
				zap.Error(err),
			)
			_ = m.Nak()
			return
		}

		logg.Info("treasury notification dispatched",
			zap.String("type", eventType),
			zap.String("template", mapping.TemplateID),
			zap.String("to", customerEmail),
		)
		_ = m.Ack()
	}

	eventslib.SubscribeQueueWithRebind(logg, js, "treasury", "treasury.>", "notifications-treasury-payments", handler,
		nats.BindStream("treasury"),
		nats.Durable("notifications-treasury-payments"),
		nats.ManualAck(),
		nats.AckWait(30*time.Second),
		nats.MaxDeliver(3),
	)
}
