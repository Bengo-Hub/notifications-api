package main

import (
	"context"
	"fmt"

	"encoding/json"
	"errors"
	templatesmod "github.com/bengobox/notifications-api/internal/modules/templates"
	"github.com/redis/go-redis/v9"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"

	sharedcache "github.com/Bengo-Hub/cache"
	"github.com/Bengo-Hub/httpware/pii"
	eventslib "github.com/Bengo-Hub/shared-events"
	ratelimit "github.com/Bengo-Hub/shared-ratelimit"
	serviceclient "github.com/Bengo-Hub/shared-service-client"
	"github.com/Bengo-Hub/shared-service-client/crm"

	"github.com/bengobox/notifications-api/internal/channelhealth"
	entdb "github.com/bengobox/notifications-api/internal/database"
	"github.com/bengobox/notifications-api/internal/ent"
	"github.com/bengobox/notifications-api/internal/erpcalendar"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"
	"go.uber.org/zap"

	"github.com/bengobox/notifications-api/internal/config"
	"github.com/bengobox/notifications-api/internal/contacts"
	"github.com/bengobox/notifications-api/internal/encryption"
	"github.com/bengobox/notifications-api/internal/messaging"
	"github.com/bengobox/notifications-api/internal/modules/wapool"
	"github.com/bengobox/notifications-api/internal/platform/database"
	"github.com/bengobox/notifications-api/internal/platform/events"
	"github.com/bengobox/notifications-api/internal/platform/templates"
	"github.com/bengobox/notifications-api/internal/providers"
	"github.com/bengobox/notifications-api/internal/providers/email"
	"github.com/bengobox/notifications-api/internal/providers/push"
	"github.com/bengobox/notifications-api/internal/shared/logger"

	"github.com/bengobox/notifications-api/internal/modules/broadcasts"
	"github.com/bengobox/notifications-api/internal/modules/credits"
	"github.com/bengobox/notifications-api/internal/modules/deliverystatus"
	"github.com/bengobox/notifications-api/internal/modules/engagement"
	"github.com/bengobox/notifications-api/internal/modules/identity"
	"github.com/bengobox/notifications-api/internal/modules/occasions"
	"github.com/bengobox/notifications-api/internal/modules/preferences"
	"github.com/bengobox/notifications-api/internal/modules/suppression"
	"github.com/bengobox/notifications-api/internal/modules/tenant"
	"github.com/bengobox/notifications-api/internal/modules/whatsappinbox"
	"github.com/bengobox/notifications-api/internal/whatsapp/templatecat"
)

// maskedTo is the log field for a message's recipients: masked addresses, or a device count for
// push. Pod logs never carry a full address, phone number or push token.
func maskedTo(m any) zap.Field {
	var msg *messaging.Message
	switch v := m.(type) {
	case messaging.Message:
		msg = &v
	case *messaging.Message:
		msg = v
	}
	if msg == nil {
		return zap.Skip()
	}
	if msg.Channel == "push" {
		return zap.Int("devices", len(msg.To))
	}
	out := make([]string, len(msg.To))
	for i, a := range msg.To {
		out[i] = pii.Mask(a)
	}
	return zap.Strings("to", out)
}

// recordDeliveryLog writes the outcome of one delivery attempt (sent, failed or skipped). This
// worker is the only writer: every producer (HTTP enqueue, domain-event consumers, broadcasts)
// funnels through deliver(). tenantID must be the resolved UUID. Push messages are logged as one
// row with a device count, never the tokens themselves (a Web Push token carries the
// subscription's keys). Best-effort: a logging failure must never affect ack/nak decisions.
func recordDeliveryLog(ctx context.Context, client *ent.Client, msg *messaging.Message, tenantID, status, preview string, reason error) {
	if client == nil || len(msg.To) == 0 {
		return
	}
	recipients := msg.To
	if msg.Channel == "push" {
		summary := fmt.Sprintf("%d devices", len(msg.To))
		if len(msg.To) == 1 {
			summary = "1 device"
		}
		recipients = []string{summary}
	}
	builders := make([]*ent.DeliveryLogCreate, 0, len(recipients))
	for _, recipient := range recipients {
		b := client.DeliveryLog.Create().
			SetTenantID(tenantID).
			SetTemplateID(msg.TemplateID).
			SetChannel(msg.Channel).
			SetRecipient(recipient).
			SetStatus(status)
		if msg.RequestID != "" {
			b.SetMessageID(msg.RequestID)
		}
		meta := map[string]any{}
		if preview != "" {
			meta["preview"] = preview
		}
		if outlet, _ := msg.Metadata[messaging.MetaOutletID].(string); outlet != "" {
			meta[messaging.MetaOutletID] = outlet
		}
		// A bounce that comes back later is reported to the service the message was for.
		if ref, ok := messaging.ReferenceOf(msg.Metadata); ok {
			messaging.Correlate(meta, ref)
		}
		if len(meta) > 0 {
			b.SetMetadata(meta)
		}
		// Why a message was skipped or failed, so the activity modal says more than "Not sent"
		// (owner, 7 December 2026). Addresses and numbers in a provider's error are hidden.
		if detail := deliveryReason(reason); detail != "" {
			b.SetErrorDetail(detail)
		}
		// Meta's message id, so its status webhook can move the row to delivered, read or failed.
		if id, _ := msg.Metadata[messaging.MetaSentMessageID].(string); id != "" {
			b.SetProviderMessageID(id)
		}
		builders = append(builders, b)
	}
	_ = client.DeliveryLog.CreateBulk(builders...).Exec(ctx)
}

// maxDeliveryAttempts caps how many times the worker tries to DELIVER a single
// notification before dead-lettering it. One attempt only: the deliver() path
// already falls back across providers (tenant SMTP -> platform SMTP) within that
// single attempt, so a failure means every fallback option was already exhausted.
// Redelivering would just hammer a blocked provider (e.g. Zoho "550 5.4.6 Unusual
// sending activity detected"), making the block worse. The one exception is an email
// refused only for now (SMTP 4yz, or no connection): it is put aside and tried again
// after a pause (email_later.go).
const maxDeliveryAttempts = 1

// subscribeWithRetry attempts a JetStream subscription with exponential backoff.
// After a pod restart, NATS may still consider the previous durable consumer
// binding active until its heartbeat expires. This retries until it succeeds.
// If background is true, runs the retry loop in a goroutine and returns immediately.
func subscribeWithRetry(ctx context.Context, js nats.JetStreamContext, logg *zap.Logger, name string, background bool, subscribeFn func() (*nats.Subscription, error)) {
	const maxAttempts = 12
	doSubscribe := func() {
		for attempt := 1; attempt <= maxAttempts; attempt++ {
			_, err := subscribeFn()
			if err == nil {
				logg.Info(name + " subscription established")
				return
			}
			if attempt == maxAttempts {
				logg.Error(name+" subscription failed after retries", zap.Int("attempts", maxAttempts), zap.Error(err))
				return
			}
			backoff := time.Duration(attempt) * 5 * time.Second
			logg.Warn(name+" subscription failed, retrying", zap.Int("attempt", attempt), zap.Duration("backoff", backoff), zap.Error(err))
			select {
			case <-time.After(backoff):
			case <-ctx.Done():
				return
			}
		}
	}
	if background {
		go doSubscribe()
	} else {
		doSubscribe()
	}
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	cfg, err := config.Load()
	if err != nil {
		log.Fatalf("config load failed: %v", err)
	}
	logg, err := logger.New(cfg.App.Env)
	if err != nil {
		log.Fatalf("logger init failed: %v", err)
	}

	nc, err := events.Connect(cfg.Events)
	if err != nil {
		logg.Fatal("nats connect failed", zap.Error(err))
	}
	js, err := nc.JetStream()
	if err != nil {
		logg.Fatal("jetstream init failed", zap.Error(err))
	}
	subject := cfg.Events.Subject
	if subject == "" {
		subject = "notifications.events"
	}
	// Ensure stream exists
	if _, err := js.StreamInfo(cfg.Events.StreamName); err != nil {
		if _, err := js.AddStream(&nats.StreamConfig{
			Name:      cfg.Events.StreamName,
			Subjects:  []string{subject},
			Retention: nats.LimitsPolicy,
			Storage:   nats.FileStorage,
			MaxAge:    7 * 24 * time.Hour,
		}); err != nil {
			logg.Fatal("stream ensure failed", zap.Error(err))
		}
	}

	tpl := templates.New(cfg.Templates)
	// Built once at startup, not per-message — see buildTemplateChannels' own comment.
	templateChannels := buildTemplateChannels(ctx, tpl, logg)

	// DB for provider overrides and billing
	client, err := entdb.NewClient(ctx, cfg.Postgres)
	if err != nil {
		logg.Fatal("failed to connect to ent", zap.Error(err))
	}
	// The worker renders with the same DB-stored template edits as the API, and drops its cached
	// copy when an edit is saved on any pod.
	tpl.SetStore(templatesmod.NewOverrideStore(client))
	if nc != nil {
		tpl.SetInvalidator(eventslib.NewBroadcaster(logg, nc, "notifications"))
	}
	defer client.Close()

	// NOTE: schema DDL is owned by the migrate binary (cmd/migrate, direct connection) run by the
	// entrypoint — NOT here. Running Schema.Create through the runtime (pgbouncer transaction-pooled)
	// connection is unsafe + redundant, so the worker no longer auto-migrates.

	// SMS and WhatsApp balances, plans and overage are owned by subscriptions-api; the worker only
	// charges each send against it.
	creditsClient := credits.New(serviceclient.New(serviceclient.DefaultConfig(cfg.Services.SubscriptionsAPI, "subscriptions-api", logg)), cfg.Security.APIKey)
	dbPool, err := database.NewPool(ctx, cfg.Postgres)
	if err != nil {
		logg.Warn("postgres not available for provider overrides", zap.Error(err))
	}

	// Sync platform owner tenant
	tenantSyncer := tenant.NewSyncer(client, cfg.Services.AuthAPI)
	// Refresh so a rename in auth-api (the platform's legal name signs platform emails) is picked
	// up on every deploy; fall back to the local copy when auth-api is unreachable.
	platformID, err := tenantSyncer.Refresh(ctx, "codevertex")
	if err != nil {
		platformID, err = tenantSyncer.SyncTenant(ctx, "codevertex")
	}
	if err != nil {
		logg.Warn("failed to sync platform owner, using fallback", zap.Error(err))
	}
	platformIDStr := platformID.String()

	// Resolve the provider-credential decryption key DB-first (platform-owner-configurable
	// ServiceConfig encryption_key, tenant_id IS NULL) with env fallback.
	keyProvider := encryption.NewKeyProvider(client, cfg.Security.EncryptionKey)
	pm := providers.NewManager(dbPool, cfg.Postgres, cfg.Providers, keyProvider.Primary(ctx), cfg.App.Env, platformIDStr)
	reach := tenant.NewReach(cfg.Services.AuthAPI, cfg.Security.APIKey)
	signer := tenant.NewSigner(client, reach)
	pm.SignerName = signer.Name

	durable := "notifications-worker"
	// Redis for cached auth-api tenant data (branding, contact info)
	// Shared constructor: pool, 500ms timeouts. A failed ping is logged, not fatal; the client
	// reconnects on its own (same posture as before).
	redisClient, redisErr := sharedcache.NewRedis(ctx, sharedcache.RedisConfig{
		Addr: cfg.Redis.Addr, Password: cfg.Redis.Password, DB: cfg.Redis.DB, DialTimeout: cfg.Redis.DialTimeout,
	})
	if redisErr != nil {
		logg.Warn("redis not reachable at startup", zap.Error(redisErr))
	}
	emailGuardian := newEmailGuard(redisClient, cfg.Providers.EmailMaxPerHour, cfg.Providers.EmailBurst, cfg.Providers.EmailValidateMX, logg)

	// WhatsApp sends spend the credits of the category Meta actually bills (its live category,
	// kept by the API's webhook and sweep), not only the one we submitted (16 November 2026).
	liveCategories := templatecat.NewCache(templatecat.NewStore(nilIfTyped(redisClient)))
	liveCategories.Run(ctx, time.Minute)
	credits.SetLiveCategories(liveCategories.Lookup)

	// Shared cache-aside helper for tenant branding (auto-fetches from auth-api on miss)
	tenantCache := sharedcache.New(redisClient, logg)

	// Tenant resolver for event consumers and template branding
	tr := newTenantResolver(client, tenantCache, cfg.Services.AuthAPI)
	tr.outlets = newOutletBrands(tenantCache, cfg.Services.AuthAPI, cfg.Services.OutletBrandTTL)

	// Customer name, email and phone come from the MarketFlow CRM when an event carries
	// crm_contact_id; the event's own fields are the fallback. Cached in process for 5 minutes.
	crmContacts := contacts.New(crm.New(cfg.Services.MarketflowServiceURL, cfg.Security.APIKey, logg.Named("crm")), logg.Named("contacts"))

	// Paid channels are gated at the source: every consumer publishes through messaging.Publish,
	// which drops an SMS or WhatsApp message for a tenant with no plan, bundle or credit before it
	// is queued, rendered or logged.
	messaging.SetChannelGate(credits.NewSendGate(creditsClient, func(ctx context.Context, tenant string) (uuid.UUID, bool) {
		if id, err := uuid.Parse(tenant); err == nil {
			return id, true
		}
		if t, err := tr.resolve(ctx, tenant); err == nil && t != nil {
			return t.ID, true
		}
		return uuid.Nil, false
	}, time.Minute, logg.Named("send_gate")).Blocked)

	// Per-tenant notification gate: EVERY producer (domain-event consumers, HTTP/S2S
	// enqueue, ERP relay) converges on this worker, so enforcing here covers the whole
	// platform. Locked security templates always pass; essential types default ON;
	// optional types deliver only when the tenant enabled them in settings.
	prefGate := preferences.NewGate(client, redisClient, logg)

	// Nurture steps report sent, failed and later engagement back to MarketFlow (package engagement).
	engagementTracker := engagement.New(nilIfTyped(redisClient), nc, logg)
	// A run of failed SMS sends switches SMS credits off in subscriptions-api (channelhealth).
	channelHealth := channelhealth.NewTracker(channelhealth.NATS(nc, logg))

	// Opt-outs (unsubscribes, STOP replies, bounces), shared by single marketing sends and broadcasts.
	optOuts := suppression.NewService(client, keyProvider.Candidates(ctx)...)

	// Emails the mail server turned down for now wait here for their next try.
	later := newLaterMail(js, nc, cfg.Events, cfg.Providers.EmailRetryWaits, cfg.Providers.EmailCodeRetryWaits, logg.Named("later"))
	later.start(ctx, js, cfg.Events.StreamName)

	msgHandler := func(m *nats.Msg) {
		var msg messaging.Message
		if err := json.Unmarshal(m.Data, &msg); err != nil {
			logg.Error("invalid message, dropping", zap.Error(err))
			_ = m.Ack() // unrecoverable — don't retry
			return
		}

		// Notification-preferences gate (before render/deliver). msg.TenantID may be a
		// slug — resolve to the UUID the ServiceConfig rows are keyed by.
		gateTenant := msg.TenantID
		if _, perr := uuid.Parse(gateTenant); perr != nil && gateTenant != "" {
			if t, rErr := tr.resolve(ctx, gateTenant); rErr == nil {
				gateTenant = t.ID.String()
			}
		}
		// A platform mail (welcome, legal notice) names no tenant. The delivery log needs one, so
		// those rows stand under the platform's own; before, they were lost without a word.
		logTenant := gateTenant
		if logTenant == "" {
			logTenant = platformIDStr
		}
		// A WhatsApp wording of another notice (MetaPreferenceKey) also stops when that notice is
		// switched off; its own row governs its channel.
		baseType, _ := msg.Metadata[messaging.MetaPreferenceKey].(string)
		if !prefGate.Enabled(ctx, gateTenant, msg.TemplateID, msg.Channel) ||
			(baseType != "" && baseType != msg.TemplateID && !prefGate.Enabled(ctx, gateTenant, baseType, "")) {
			logg.Info("notification disabled by tenant preferences, dropping",
				zap.String("template", msg.TemplateID),
				zap.String("tenant_id", msg.TenantID),
				zap.String("channel", msg.Channel))
			publishDeliveryStatus(nc, msg, deliverystatus.Skipped, errors.New("this notice is switched off in the notification settings"), logg)
			_ = m.Ack()
			return
		}

		// A marketing template sent on its own keeps its recipients' opt-outs (marketing_optout.go).
		// A lookup that fails holds the message: consent is never assumed.
		keep, optErr := marketingOptOut(ctx, optOuts, cfg.HTTP.PublicBaseURL, &msg, gateTenant, func() string {
			if t, err := tr.resolve(ctx, gateTenant); err == nil && t != nil {
				return dialCodeForCountry(t.Country)
			}
			return ""
		})
		if optErr != nil || !keep {
			reason := errSkippedNoSend
			if optErr != nil {
				reason = fmt.Errorf("%w: opt-outs not read: %w", errSkippedNoSend, optErr)
			}
			logg.Info("marketing message not sent to opted-out recipients",
				zap.String("template", msg.TemplateID), zap.String("tenant_id", msg.TenantID),
				zap.String("channel", msg.Channel), zap.Error(optErr))
			recordDeliveryLog(ctx, client, &msg, logTenant, "skipped", "", reason)
			broadcasts.RecordOutcome(ctx, client, &msg, "skipped", reason)
			_ = m.Ack()
			return
		}

		// Determine retry attempt from NATS metadata
		meta, _ := m.Metadata()
		attempt := uint64(1)
		if meta != nil {
			attempt = meta.NumDelivered
		}

		// A message for one outlet renders with the outlet's brand and sends through the outlet's
		// scope (outlet_brand.go); any other message is unchanged.
		sendCtx := withMessageOutlet(ctx, tr, &msg, logg)

		// Render template
		rendered, renderErr := renderMessage(sendCtx, cfg, tpl, tr, &msg, logg)
		if renderErr != nil {
			logg.Error("template render failed, dropping", zap.String("template", msg.TemplateID), zap.Error(renderErr))
			publishDeliveryStatus(nc, msg, deliverystatus.Failed, errors.New("the message could not be put together"), logg)
			_ = m.Ack() // template errors are not transient
			return
		}

		// Deliver via provider
		// Charge key: the stream sequence is stable per message and the attempt number separates a
		// retry (whose earlier attempt was refunded) from a redelivery of the same attempt.
		chargeKey := "n" + uuid.NewString()
		if meta != nil {
			chargeKey = fmt.Sprintf("n%d:a%d", meta.Sequence.Stream, attempt)
		}
		deliverErr := deliver(sendCtx, cfg, pm, emailGuardian, creditsClient, tr, dbPool, nilIfTyped(redisClient), &msg, rendered, chargeKey, optOuts, logg)
		if errors.Is(deliverErr, errSkippedNoSend) {
			// Deliberately not sent (no valid/verified recipient, no SMS credit, no WhatsApp
			// subscription/quota, etc.) — deliver() already logged the specific reason. Ack so
			// the single-attempt worker doesn't dead-letter or retry a send that will never
			// become possible on its own, but record/log it as skipped, not delivered: this
			// used to fall through to the "sent"/"delivered" branch below unconditionally,
			// so delivery_log (and anyone reading these logs) reported every one of these as
			// successfully sent.
			if !isUnpaidSkip(deliverErr) {
				recordDeliveryLog(ctx, client, &msg, logTenant, "skipped", deliveryPreview(&msg, rendered), deliverErr)
			}
			broadcasts.RecordOutcome(ctx, client, &msg, "skipped", deliverErr)
			publishDeliveryStatus(nc, msg, deliverystatus.Skipped, deliverErr, logg)
			logg.Info("message skipped (not delivered)",
				zap.String("channel", msg.Channel),
				zap.String("template", msg.TemplateID),
				maskedTo(msg),
				zap.Uint64("attempt", attempt),
			)
			_ = m.Ack()
			return
		}
		if deliverErr != nil {
			logg.Warn("delivery failed",
				zap.String("channel", msg.Channel),
				zap.String("template", msg.TemplateID),
				zap.Uint64("attempt", attempt),
				zap.Error(deliverErr),
			)

			if wait, ok := later.hold(ctx, msg, deliverErr); ok {
				logg.Info("email put aside for another try",
					zap.String("template", msg.TemplateID),
					zap.String("request_id", msg.RequestID),
					maskedTo(msg),
					zap.Int("tries", mailTries(msg)+1),
					zap.Duration("wait", wait),
				)
				_ = m.Ack()
				return
			}

			if attempt >= maxDeliveryAttempts {
				logg.Error("delivery failed, dropping (single-attempt policy; provider fallback already exhausted)",
					zap.String("channel", msg.Channel),
					zap.String("tenant_id", msg.TenantID),
					zap.String("request_id", msg.RequestID),
					maskedTo(msg),
					zap.Uint64("attempts", attempt),
					zap.Error(deliverErr),
				)
				recordDeliveryLog(ctx, client, &msg, logTenant, "failed", deliveryPreview(&msg, rendered), deliverErr)
				broadcasts.RecordOutcome(ctx, client, &msg, "failed", deliverErr)
				publishDeliveryStatus(nc, msg, deliverystatus.Failed, deliverErr, logg)
				engagementTracker.MessageFailed(msg, deliverErr)
				channelHealth.Failed(msg.Channel, deliverErr.Error())
				_ = m.Ack() // dead-letter: do not redeliver and hammer a blocked/rate-limited provider
			} else {
				// NAck triggers redelivery after AckWait (30s) — only reachable if maxDeliveryAttempts is raised >1
				_ = m.Nak()
			}
			return
		}

		recordDeliveryLog(ctx, client, &msg, logTenant, "sent", deliveryPreview(&msg, rendered), nil)
		broadcasts.RecordOutcome(ctx, client, &msg, "sent", nil)
		publishDeliveryStatus(nc, msg, deliverystatus.Sent, nil, logg)
		engagementTracker.MessageSent(ctx, msg)
		channelHealth.Sent(msg.Channel)
		logg.Info("message delivered",
			zap.String("channel", msg.Channel),
			zap.String("template", msg.TemplateID),
			maskedTo(msg),
			zap.Uint64("attempt", attempt),
		)
		_ = m.Ack()
	}

	eventslib.SubscribeQueueWithRebind(logg, js, cfg.Events.StreamName, subject, durable, msgHandler, nats.Durable(durable), nats.ManualAck(), nats.AckWait(30*time.Second), nats.MaxDeliver(maxDeliveryAttempts))

	// Broadcasts: occasion planner, audience materialiser and paced dispatcher. Every job is safe
	// to run on every worker pod (Redis locks, unique indexes, SKIP LOCKED claims).
	occasionSvc := occasions.NewService(client, logg).
		WithGazetted(erpcalendar.New(cfg.Services.ERPAPI, cfg.Security.APIKey, cfg.Services.ERPPlatformTenantID))
	if err := occasionSvc.Seed(ctx); err != nil {
		logg.Warn("occasion catalog seed failed", zap.Error(err))
	}
	broadcastEngine := &broadcasts.Engine{
		Client:     client,
		Pool:       dbPool,
		NATS:       nc,
		Events:     cfg.Events,
		Redis:      nilIfTyped(redisClient),
		Limiter:    ratelimit.NewLimiter(nilIfTyped(redisClient), logg, "notifications"),
		Suppress:   optOuts,
		Occasions:  occasionSvc,
		PlatformID: platformIDStr,
		PublicURL:  cfg.HTTP.PublicBaseURL,
		Signer:     signer,
		Log:        logg,
		Resolvers: broadcasts.DefaultResolvers(broadcasts.ResolverConfig{AuthAPI: cfg.Services.AuthAPI, MarketflowAPI: cfg.Services.MarketflowAPI, MaskaniAPI: cfg.Services.MaskaniAPI, APIKey: cfg.Security.APIKey, PlatformTenantID: platformIDStr, ExcludedTenants: cfg.Services.BroadcastExcludedTenants,
			MoreExcluded: broadcasts.ExcludedTenantsSetting(client), Logger: logg.Named("broadcasts.audience")}),
	}
	startTenantSync(ctx, tenantSyncer, reach, logg.Named("tenant.sync"))
	broadcastEngine.Start(ctx)

	// Monthly WhatsApp inbox backup to the Google Drive a business connected
	// (docs/whatsapp-inbox-device-storage.md).
	startInboxArchive(ctx, client, keyProvider, cfg, nilIfTyped(redisClient), logg)

	// Start fleet lifecycle event consumer (logistics-service → email notifications)
	startFleetConsumer(ctx, nc, js, cfg, tr, logg)

	// Start inventory stock event consumer (inventory-service → low stock alerts)
	startInventoryConsumer(ctx, nc, js, cfg, tr, logg)

	// Start library event consumer (library-service → overdue / hold-ready / fine / member alerts)
	startLibraryConsumer(ctx, nc, js, cfg, tr, crmContacts, logg)

	// Start order status event consumer (ordering-service → customer notifications)
	startOrderConsumer(ctx, nc, js, cfg, tr, prefGate, templateChannels, crmContacts, logg)

	// Start subscription lifecycle event consumer (subscriptions-service → tenant admin
	// notifications, and custom-addon fulfillment for SMS credits / WhatsApp plans)
	startSubscriptionConsumer(ctx, nc, js, cfg, tr, logg)
	// Low-balance alerts for every credit and provider (billing.balance.low).
	startBalanceLowConsumer(ctx, nc, js, cfg, tr, logg)
	// Somebody wrote to a business that has no WhatsApp credits to answer them.
	if redisClient != nil {
		startNoCreditsConsumer(ctx, nc, js, cfg, tr, wapool.NewRouter(redisClient), dbPool, logg)
	}
	// Email hosting renewal pay link (subscriptions-api email licence lifecycle)
	startEmailRenewalDueConsumer(ctx, nc, js, cfg, tr, logg)

	// Start auth notification consumer (auth-service → welcome emails, plain NATS)
	startAuthNotificationConsumer(ctx, nc, cfg, tr, logg)

	// Start reseller application decision consumer (auth-service → Certified Reseller
	// Program applicant approve/reject emails, plain NATS)
	startResellerApplicationNotificationConsumer(ctx, nc, cfg, logg)
	// Material Terms of Service or Privacy Policy change, one email per user (auth-api fan-out)
	startLegalChangeNoticeConsumer(ctx, nc, cfg, later, logg)

	// Start treasury event consumer (treasury-service → payment/invoice notifications)
	startTreasuryConsumer(ctx, nc, js, cfg, tr, pm, dbPool, prefGate, templateChannels, logg)

	// Start delivery task event consumer (logistics-service → delivery status notifications)
	startDeliveryConsumer(ctx, nc, js, cfg, tr, client, crmContacts, logg)

	// Start POS event consumer (pos-service → order/payment notifications)
	startPosConsumer(ctx, nc, js, cfg, tr, crmContacts, logg)

	// Hadia's daily owner gift summary (N3): held alerts live in Postgres. Without the pool every
	// owner alert goes out at once, as before.
	var hadiaDigestJob *hadiaDigest
	if dbPool != nil {
		hadiaDigestJob = newHadiaDigest(dbPool, tr, nc, cfg, broadcastEngine.Suppress, logg)
	}

	// Start the scheduled jobs: plan expiry warnings (when subscriptions-api is configured) and the
	// daily summaries.
	var subsClient *serviceclient.Client
	if cfg.Services.SubscriptionsAPI != "" {
		subsCfg := serviceclient.DefaultConfig(cfg.Services.SubscriptionsAPI, "subscriptions-api", logg)
		subsClient = serviceclient.New(subsCfg)
	}
	if subsClient != nil || hadiaDigestJob != nil {
		scheduledNotifier := NewScheduledNotifier(logg, subsClient, nc, cfg, tr, nilIfTyped(redisClient)).WithDigest(hadiaDigestJob)
		scheduledNotifier.Start(ctx)
	}

	// Start ticketing event consumer (ticketing-service → ticket notifications)
	startTicketingConsumer(ctx, nc, js, cfg, tr, logg)

	// Start projects event consumer (projects-service milestones, task mentions and assignments)
	startProjectsConsumer(ctx, nc, js, cfg, tr, client, prefGate, templateChannels, logg)

	// Start maskani event consumer (property platform: bills, receipts, visitor passes, gate alerts)
	startMaskaniConsumer(ctx, nc, js, cfg, tr, client, logg)

	// Start hadia event consumer (gift registry: share message, reservations, one-time codes)
	startHadiaConsumer(ctx, nc, js, cfg, tr, hadiaDigestJob, logg)

	// Ensure digitika JetStream stream exists (published by codevertex-website)
	if _, streamErr := js.StreamInfo("digitika"); streamErr != nil {
		if _, streamErr = js.AddStream(&nats.StreamConfig{
			Name:      "digitika",
			Subjects:  []string{"digitika.>"},
			Retention: nats.LimitsPolicy,
			Storage:   nats.FileStorage,
			MaxAge:    7 * 24 * time.Hour,
		}); streamErr != nil {
			logg.Warn("digitika stream ensure failed (non-fatal)", zap.Error(streamErr))
		}
	}

	// Start digitika event consumer (codevertex-website → enrollment/payment notifications)
	startDigitikaConsumer(ctx, nc, js, cfg, tr, prefGate, templateChannels, logg)

	<-ctx.Done()
	_ = nc.Drain()
}

// renderMessage loads the template, renders it with tenant branding from DB, and returns the rendered content.
func renderMessage(ctx context.Context, cfg *config.Config, tpl *templates.Loader, tr *tenantResolver, msg *messaging.Message, logg *zap.Logger) (string, error) {
	// Always prepend channel to template ID for the loader (e.g. "email/auth/test_email")
	tplID := msg.Channel + "/" + msg.TemplateID
	content, err := tpl.Get(ctx, tplID)
	if err != nil {
		return "", err
	}

	if msg.Channel == "email" {
		basePath := filepath.Join(cfg.Templates.Directory, "email", "shared", "base.html")
		baseBytes, readErr := os.ReadFile(basePath)
		if readErr != nil {
			logg.Warn("base template not found", zap.String("base", basePath), zap.Error(readErr))
		}

		data := map[string]any{}
		for k, v := range msg.Data {
			data[k] = v
		}

		// Load tenant branding from DB
		if t, err := tr.resolveWithBranding(ctx, msg.TenantID); err == nil {
			templates.ApplyBranding(data, t.branding())
			// An email the tenant itself writes shows the tenant as the sender (deliver reads msg.Data).
			if own, _ := msg.Metadata[messaging.MetaSentByTenant].(bool); own && t.Name != "" {
				if msg.Data == nil {
					msg.Data = map[string]any{}
				}
				msg.Data["brand_name"] = t.Name
			}
			// The outlet's brand over the tenant's: what the outlet set wins, the rest inherits.
			if o, ok := outletBrandFrom(ctx); ok {
				templates.ApplyBranding(data, outletTemplateBranding(o))
			}
			// Resolve app URL for this message with cascading priority:
			// 1. Caller explicitly set app_url (service knows its own URL — strongest signal)
			// 2. service_id in message metadata → per-tenant ServiceURLs[service_id]
			// 3. tenant-level AppURL (default, for single-service tenants or SSO-only auth events)
			if _, callerSet := data["app_url"]; !callerSet {
				if svcID, _ := msg.Metadata["service_id"].(string); svcID != "" {
					if u, ok := t.ServiceURLs[svcID]; ok && u != "" {
						data["app_url"] = u
					}
				}
				if _, still := data["app_url"]; !still && t.AppURL != "" {
					data["app_url"] = t.AppURL
				}
			}
			// Auto-build getting_started_link if the caller didn't supply one.
			if _, ok := data["getting_started_link"]; !ok {
				appURL, _ := data["app_url"].(string)
				if appURL != "" {
					data["getting_started_link"] = appURL + "/" + t.Slug
				}
			}
		} else {
			logg.Warn("failed to load tenant branding", zap.String("tenant_id", msg.TenantID), zap.Error(err))
		}

		templates.EmailDefaults(data, time.Now())

		body, subject, err := templates.RenderEmail(string(baseBytes), content, data)
		if err != nil {
			return "", err
		}
		// A template's own subject is used when the sender gave none (the_nook/* templates own
		// their subject line, so the text lives in one place).
		if s, _ := msg.Metadata["subject"].(string); s == "" && subject != "" {
			if msg.Metadata == nil {
				msg.Metadata = map[string]any{}
			}
			msg.Metadata["subject"] = subject
		}
		return body, nil
	}
	return templates.RenderText(content, msg.Data)
}

// deliver sends the rendered message via the appropriate provider.
// verificationExemptTemplate lists the emails that must ALWAYS send even to an unverified
// account, because they are how the user verifies or recovers access. Gating these would
// lock an unverified user out permanently.
//
// digitika/ is exempt as a whole: a learner or guardian gets a portal account the moment they
// enrol, and their address is the one they gave at checkout, so they cannot have verified it
// yet. Gating digitika/portal_account dropped the very email carrying the temporary password,
// leaving the parent portal sign-in impossible; the receipts and reminders are the same
// transactional notices to the same address.
func verificationExemptTemplate(templateID string) bool {
	t := strings.ToLower(templateID)
	for _, p := range []string{"auth/welcome", "auth/password_reset", "auth/otp", "verify", "digitika/"} {
		if strings.Contains(t, p) {
			return true
		}
	}
	return false
}

// unverifiedUserRecipients returns the subset of `to` that map to a KNOWN local user whose
// email is not verified. Addresses with no user row (end customers, tenant contact_email,
// suppliers) are never returned — user-level gating must not touch them.
var (
	platformCCEmailMu      sync.Mutex
	platformCCEmailValue   string
	platformCCEmailExpires time.Time
)

// platformCCEmail returns the platform-wide BCC address (config key
// notifications.platform_cc_email, tenant_id=nil), cached in-process for 60s so the hot
// send path isn't a DB round-trip per email. Fail-open (empty string, no BCC applied) on
// any lookup error or when the setting hasn't been configured — this is a monitoring
// nice-to-have, never something that should block or retry a real send.
func platformCCEmail(ctx context.Context, db *pgxpool.Pool) string {
	platformCCEmailMu.Lock()
	defer platformCCEmailMu.Unlock()
	if time.Now().Before(platformCCEmailExpires) {
		return platformCCEmailValue
	}
	platformCCEmailExpires = time.Now().Add(60 * time.Second)
	platformCCEmailValue = ""
	if db == nil {
		return ""
	}
	var val string
	err := db.QueryRow(ctx,
		`SELECT config_value FROM service_configs WHERE config_key = 'notifications.platform_cc_email' AND tenant_id IS NULL`,
	).Scan(&val)
	if err != nil {
		return ""
	}
	platformCCEmailValue = strings.TrimSpace(val)
	return platformCCEmailValue
}

// unverifiedStaffSQL selects the recipients the gate drops: an unverified account that holds at
// least one role outside the customer-facing set (identity.CustomerFacingRoles), meaning the
// person was added to a tenant on purpose (staff, owner, admin). Customers, learners, parents and
// riders, and any account whose roles were never recorded, are never gated: a customer's address
// is the one they gave at checkout and their mail must arrive.
const unverifiedStaffSQL = `
SELECT DISTINCT lower(email) FROM users
WHERE lower(email) = ANY($1) AND email_verified = false
  AND EXISTS (
    SELECT 1
    FROM jsonb_array_elements_text(
      CASE WHEN jsonb_typeof(metadata->'auth_roles') = 'array' THEN metadata->'auth_roles' ELSE '[]'::jsonb END
    ) AS r(role)
    WHERE NOT (lower(r.role) = ANY($2)))`

func unverifiedUserRecipients(ctx context.Context, db *pgxpool.Pool, to []string) map[string]bool {
	drop := map[string]bool{}
	if db == nil || len(to) == 0 {
		return drop
	}
	lowered := make([]string, len(to))
	for i, e := range to {
		lowered[i] = strings.ToLower(strings.TrimSpace(e))
	}
	rows, err := db.Query(ctx, unverifiedStaffSQL, lowered, identity.CustomerFacingRoles())
	if err != nil {
		return drop // fail-open: never block mail on a lookup error
	}
	defer rows.Close()
	for rows.Next() {
		var e string
		if rows.Scan(&e) == nil {
			drop[e] = true
		}
	}
	return drop
}

// errSkippedNoSend is returned by deliver when it deliberately did not attempt a send
// (no valid/verified recipient, insufficient SMS credit, no WhatsApp subscription/quota,
// etc.) and has already ack'd the message as "nothing to retry" by design. It is
// distinct from a nil error (genuine send success) and from any other non-nil error
// (a real, possibly-retryable failure) so the caller can log and record "skipped"
// instead of the misleading "delivered"/"sent" it used to report for every one of
// these early-return branches, and so the delivery_log table (queried by anyone later
// asking "was this notification actually sent") stops recording a skipped message as sent.
var errSkippedNoSend = errors.New("notifications: send intentionally skipped")

// skipError is errSkippedNoSend with the specific reason, kept on the broadcast recipient row so
// the sender sees why one message was not sent instead of a catch-all. unpaid marks a paid
// channel the sender has no plan or credit for: those are not written to the delivery log (the
// send gate stops them at the source; one reaching the worker only means a balance ran out in
// between), so refused attempts never pile up as rows.
type skipError struct {
	reason string
	unpaid bool
}

func (e skipError) Error() string        { return e.reason }
func (e skipError) Is(target error) bool { return target == errSkippedNoSend }

// skipped reports a deliberate no-send with its reason.
func skipped(reason string) error { return skipError{reason: reason} }

// skippedUnpaid reports a paid-channel send the sender is not entitled to.
func skippedUnpaid(reason string) error { return skipError{reason: reason, unpaid: true} }

// isUnpaidSkip reports a skip that is not logged as a delivery row.
func isUnpaidSkip(err error) bool {
	var se skipError
	return errors.As(err, &se) && se.unpaid
}

func deliver(ctx context.Context, cfg *config.Config, pm *providers.Manager, eg *emailGuard, cc *credits.Client, tr *tenantResolver, dbPool *pgxpool.Pool, rdb redis.UniversalClient, msg *messaging.Message, rendered, chargeKey string, supp *suppression.Service, logg *zap.Logger) (retErr error) {
	channel := strings.ToLower(msg.Channel)
	preferred := ""
	if p, ok := msg.Metadata["provider"].(string); ok {
		preferred = p
	}

	// msg.TenantID may be a slug (e.g. "kura") rather than a UUID.
	// provider_settings rows are keyed by the notifications-api internal UUID, so
	// resolve slug → UUID before any provider or billing lookup.
	resolvedTenantID := msg.TenantID
	tenantResolved := true
	tenantID, parseErr := uuid.Parse(msg.TenantID)
	if parseErr != nil {
		if t, err := tr.resolve(ctx, msg.TenantID); err == nil {
			resolvedTenantID = t.ID.String()
			tenantID = t.ID
		} else {
			tenantResolved = false
			logg.Warn("tenant resolve failed for provider lookup, using raw tenant id",
				zap.String("tenant_id", msg.TenantID), zap.Error(err))
		}
	}

	// Determine which tenant ID to use for provider resolution based on sender scope.
	// Platform scope uses platform provider; tenant scope uses tenant's own provider.
	providerTenantID := resolvedTenantID
	if msg.EffectiveSenderScope() == messaging.SenderScopePlatform {
		providerTenantID = pm.PlatformID
	}

	switch channel {
	case "email":
		subject := "Notification"
		if s, ok := msg.Metadata["subject"].(string); ok && s != "" {
			subject = s
		}
		// Compose "from" with tenant brand name for display (e.g., "Urban Loft Cafe <info@...>")
		fromOverride := msg.From // explicit full "name <email>"/bare-email override, e.g. from erp.email.requested's from_email
		// An outlet that sends as itself shows its own name, never the caller's tenant brand name.
		outlet, forOutlet := outletBrandFrom(ctx)
		ownOutlet := forOutlet && outlet.Own()
		if fromOverride == "" && ownOutlet && outlet.Name != "" {
			fromOverride = outlet.Name
		}
		if fromOverride == "" {
			if brandName, ok := msg.Data["brand_name"].(string); ok && brandName != "" {
				fromOverride = brandName // Provider will wrap as "BrandName <configured-email>"
			}
		}
		replyTo := msg.ReplyTo
		// Platform-scope transactional email with no explicit reply-to replies to info@
		// (platformInfoEmail). Tenant-scope messages use the tenant's own settings below.
		if replyTo == "" && msg.EffectiveSenderScope() == messaging.SenderScopePlatform {
			replyTo = platformInfoEmail
		}
		// A tenant that sends from a no-reply address can name where replies go (its own email
		// settings, reply_to), e.g. Hadia: no-reply@hadiafrica.com, replies to info@hadiafrica.com.
		if replyTo == "" && msg.EffectiveSenderScope() != messaging.SenderScopePlatform {
			// An outlet that sends as itself is answered at its own contact address before the
			// business's, whichever account carries the email.
			contact := ""
			if ownOutlet {
				contact = outlet.Email
			}
			replyTo = pm.EmailReplyTo(ctx, providerTenantID, contact)
		}
		// Optional attachments (e.g. payslip PDFs the ERP sends on erp.email.requested).
		var atts []email.Attachment
		for _, a := range msg.Attachments {
			if len(a.Content) == 0 {
				continue
			}
			atts = append(atts, email.Attachment{Filename: a.Filename, ContentType: a.ContentType, Content: a.Content})
		}
		// Guard the shared provider account: skip invalid/unresolvable/suppressed recipients
		// (no guaranteed bounce, no noisy failure log) and pace the send under the provider's
		// rate limit so a backlog/burst never trips "mail rate exceeded".
		validTo, invalid := eg.ValidRecipients(msg.To)
		if len(invalid) > 0 {
			logg.Warn("skipped invalid email recipients",
				zap.Int("skipped", len(invalid)), zap.String("template", msg.TemplateID))
		}
		var gated []string
		privateLetter, _ := msg.Metadata[messaging.MetaPrivateLetter].(bool)
		// Email-verification gate: drop recipients that ARE a known local user whose email
		// is unverified — that address is either a placeholder (undeliverable) or one the
		// user hasn't proven, and they are being pushed to verify at login. Addresses with
		// no user row (customers, tenant contacts, suppliers) pass untouched, and the
		// verify/welcome/reset templates are always allowed so users can still verify.
		// A broadcast address auth-api already vouched for (it lists only verified addresses) is
		// not second-guessed: our users table is a projection that can lag behind auth, and on
		// 12 Dec 2026 it held back a Jamhuri greeting from an owner who had confirmed her email.
		// A company's letter to its own staff goes to the address HR keeps (messaging.MetaPrivateLetter).
		if authVerified, _ := msg.Metadata[broadcasts.MetaAddressVerified].(bool); !authVerified && !privateLetter && !verificationExemptTemplate(msg.TemplateID) {
			if drop := unverifiedUserRecipients(ctx, dbPool, validTo); len(drop) > 0 {
				kept := make([]string, 0, len(validTo))
				for _, e := range validTo {
					if drop[strings.ToLower(strings.TrimSpace(e))] {
						gated = append(gated, e)
						continue
					}
					kept = append(kept, e)
				}
				if len(gated) > 0 {
					logg.Info("gated email to unverified account(s)",
						zap.Int("gated", len(gated)), zap.String("template", msg.TemplateID))
				}
				validTo = kept
			}
		}
		if len(validTo) == 0 {
			logg.Warn("no valid email recipients, skipping send",
				maskedTo(msg), zap.String("template", msg.TemplateID))
			if len(gated) > 0 {
				return skipped("email address not verified: the account holder has not confirmed it yet")
			}
			return skipped("email address is invalid, has no mail server or bounced before")
		}
		eg.WaitForSlot(ctx, 20*time.Second)

		// Real text/plain alternative, not "" — every email this worker sent
		// was HTML-only with no multipart/alternative part at all, a real
		// spam signal found in the 2026-08-19 deliverability audit.
		plainTextBody := email.HTMLToPlainText(rendered)

		// Platform oversight copy: every client/tenant-facing email also gets a silent BCC to
		// the platform's own notifications inbox (config key notifications.platform_cc_email,
		// tenant_id=nil — platform admin-settable via PUT /platform/config/{key}), so the team
		// keeps visibility on what actually goes out to tenants/customers, on top of the
		// existing per-template professional From/Reply-To addresses. BCC, not a visible CC —
		// a customer-facing invoice/receipt should not expose an internal monitoring address in
		// its headers. Never applied to Locked-class templates (OTP/password-reset/welcome):
		// those already exist specifically to carry a live credential/reset link, so copying
		// them into a second, more broadly-accessible inbox would be a real security regression,
		// not an oversight improvement. Nor to a company's letters to its own people: a payslip is
		// nobody else's business.
		outboundBcc := msg.Bcc
		if !privateLetter && !preferences.IsLocked(msg.TemplateID) {
			if ccEmail := platformCCEmail(ctx, dbPool); ccEmail != "" {
				outboundBcc = append(append([]string{}, msg.Bcc...), ccEmail)
			}
		}

		// Marketing broadcasts carry a one-click unsubscribe URL for the List-Unsubscribe headers.
		if u, _ := msg.Metadata[broadcasts.MetaUnsubscribe].(string); u != "" {
			ctx = email.WithListUnsubscribe(ctx, u)
		}
		// The request id becomes the Message-ID token, so a bounce event from the mail server can be
		// matched back to this message's delivery log row (see internal/modules/maildelivery).
		ctx = email.WithMessageID(ctx, msg.RequestID)
		// A ticket email answers the customer's thread (In-Reply-To and References), so their
		// reply comes back to the same ticket; messages without thread fields get neither header.
		ctx = withEmailThread(ctx, msg.Metadata)
		// The outlet's own account, the business's, then the platform's: each is tried once, and the
		// first failure is the one reported.
		var firstErr, laterErr error
		bcc := outboundBcc
		// The mail server allows 25 emails an hour from one domain to one address, so in a busy hour
		// it turns our oversight copy down. The mail itself goes out all the same.
		ctx = email.WithRefusedCopy(ctx, func(_ string, err error) {
			logg.Info("hidden copy turned down by the mail server, the email went out without it",
				zap.String("template", msg.TemplateID), zap.String("request_id", msg.RequestID), zap.Error(err))
		})
		for _, route := range openRoutes(emailRoutes(ctx, pm, providerTenantID, preferred), eg.ProviderCoolingDown) {
			emailProv, err := pm.GetEmailProvider(route.ctx, route.tenantID, route.preferred)
			if err == nil {
				err = emailProv.SendEmail(route.ctx, fromOverride, validTo, msg.Cc, bcc, replyTo, subject, rendered, plainTextBody, atts)
			}
			if err == nil {
				logg.Info("email sent", zap.String("provider", emailProv.Name()), zap.String("account", route.owner),
					zap.Bool("fallback", firstErr != nil), zap.String("template", msg.TemplateID), zap.Int("recipients", len(validTo)))
				return nil
			}
			if route.owner != providers.OwnerPlatform && isAuthFailureError(err) {
				eg.CoolProvider(route.key, 30*time.Minute)
			}
			logg.Warn("email delivery failed on this account",
				zap.String("tenant_id", msg.TenantID), zap.String("account", route.owner), zap.Error(err))
			if firstErr == nil {
				firstErr = err
			}
			if email.TryLater(err) {
				laterErr = err
			}
			// A retry leaves out the platform's oversight copy, in case that address was refused.
			bcc = msg.Bcc
		}
		// Hard bounce (550 5.1.x) on a single recipient → suppress it so we stop sending
		// to a known-bad mailbox (protects sender reputation; not for 5.4.6 rate errors).
		if isPermanentRecipientError(firstErr) && len(validTo) == 1 {
			eg.Suppress(validTo[0], 30*24*time.Hour)
		}
		// The business's own account may fail for good (a wrong password) while the platform's
		// account only asks for patience. Then the mail is worth another try.
		if laterErr != nil && !email.TryLater(firstErr) {
			return fmt.Errorf("%v; then: %w", firstErr, laterErr)
		}
		return firstErr

	case "sms":
		smsProv, _ := pm.GetSMSProvider(ctx, providerTenantID, preferred)

		// Platform-scope sends (OTPs, admin/ops alerts — see messaging.SenderScopePlatform) are
		// never billed to a tenant's own credit balance, so gating them on a tenant balance
		// makes no sense — there's no tenant to charge. Instead, check the REAL provider account
		// balance directly (fail-open on a balance-check error: a monitoring hiccup must not
		// block an OTP or a security alert; the send itself would still fail cleanly if the real
		// balance is genuinely insufficient, now correctly surfaced instead of silently swallowed).
		if msg.EffectiveSenderScope() == messaging.SenderScopePlatform {
			if balProv, ok := smsProv.(interface {
				GetBalance(context.Context) (float64, error)
			}); ok {
				if bal, balErr := balProv.GetBalance(ctx); balErr == nil && bal <= 0 {
					logg.Warn("sms send skipped: real provider account balance is zero (platform-scope, not tenant-billed)",
						zap.String("template", msg.TemplateID))
					return skipped("the platform SMS account balance is zero")
				}
			}
			if err := smsProv.SendSMS(ctx, cfg.Providers.DefaultSMSSender, msg.To, rendered); err != nil {
				return err
			}
			logg.Info("sms sent (platform-scope, billed to the real provider account, not a tenant wallet)",
				zap.String("provider", smsProv.Name()), maskedTo(msg))
			return nil
		}

		// Tenant-scope sends (everything else): the sender must hold an active subscription with
		// SMS activated, and every segment to every recipient is charged against its SMS credits
		// (credits only since 12 November 2026: a send that does not fit is refused with "buy SMS
		// credits"), whether the send uses the tenant's own provider or falls back to the platform's. The charge happens before the send and is refunded if the provider
		// rejects it, so a failed send is never billed and an unverifiable one is never free.
		if !tenantResolved || tenantID == uuid.Nil {
			return skippedUnpaid("the sender could not be identified for SMS billing")
		}
		units := int64(credits.SMSSegments(rendered)) * int64(len(msg.To))
		dec, cerr := cc.Consume(ctx, tenantID, credits.ServiceSMS, units, chargeKey, "SMS: "+msg.TemplateID, false)
		if cerr != nil {
			logg.Warn("sms send held: credit check failed (fail-closed)", zap.String("tenant_id", tenantID.String()), zap.Error(cerr))
			return cerr
		}
		if !dec.Allowed {
			logg.Warn("sms send skipped by credit check", zap.String("tenant_id", tenantID.String()),
				zap.String("template", msg.TemplateID), zap.String("reason", dec.Reason))
			return skippedUnpaid(credits.RefusalMessage(credits.ServiceSMS, dec.Reason))
		}
		defer refundOnFailure(ctx, cc, logg, &retErr, dec, tenantID, credits.ServiceSMS, chargeKey)

		// The sender ID the outlet or business saved, else the platform's default (GetSMSProvider).
		// The default used to be passed here, so a saved sender ID was never used.
		smsFrom := ""
		if providerTenantID == pm.PlatformID {
			smsFrom = cfg.Providers.DefaultSMSSender
		}
		if err := smsProv.SendSMS(ctx, smsFrom, msg.To, rendered); err != nil {
			return err
		}
		logg.Info("sms sent", zap.String("provider", smsProv.Name()), maskedTo(msg),
			zap.Int64("units", units), zap.Int64("overage_units", dec.Overage))
		return nil

	case "whatsapp":
		// Every tenant needs an active subscription with WhatsApp activated and credits, the demo and
		// tenants exempt from plans included; subscriptions-api answers exempt for the platform tenant
		// only (owner, 1 January 2027). A platform-scope
		// send from the platform's own number (invoices and reminders the platform sends a tenant)
		// is never charged to the tenant; one from the tenant's own number (a one-time code) is
		// (whatsAppTenantBilled). Each message is one credit per recipient from
		// the credits of its own category (owner, 12 November 2026): the Meta category of its
		// template, or "replies to customers" for a free-form message (credits.WhatsAppServiceFor).
		// It is refunded if the send fails.
		//
		// The number is resolved first: a tenant with no WhatsApp number of its own never sends on
		// the platform's (owner, 9 November 2026), and must not be charged for a message that
		// cannot go out.
		// A tenant's own message (a sign-in code included) goes from its own number even when it
		// is platform scope; see whatsAppNumberTenant.
		waTenantID := whatsAppNumberTenant(msg, resolvedTenantID, pm.PlatformID)
		waProv, err := pm.GetWhatsAppProvider(ctx, waTenantID, preferred)
		if errors.Is(err, providers.ErrNoWhatsAppNumber) {
			return skipped(err.Error())
		}
		if err != nil {
			return err
		}
		// A number Meta reported it cannot deliver to (131026) is skipped for a week for this
		// sender, before anything is charged; its backup number, when there is one, goes instead.
		for len(msg.To) > 0 && whatsAppUnreachable(ctx, dbPool, waTenantID, pm.PlatformID, msg.To[0], msg.Metadata) {
			next, ok := messaging.NextFallback(*msg)
			if !ok {
				return skipped("Meta reported this number cannot receive WhatsApp messages (no WhatsApp account, an old app, " +
					"or Meta's terms not accepted); it is tried again a week after that report. The email copy still goes.")
			}
			logg.Info("whatsapp: number Meta could not reach is skipped, trying the backup number")
			*msg = next
		}
		// A platform-scope message that still goes from the tenant's own number (a sign-in code to
		// its customer or staff) is charged to the tenant too: Meta bills that conversation, so the
		// platform must not carry it (owner, 3 December 2026). See whatsAppTenantBilled.
		// The shared number: a STOP there holds for every business on it, and each business has a
		// daily cap so one cannot spend the number's quality rating. Both before any charge.
		poolRouter := wapool.NewRouter(rdb)
		pool, onPool := pm.SharedPool(ctx, waTenantID)
		if onPool {
			if svc, _ := credits.WhatsAppServiceForMessage(*msg); svc == credits.ServiceWhatsAppMarketing {
				hashes := make([]string, len(msg.To))
				for i, addr := range msg.To {
					hashes[i] = optOutHash(msg.Channel, addr, "")
				}
				out, serr := supp.Suppressed(ctx, &wapool.OptOutTenant, msg.Channel, hashes, true)
				if serr != nil {
					return serr
				}
				if len(out) > 0 {
					return skipped("this person replied STOP on the shared WhatsApp number")
				}
			}
			ok, cerr := poolRouter.Allow(ctx, waTenantID, int64(max(len(msg.To), 1)), pool.DailyCap)
			if cerr != nil {
				return cerr
			}
			if !ok {
				return skipped("the daily limit for the shared WhatsApp number is reached; it opens again tomorrow")
			}
		}
		billing := whatsAppTenantBilled(msg, waTenantID, pm.PlatformID)
		if billing != whatsAppBillNone && (!tenantResolved || tenantID == uuid.Nil) {
			if billing != whatsAppBillTenantNeverBlock {
				return skippedUnpaid("the sender could not be identified for WhatsApp billing")
			}
			logg.Warn("whatsapp sign-in code sent unbilled: sender tenant not identified", zap.String("template", msg.TemplateID))
			billing = whatsAppBillNone
		}
		if billing != whatsAppBillNone {
			units := int64(max(len(msg.To), 1))
			waService, resolved := credits.WhatsAppServiceForMessage(*msg)
			if !resolved {
				templateName, _ := msg.Metadata["template_name"].(string)
				logg.Warn("whatsapp template not in the manifest: billed as order, payment and account updates",
					zap.String("template_id", msg.TemplateID), zap.String("template_name", templateName))
			}
			dec, cerr := cc.Consume(ctx, tenantID, waService, units, chargeKey, "WhatsApp: "+msg.TemplateID, false)
			switch {
			case cerr != nil && billing == whatsAppBillTenantNeverBlock:
				logg.Warn("whatsapp sign-in code sent unbilled: credit service unreachable",
					zap.String("tenant_id", tenantID.String()), zap.Error(cerr))
			case cerr != nil:
				logg.Warn("whatsapp send held: credit check failed (fail-closed)", zap.String("tenant_id", tenantID.String()), zap.Error(cerr))
				return cerr
			case !dec.Allowed && billing == whatsAppBillTenantNeverBlock:
				// A sign-in code never waits on a top-up: a customer locked out of their account
				// costs the tenant more than one message. The empty-balance alert already went to
				// the tenant admin when the last credit was spent.
				logg.Warn("whatsapp sign-in code sent unbilled: tenant has no credits of this kind",
					zap.String("tenant_id", tenantID.String()), zap.String("service", waService), zap.String("reason", dec.Reason))
			case !dec.Allowed:
				logg.Warn("whatsapp send skipped by credit check", zap.String("tenant_id", tenantID.String()),
					zap.String("template", msg.TemplateID), zap.String("service", waService), zap.String("reason", dec.Reason))
				return skippedUnpaid(credits.RefusalMessage(waService, dec.Reason))
			default:
				defer refundOnFailure(ctx, cc, logg, &retErr, dec, tenantID, waService, chargeKey)
			}
		}

		waMetadata := make(map[string]interface{})
		for k, v := range msg.Metadata {
			waMetadata[k] = v
		}
		// Link policy: a free-form send (no approved template) never pastes a raw URL; its link
		// goes out as a tappable button.
		applyWhatsAppLinkButton(waMetadata, msg.Data)

		// One recipient, with backups (metadata fallback_to; platform billing: tenant admin, else
		// main outlet, else tenant phone). A send Meta refuses moves to the next number at once;
		// a send Meta accepts parks the next attempt until its webhook reports the message
		// undelivered (internal/messaging/whatsapp_fallback.go).
		current := *msg
		current.Metadata = waMetadata
		err = waProv.SendWhatsApp(ctx, cfg.Providers.DefaultSMSSender, current.To, rendered, waMetadata)
		for err != nil {
			next, ok := messaging.NextFallback(current)
			if !ok {
				return err
			}
			logg.Info("whatsapp send refused, trying the next number", zap.Int("failed_numbers", len(current.To)), zap.Error(err))
			current = next
			err = waProv.SendWhatsApp(ctx, cfg.Providers.DefaultSMSSender, current.To, rendered, current.Metadata)
		}
		// Meta's message id goes back on the message, so its later status callbacks can be
		// matched to it (engagement tracking for nurture steps).
		if id, _ := current.Metadata[messaging.MetaSentMessageID].(string); id != "" {
			if msg.Metadata == nil {
				msg.Metadata = map[string]any{}
			}
			msg.Metadata[messaging.MetaSentMessageID] = id
		}
		if onPool && len(current.To) > 0 {
			id, _ := current.Metadata[messaging.MetaSentMessageID].(string)
			poolRouter.Remember(ctx, current.To[0], waTenantID, id)
		}
		// What the assistant answers goes in the business's inbox, beside what the customer wrote.
		if tpl, _ := current.Metadata["template_name"].(string); tpl == "" && len(current.To) == 1 && tenantID != uuid.Nil &&
			msg.EffectiveSenderScope() != messaging.SenderScopePlatform {
			id, _ := current.Metadata[messaging.MetaSentMessageID].(string)
			if rerr := whatsappinbox.RecordSent(ctx, dbPool, tenantID, current.To[0], rendered, id); rerr != nil {
				logg.Warn("whatsapp: answer not added to the inbox", zap.Error(rerr))
			}
		}
		if id, _ := current.Metadata[messaging.MetaSentMessageID].(string); id != "" && rdb != nil {
			if next, ok := messaging.NextFallback(current); ok {
				if perr := messaging.ParkWhatsAppFallback(ctx, rdb, id, next); perr != nil {
					logg.Warn("whatsapp: could not keep the backup number for this send", zap.Error(perr))
				}
			}
		}
		logg.Info("whatsapp message sent", zap.String("provider", waProv.Name()), zap.Int("recipients", len(current.To)))
		return nil

	case "push":
		pushProv, err := pm.GetPushProvider(ctx, msg.TenantID)
		if err != nil {
			logg.Warn("push provider unavailable", zap.Error(err))
			return skipped("push is not configured") // non-fatal: FCM may not be configured in all envs
		}
		title, _ := msg.Metadata["push_title"].(string)
		pushData := make(map[string]string)
		for k, v := range msg.Data {
			if s, ok := v.(string); ok {
				pushData[k] = s
			}
		}
		if err := pushProv.SendPush(ctx, msg.To, title, rendered, pushData); err != nil {
			// Devices FCM no longer knows are switched off so later pushes skip them; the send
			// only fails if nothing was delivered.
			var dead *push.UnregisteredTokensError
			if errors.As(err, &dead) {
				if dbPool != nil {
					if _, uerr := dbPool.Exec(ctx,
						`UPDATE device_tokens SET is_active = false, updated_at = now() WHERE token = ANY($1)`, dead.Tokens); uerr != nil {
						logg.Warn("push: deactivate unregistered tokens failed", zap.Error(uerr))
					}
				}
				logg.Info("push: deactivated unregistered device tokens", zap.Int("count", len(dead.Tokens)))
				if dead.Delivered > 0 || dead.Other == nil {
					if dead.Delivered == 0 {
						return skipped("no active device for push")
					}
					logg.Info("push notification sent", zap.String("provider", pushProv.Name()), zap.Int("delivered", dead.Delivered))
					return nil
				}
				return dead.Other
			}
			return err
		}
		logg.Info("push notification sent", zap.String("provider", pushProv.Name()), maskedTo(msg))
		return nil

	default:
		logg.Warn("unknown channel", zap.String("channel", msg.Channel))
		return skipped("unknown channel")
	}
}

// nilIfTyped returns a nil interface for a nil *redis.Client so callers can test rdb == nil.
func nilIfTyped(c *redis.Client) redis.UniversalClient {
	if c == nil {
		return nil
	}
	return c
}

// refundOnFailure returns the units charged for a send when it ends in a real failure. A skip is
// not a failure: the charge is made right before sending, so nothing is held for those.
func refundOnFailure(ctx context.Context, cc *credits.Client, logg *zap.Logger, retErr *error, dec credits.Decision, tenantID uuid.UUID, service, chargeKey string) {
	if !dec.Charged() || *retErr == nil || errors.Is(*retErr, errSkippedNoSend) {
		return
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := cc.Refund(rctx, tenantID, service, chargeKey); err != nil {
		logg.Error("credit refund after failed send did not go through; support must reconcile",
			zap.String("tenant_id", tenantID.String()), zap.String("service", service), zap.String("key", chargeKey), zap.Error(err))
	}
}
