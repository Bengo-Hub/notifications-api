package app

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	eventslib "github.com/Bengo-Hub/shared-events"
	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"go.uber.org/zap"

	"github.com/bengobox/notifications-api/internal/modules/credits"
	"github.com/bengobox/notifications-api/internal/modules/wapool"
	"github.com/bengobox/notifications-api/internal/modules/whatsappinbox"
)

const (
	// creditsAddedSubject is subscriptions-api saying a business bought or was given credits.
	creditsAddedSubject    = "billing.credits.added"
	creditsAddedDurable    = "notifications-wa-credits-added"
	creditsAddedMaxDeliver = 5
)

// whatsAppCreditsAdded returns the business a billing.credits.added event gives WhatsApp credits of
// any kind, since each kind can pay for a reply, and false for other credits.
func whatsAppCreditsAdded(data []byte) (uuid.UUID, bool) {
	var ev struct {
		TenantID uuid.UUID `json:"tenant_id"`
		Payload  struct {
			Service string `json:"service"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(data, &ev); err != nil || ev.TenantID == uuid.Nil {
		return uuid.Nil, false
	}
	return ev.TenantID, slices.ContainsFunc(credits.WhatsAppCategories(), func(c credits.WhatsAppCategory) bool {
		return c.Service == ev.Payload.Service
	})
}

// startWaitingChatAnswers has the assistant answer the customers who wrote while a business had no
// WhatsApp credits, once it has some. Their messages are handed on again under the same ids, so
// MarketFlow keeps one copy and an answer is sent once. number is the one the assistant answers
// everybody on: chats left on the shared number by a business with its own are not picked up. pays
// says whether the credits cover a reply, which another kind does not when auto-convert is off.
func startWaitingChatAnswers(ctx context.Context, nc *nats.Conn, inbox *whatsappinbox.Service,
	number func(ctx context.Context, tenantID string) (string, bool),
	pays func(ctx context.Context, tenantID uuid.UUID) bool,
	filed func(ctx context.Context, tenantID uuid.UUID, m wapool.Inbound, canReply bool), log *zap.Logger) {
	js, err := nc.JetStream()
	if err != nil {
		log.Warn("waiting chats are not answered when credits are bought", zap.Error(err))
		return
	}
	log = log.Named("whatsapp.waiting_chats")
	eventslib.SubscribeQueueWithRebind(log, js, "subscription", creditsAddedSubject, creditsAddedDurable,
		func(msg *nats.Msg) {
			tenantID, ok := whatsAppCreditsAdded(msg.Data)
			if !ok {
				_ = msg.Ack()
				return
			}
			hctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			phoneNumberID, ok := number(hctx, tenantID.String())
			if !ok || !pays(hctx, tenantID) {
				_ = msg.Ack()
				return
			}
			chats, err := inbox.WaitingChats(hctx, tenantID, phoneNumberID)
			if err != nil {
				log.Warn("waiting chats will be read again", zap.Error(err))
				delay := 30 * time.Second
				if md, mdErr := msg.Metadata(); mdErr == nil && md.NumDelivered > 1 {
					delay *= time.Duration(md.NumDelivered * md.NumDelivered)
				}
				_ = msg.NakWithDelay(delay)
				return
			}
			for _, c := range chats {
				filed(hctx, tenantID, wapool.Inbound{PhoneNumberID: phoneNumberID, MessageID: c.MessageID,
					From: c.From, Type: "text", Text: c.Text, ContactName: c.ContactName}, true)
			}
			if len(chats) > 0 {
				log.Info("waiting chats handed to the assistant", zap.String("tenant_id", tenantID.String()), zap.Int("chats", len(chats)))
			}
			_ = msg.Ack()
		},
		nats.BindStream("subscription"),
		nats.Durable(creditsAddedDurable),
		nats.AckExplicit(),
		nats.DeliverNew(),
		nats.MaxDeliver(creditsAddedMaxDeliver),
		nats.AckWait(45*time.Second),
		nats.ManualAck(),
	)
}
