package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"strings"
	"time"

	eventslib "github.com/Bengo-Hub/shared-events"
	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"go.uber.org/zap"

	"github.com/bengobox/notifications-api/internal/config"
	"github.com/bengobox/notifications-api/internal/messaging"
)

// Email hosting renewal notice. subscriptions-api bills the next month or year of a tenant's mailbox seats a
// few days before they run out (email_license_lifecycle.go). When it cannot charge a saved card it
// creates a Treasury pay link and publishes email.billing.renewal_due on the subscription stream:
//
//	{tenant_id, amount, currency, seats, intent_id, pay_url, due_at, plans: [{plan_name, seats, ...}],
//	 grace_days, notification: {target: tenant_admin}}
//
// This consumer emails the tenant's billing contact, picked the same way as every other
// subscription billing email (tenant contact_email, or notification.recipient_email when the event
// names one). Each event is sent once: a processed_events row per event id, and an idempotency key
// per renewal payment so a republished event with a new id still sends one email.

const (
	emailRenewalDueSubject  = "email.billing.renewal_due"
	emailRenewalDueConsumer = "notifications-email-renewal-due"
	emailRenewalDueTemplate = "subscription/email_renewal_due"

	// Retries: exponential from 30s, capped at 10 minutes, with jitter, then give up loudly.
	emailRenewalMaxDeliver = 6
	emailRenewalRetryBase  = 30 * time.Second
	emailRenewalRetryCap   = 10 * time.Minute

	// defaultEmailGraceDays matches subscriptions-api's default when the event does not say.
	defaultEmailGraceDays = 7
)

// emailRenewalRetryDelay is the wait before delivery n+1 after delivery n failed: base doubled per
// delivery, capped, plus up to 20% jitter so a burst of failures does not come back at once.
func emailRenewalRetryDelay(delivered uint64) time.Duration {
	d := emailRenewalRetryBase
	for i := uint64(1); i < delivered && d < emailRenewalRetryCap; i++ {
		d *= 2
	}
	if d > emailRenewalRetryCap {
		d = emailRenewalRetryCap
	}
	return d + time.Duration(rand.Int64N(int64(d)/5+1))
}

// retryEmailRenewal settles a failed delivery: a delayed redelivery while deliveries remain, else
// an ack with one error line naming the tenant and payment, so a missed renewal notice is visible.
// It reports whether it gave up.
func retryEmailRenewal(m retryMsg, logg *zap.Logger, tenantID, intentID string, cause error) bool {
	delivered := uint64(1)
	if md, err := m.Metadata(); err == nil {
		delivered = md.NumDelivered
	}
	if delivered >= emailRenewalMaxDeliver {
		logg.Error("email hosting renewal notice NOT sent: gave up after max deliveries; the tenant was not told about the renewal payment",
			zap.String("tenant_id", tenantID), zap.String("intent_id", intentID),
			zap.Uint64("deliveries", delivered), zap.Error(cause))
		_ = m.Ack()
		return true
	}
	delay := emailRenewalRetryDelay(delivered)
	logg.Warn("email hosting renewal notice failed, retrying later",
		zap.String("tenant_id", tenantID), zap.String("intent_id", intentID),
		zap.Uint64("deliveries", delivered), zap.Duration("retry_in", delay), zap.Error(cause))
	_ = m.NakWithDelay(delay)
	return false
}

// emailRenewalDueData fills subscription/email_renewal_due.
func emailRenewalDueData(payload map[string]any, fallbackLink string) map[string]any {
	seats := 0
	if n, ok := payload["seats"].(float64); ok {
		seats = int(n)
	}
	var plans []map[string]any
	if raw, ok := payload["plans"].([]any); ok {
		for _, r := range raw {
			p, _ := r.(map[string]any)
			name := firstNonEmpty(p["plan_name"], p["plan_code"])
			if name == "" {
				continue
			}
			n, _ := p["seats"].(float64)
			plans = append(plans, map[string]any{"plan_name": name, "seats": int(n), "yearly": p["billing_cycle"] == "yearly"})
		}
	}
	graceDays := defaultEmailGraceDays
	if g, ok := payload["grace_days"].(float64); ok && g >= 0 {
		graceDays = int(g)
	}
	suspendOn := ""
	if s, _ := payload["due_at"].(string); s != "" {
		if t, err := time.Parse(time.RFC3339, s); err == nil {
			suspendOn = t.AddDate(0, 0, graceDays).Format("02 Jan 2006")
		}
	}
	return map[string]any{
		"name":         "Admin",
		"seats":        seats,
		"seat_word":    map[bool]string{true: "mailbox seat", false: "mailbox seats"}[seats == 1],
		"plans":        plans,
		"amount":       formatMoney(payload["amount"], firstNonEmpty(payload["currency"], "KES")),
		"due_date":     formatEventDate(payload["due_at"]),
		"grace_days":   graceDays,
		"suspend_date": suspendOn,
		"payment_link": firstNonEmpty(payload["pay_url"], fallbackLink),
	}
}

// emailRenewalIdempotencyKey is stable per renewal payment (one per tenant and period), falling back
// to the event id.
func emailRenewalIdempotencyKey(evt subscriptionEvent) string {
	if id, _ := evt.Payload["intent_id"].(string); id != "" {
		return "email-renewal-due-" + id
	}
	return "email-renewal-due-" + firstNonEmpty(evt.ID, evt.AggregateID)
}

// sendEmailRenewalDue resolves the billing contact and queues the email. A nil error with no send
// means there is nobody to tell (logged).
func sendEmailRenewalDue(ctx context.Context, nc *nats.Conn, cfg *config.Config, tr *tenantResolver, evt subscriptionEvent, logg *zap.Logger) error {
	tenantID := firstNonEmpty(evt.TenantID, evt.Payload["tenant_id"])
	if tenantID == "" {
		logg.Warn("email hosting renewal notice: no tenant_id, skipping")
		return nil
	}
	ti, err := tr.resolve(ctx, tenantID)
	if err != nil {
		return fmt.Errorf("resolve tenant: %w", err)
	}
	recipient := ti.ContactEmail
	if notif, ok := evt.Payload["notification"].(map[string]any); ok {
		if re, _ := notif["recipient_email"].(string); re != "" {
			recipient = re
		}
	}
	if recipient == "" {
		logg.Warn("email hosting renewal notice: tenant has no billing contact email, nobody to tell", zap.String("tenant_id", tenantID))
		return nil
	}
	msg := messaging.Message{
		TenantID:       tenantID,
		Channel:        "email",
		TemplateID:     emailRenewalDueTemplate,
		SenderScope:    messaging.SenderScopePlatform,
		Target:         messaging.TargetTenantAdmin,
		To:             []string{recipient},
		Data:           emailRenewalDueData(evt.Payload, strings.TrimRight(pricingAppBase, "/")+"/email-hosting"),
		Metadata:       map[string]any{"subject": "Your email hosting renewal is due"},
		RequestID:      uuid.New().String(),
		IdempotencyKey: emailRenewalIdempotencyKey(evt),
		QueuedAt:       time.Now(),
	}
	if _, err := messaging.Publish(ctx, nc, cfg.Events, msg); err != nil {
		return fmt.Errorf("queue email: %w", err)
	}
	logg.Info("email hosting renewal notice dispatched", zap.String("tenant_id", tenantID))
	return nil
}

// startEmailRenewalDueConsumer subscribes to email.billing.renewal_due on the subscription stream
// (which binds email.>) with its own durable, so the email provisioner's consumer of email.> is
// untouched.
func startEmailRenewalDueConsumer(ctx context.Context, nc *nats.Conn, js nats.JetStreamContext, cfg *config.Config, tr *tenantResolver, logg *zap.Logger) {
	if nc == nil || js == nil {
		logg.Warn("skipping email renewal notice consumer: NATS not available")
		return
	}
	logg = logg.Named("email-renewal-due")
	var store *eventslib.IdempotencyStore
	if db, err := sql.Open("pgx", cfg.Postgres.URL); err == nil {
		store = eventslib.NewIdempotencyStore(db)
		ectx, cancel := context.WithTimeout(ctx, 10*time.Second)
		if err := store.EnsureSchema(ectx); err != nil {
			logg.Warn("processed_events unavailable; relying on message idempotency keys", zap.Error(err))
			store = nil
		}
		cancel()
	}

	handler := func(m *nats.Msg) {
		var evt subscriptionEvent
		if err := json.Unmarshal(m.Data, &evt); err != nil {
			logg.Error("email hosting renewal notice: unmarshal failed, dropping", zap.Error(err))
			_ = m.Ack()
			return
		}
		eventID, idErr := eventslib.EventIDFromMsg(m)
		if store != nil && idErr == nil {
			if done, err := store.AlreadyProcessed(ctx, eventID, emailRenewalDueConsumer); err == nil && done {
				_ = m.Ack()
				return
			}
		}
		if err := sendEmailRenewalDue(ctx, nc, cfg, tr, evt, logg); err != nil {
			intentID, _ := evt.Payload["intent_id"].(string)
			retryEmailRenewal(m, logg, evt.TenantID, intentID, err)
			return
		}
		if store != nil && idErr == nil {
			if err := store.MarkProcessed(ctx, eventID, emailRenewalDueConsumer); err != nil {
				logg.Warn("email hosting renewal notice: mark processed failed", zap.Error(err))
			}
		}
		_ = m.Ack()
	}

	eventslib.SubscribeQueueWithRebind(logg, js, "subscription", emailRenewalDueSubject, emailRenewalDueConsumer, handler,
		nats.BindStream("subscription"),
		nats.Durable(emailRenewalDueConsumer),
		nats.ManualAck(),
		nats.AckWait(60*time.Second),
		nats.MaxDeliver(emailRenewalMaxDeliver),
	)
}
