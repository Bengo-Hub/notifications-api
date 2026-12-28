package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	eventslib "github.com/Bengo-Hub/shared-events"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"
	"go.uber.org/zap"

	"github.com/bengobox/notifications-api/internal/config"
	"github.com/bengobox/notifications-api/internal/http/handlers"
	"github.com/bengobox/notifications-api/internal/messaging"
	"github.com/bengobox/notifications-api/internal/modules/wapool"
)

// Somebody wrote on WhatsApp to a business whose assistant answers everybody (one on the shared
// number, or a Forever business with its own) while it has no WhatsApp credits (owner,
// 28 December 2026). Nothing can answer them, so the business is told by WhatsApp from the
// platform's number and by email, both paid by the platform, with a link to its WhatsApp credits.

const (
	noCreditsDurable = "notifications-wa-no-credits"
	// notificationsAppBase is this service's web app, the domain customer_waiting_v1_btn links to.
	notificationsAppBase = "https://notifications.codevertexafrica.com"
	whatsAppCreditsPath  = "billing/whatsapp"
	// maxQuoted keeps a long message readable in the email.
	maxQuoted = 600
)

// waitingCustomer is the whatsapp.no_credits event body.
type waitingCustomer struct {
	TenantID    string `json:"tenant_id"`
	MessageID   string `json:"wa_message_id"`
	From        string `json:"from"`
	ContactName string `json:"contact_name"`
	Text        string `json:"text"`
}

// customerWaitingNotice tells the business who is waiting and why nobody answered.
func customerWaitingNotice(in waitingCustomer, ti *tenantInfo, phones []string) partyNotice {
	phone := "+" + strings.TrimPrefix(in.From, "+")
	who := strings.Join(strings.Fields(in.ContactName), " ")
	if who == "" {
		who = "A customer"
	}
	text := []rune(strings.TrimSpace(in.Text))
	if len(text) > maxQuoted {
		text = append(text[:maxQuoted], []rune("...")...)
	}
	name := waParam(ti.Name, "there")
	party := noticeParty{Target: messaging.TargetTenantAdmin, Email: ti.ContactEmail,
		WhatsApp: &partyWhatsApp{
			Name:   "customer_waiting_v1_btn",
			Params: []string{name, who + " (" + phone + ")"},
			Button: whatsAppCreditsPath,
		}}
	if len(phones) > 0 {
		party.Phone = phones[0]
	}
	return partyNotice{
		ServiceID:  "billing",
		TenantID:   ti.ID.String(),
		TemplateID: "billing/customer_waiting",
		Subject:    who + " is waiting for your reply on WhatsApp",
		Scope:      messaging.SenderScopePlatform,
		Country:    ti.Country,
		IdemBase:   "customer-waiting-" + in.MessageID,
		Data: map[string]any{
			"name": name, "customer": who, "customer_phone": phone, "message": string(text),
			"action_link": notificationsAppBase + "/" + whatsAppCreditsPath,
			"inbox_link":  notificationsAppBase + "/whatsapp/inbox",
		},
		Parties: []noticeParty{party},
	}
}

// handleNoCredits sends the notice, at most once a day for each person who wrote.
func handleNoCredits(ctx context.Context, nc *nats.Conn, cfg *config.Config, tr *tenantResolver, router *wapool.Router,
	limit int64, in waitingCustomer, logg *zap.Logger) (err error) {
	ok, err := router.AllowNotice(ctx, in.TenantID, in.From, limit)
	if err != nil || !ok {
		return err
	}
	defer func() {
		if err != nil {
			router.ForgetNotice(context.WithoutCancel(ctx), in.TenantID, in.From)
		}
	}()
	ti, err := tr.resolve(ctx, in.TenantID)
	if err != nil {
		return fmt.Errorf("resolve business: %w", err)
	}
	phones, _, perr := billingPhones(ctx, cfg, ti.ID.String())
	if perr != nil {
		logg.Info("customer waiting: no phone for the business", zap.String("tenant_id", in.TenantID), zap.Error(perr))
	}
	n := customerWaitingNotice(in, ti, phones)
	if len(partyContacts(n.Parties[0])) == 0 {
		logg.Warn("customer waiting: nobody to tell", zap.String("tenant_id", in.TenantID))
		return nil
	}
	if err := sendToParties(ctx, nc, cfg, n); err != nil {
		return err
	}
	logg.Info("customer waiting notice sent", zap.String("tenant_id", in.TenantID))
	return nil
}

// noticeLimit is the platform's own daily limit, 0 when it set none.
func noticeLimit(ctx context.Context, db *pgxpool.Pool) int64 {
	var raw string
	if err := db.QueryRow(ctx, `SELECT config_value FROM service_configs WHERE config_key = $1 AND tenant_id IS NULL`,
		wapool.ConfigKey).Scan(&raw); err != nil {
		return 0
	}
	c, _ := wapool.ParseConfig(raw)
	return c.NoticeDailyLimit
}

func startNoCreditsConsumer(ctx context.Context, nc *nats.Conn, js nats.JetStreamContext, cfg *config.Config,
	tr *tenantResolver, router *wapool.Router, db *pgxpool.Pool, logg *zap.Logger) {
	if nc == nil || js == nil {
		logg.Warn("skipping customer waiting notices: NATS not available")
		return
	}
	logg = logg.Named("customer-waiting")
	eventslib.SubscribeQueueWithRebind(logg, js, "notifications", handlers.SubjectWhatsAppNoCredits, noCreditsDurable,
		func(m *nats.Msg) {
			var ev struct {
				Payload waitingCustomer `json:"payload"`
			}
			if err := json.Unmarshal(m.Data, &ev); err != nil || ev.Payload.TenantID == "" || ev.Payload.From == "" {
				logg.Warn("dropping a malformed event", zap.Error(err))
				_ = m.Ack()
				return
			}
			hctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			if err := handleNoCredits(hctx, nc, cfg, tr, router, noticeLimit(hctx, db), ev.Payload, logg); err != nil {
				logg.Warn("customer waiting notice will be retried", zap.Error(err))
				delay := 30 * time.Second
				if md, mdErr := m.Metadata(); mdErr == nil && md.NumDelivered > 1 {
					delay *= time.Duration(md.NumDelivered * md.NumDelivered)
				}
				_ = m.NakWithDelay(delay)
				return
			}
			_ = m.Ack()
		},
		nats.Durable(noCreditsDurable),
		nats.AckExplicit(),
		nats.DeliverNew(),
		nats.MaxDeliver(5),
		nats.AckWait(45*time.Second),
		nats.ManualAck(),
	)
}
