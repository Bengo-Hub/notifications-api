package app

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"time"

	eventslib "github.com/Bengo-Hub/shared-events"
	serviceclient "github.com/Bengo-Hub/shared-service-client"
	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"go.uber.org/zap"

	"github.com/bengobox/notifications-api/internal/ent"
	"github.com/bengobox/notifications-api/internal/ent/predicate"
	"github.com/bengobox/notifications-api/internal/ent/serviceconfig"
	enttenant "github.com/bengobox/notifications-api/internal/ent/tenant"
	"github.com/bengobox/notifications-api/internal/http/handlers"
	"github.com/bengobox/notifications-api/internal/modules/credits"
	"github.com/bengobox/notifications-api/internal/modules/tenant"
	"github.com/bengobox/notifications-api/internal/modules/wapool"
	"github.com/bengobox/notifications-api/internal/modules/whatsappinbox"
	"github.com/bengobox/notifications-api/internal/providers"
	"github.com/bengobox/notifications-api/internal/providers/whatsapp"
)

const (
	poolAskDurable    = "notifications-wa-pool-ask"
	poolAskMaxDeliver = 4
	poolAskTimeout    = 30 * time.Second
)

// sharedPoolConfig reads the platform's shared number settings, false when there is none.
func sharedPoolConfig(client *ent.Client) func(ctx context.Context) (wapool.Config, bool) {
	return func(ctx context.Context) (wapool.Config, bool) {
		row, err := client.ServiceConfig.Query().
			Where(serviceconfig.ConfigKey(wapool.ConfigKey), serviceconfig.TenantIDIsNil()).
			First(ctx)
		if err != nil {
			return wapool.Config{}, false
		}
		return wapool.ParseConfig(row.ConfigValue)
	}
}

// sharedNumberUsers keeps the tenants that send from the shared number: active, of a listed
// business type, and with no WhatsApp number of their own.
func sharedNumberUsers(ctx context.Context, client *ent.Client, hasOwn func(ctx context.Context, tenantID string) (bool, error),
	cfg wapool.Config, ids []uuid.UUID) ([]uuid.UUID, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	types := make([]predicate.Tenant, 0, len(cfg.UseCases))
	for _, u := range cfg.UseCases {
		types = append(types, enttenant.UseCaseEqualFold(u))
	}
	users, err := client.Tenant.Query().
		Where(enttenant.IDIn(ids...), enttenant.StatusEQ("active"), enttenant.Or(types...)).
		Order(ent.Asc(enttenant.FieldID)).IDs(ctx)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(users, func(id uuid.UUID) bool {
		own, err := hasOwn(ctx, id.String())
		return err != nil || own
	}), nil
}

// canReply reports whether a business has the credits for one WhatsApp reply. When they cannot be
// read it says yes: the send itself is refused later without credits.
func canReply(wallet *credits.Client, log *zap.Logger) func(ctx context.Context, tenantID uuid.UUID) bool {
	return func(ctx context.Context, tenantID uuid.UUID) bool {
		d, err := wallet.Check(ctx, tenantID, credits.ServiceWhatsAppService, 1, false)
		if err != nil {
			log.Warn("whatsapp reply credits not read", zap.String("tenant_id", tenantID.String()), zap.Error(err))
			return true
		}
		return d.Allowed
	}
}

// openChats finds the messages on a tenant's own number that the assistant answers whoever wrote
// them, as it does on the shared number.
func openChats(pm *providers.Manager, wallet *credits.Client, log *zap.Logger) func(ctx context.Context, tenantID uuid.UUID, phoneNumberID string) (open, paid bool) {
	paid := canReply(wallet, log)
	return func(ctx context.Context, tenantID uuid.UUID, phoneNumberID string) (bool, bool) {
		number, ok := pm.AssistantNumber(ctx, tenantID.String())
		if !ok || number != phoneNumberID {
			return false, false
		}
		return true, paid(ctx, tenantID)
	}
}

// startSharedPoolAsker files what people write to the shared WhatsApp number. A message that
// keeps failing is dropped after a few spaced tries; the person can write again.
func startSharedPoolAsker(ctx context.Context, nc *nats.Conn, client *ent.Client, pm *providers.Manager,
	inbox *whatsappinbox.Service, wallet *credits.Client,
	filed func(ctx context.Context, tenantID uuid.UUID, m wapool.Inbound, canReply bool),
	signer *tenant.Signer, syncer *tenant.Syncer, router *wapool.Router, marketflowURL, serviceKey string, log *zap.Logger) {
	js, err := nc.JetStream()
	if err != nil {
		log.Warn("shared number asker not started", zap.Error(err))
		return
	}
	crm := serviceclient.New(serviceclient.DefaultConfig(marketflowURL, "marketflow-api", log.Named("marketflow.client")))
	asker := &wapool.Asker{
		Router: router,
		Log:    log.Named("whatsapp.shared_pool"),
		Config: sharedPoolConfig(client),
		Lookup: func(ctx context.Context, m wapool.Inbound) (wapool.Answer, error) {
			return lookupPoolBusiness(ctx, crm, serviceKey, m)
		},
		Send: func(ctx context.Context, phoneNumberID, to, body string, metadata map[string]any) error {
			s, err := pm.LoadPlatformMetaCredentials(ctx)
			if err != nil {
				return err
			}
			p := whatsapp.NewMetaCloudProvider(whatsapp.MetaCloudConfig{
				AccessToken: s["access_token"], PhoneNumberID: phoneNumberID, APIVersion: s["api_version"],
			})
			if metadata == nil {
				metadata = map[string]any{}
			}
			return p.SendWhatsApp(ctx, "", []string{to}, body, metadata)
		},
		Record: func(ctx context.Context, tenantID uuid.UUID, m wapool.Inbound) error {
			// MarketFlow may name a business this service has not met; its inbox needs the row.
			if _, err := syncer.SyncTenantByID(ctx, tenantID); err != nil {
				return err
			}
			return inbox.RecordInbound(ctx, tenantID, m.PhoneNumberID, m.MessageID, m.From, m.Type, m.Text, m.ContactName)
		},
		CanReply: canReply(wallet, log),
		Ready: func(ctx context.Context, cfg wapool.Config) ([]uuid.UUID, error) {
			holders, err := wallet.Holders(ctx, credits.ServiceWhatsAppService)
			if err != nil {
				return nil, err
			}
			return sharedNumberUsers(ctx, client, pm.HasOwnNumber, cfg, holders)
		},
		HasOwnNumber: func(ctx context.Context, tenantID uuid.UUID) bool {
			own, err := pm.HasOwnNumber(ctx, tenantID.String())
			return err == nil && own
		},
		OwnNumber: func(ctx context.Context, tenantID uuid.UUID) string { return pm.OwnNumber(ctx, tenantID.String()) },
		Filed:     filed,
		Name:      signer.Name,
	}

	eventslib.SubscribeQueueWithRebind(log, js, "notifications", handlers.SubjectWhatsAppPoolInbound, poolAskDurable,
		func(msg *nats.Msg) {
			m, err := wapool.ParseInbound(msg.Data)
			if err != nil {
				log.Warn("dropping a malformed shared number message", zap.Error(err))
				_ = msg.Ack()
				return
			}
			hctx, cancel := context.WithTimeout(ctx, poolAskTimeout)
			defer cancel()
			if err := asker.Handle(hctx, m); err != nil {
				log.Warn("shared number message will be retried", zap.Error(err))
				delay := 10 * time.Second
				if md, mdErr := msg.Metadata(); mdErr == nil && md.NumDelivered > 1 {
					delay *= time.Duration(md.NumDelivered * md.NumDelivered)
				}
				_ = msg.NakWithDelay(delay)
				return
			}
			_ = msg.Ack()
		},
		nats.Durable(poolAskDurable),
		nats.AckExplicit(),
		nats.DeliverNew(),
		nats.MaxDeliver(poolAskMaxDeliver),
		nats.AckWait(poolAskTimeout+15*time.Second),
		nats.ManualAck(),
	)
}

// lookupPoolBusiness asks MarketFlow, which owns contacts, which business the sender means.
// current is the one they are in a chat with, so MarketFlow answers only when they want another.
func lookupPoolBusiness(ctx context.Context, sc *serviceclient.Client, serviceKey string, m wapool.Inbound) (wapool.Answer, error) {
	var out wapool.Answer
	resp, err := sc.Post(ctx, "/api/v1/internal/whatsapp/pool-ask",
		map[string]string{"phone": m.From, "text": m.Text, "reply_id": m.ReplyID, "current": m.TenantID},
		map[string]string{"X-API-Key": serviceKey})
	if err != nil {
		return out, err
	}
	if resp.StatusCode != http.StatusOK {
		return out, fmt.Errorf("pool-ask answered %d", resp.StatusCode)
	}
	err = resp.DecodeJSON(&out)
	return out, err
}
