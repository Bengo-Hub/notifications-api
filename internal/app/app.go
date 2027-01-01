package app

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"

	"github.com/Bengo-Hub/httpware/tenantexport"
	authclient "github.com/Bengo-Hub/shared-auth-client"
	eventslib "github.com/Bengo-Hub/shared-events"

	"database/sql"

	sharedcache "github.com/Bengo-Hub/cache"
	ratelimit "github.com/Bengo-Hub/shared-ratelimit"
	serviceclient "github.com/Bengo-Hub/shared-service-client"
	"github.com/Bengo-Hub/shared-service-client/crm"
	"github.com/bengobox/notifications-api/internal/channelhealth"
	"github.com/bengobox/notifications-api/internal/config"
	"github.com/bengobox/notifications-api/internal/contacts"
	entdb "github.com/bengobox/notifications-api/internal/database"
	"github.com/bengobox/notifications-api/internal/encryption"
	"github.com/bengobox/notifications-api/internal/ent"
	enttenant "github.com/bengobox/notifications-api/internal/ent/tenant"
	"github.com/bengobox/notifications-api/internal/erpcalendar"
	"github.com/bengobox/notifications-api/internal/fxrate"
	handlers "github.com/bengobox/notifications-api/internal/http/handlers"
	identityhandler "github.com/bengobox/notifications-api/internal/http/handlers/identity"
	devauth "github.com/bengobox/notifications-api/internal/http/middleware"
	router "github.com/bengobox/notifications-api/internal/http/router"
	"github.com/bengobox/notifications-api/internal/messaging"
	"github.com/bengobox/notifications-api/internal/modules/announcements"
	"github.com/bengobox/notifications-api/internal/modules/broadcasts"
	"github.com/bengobox/notifications-api/internal/modules/credits"
	"github.com/bengobox/notifications-api/internal/modules/deliverystatus"
	"github.com/bengobox/notifications-api/internal/modules/engagement"
	eventsmod "github.com/bengobox/notifications-api/internal/modules/events"
	"github.com/bengobox/notifications-api/internal/modules/identity"
	"github.com/bengobox/notifications-api/internal/modules/maildelivery"
	"github.com/bengobox/notifications-api/internal/modules/occasions"
	"github.com/bengobox/notifications-api/internal/modules/preferences"
	"github.com/bengobox/notifications-api/internal/modules/rbac"
	"github.com/bengobox/notifications-api/internal/modules/suppression"
	templatesmod "github.com/bengobox/notifications-api/internal/modules/templates"
	"github.com/bengobox/notifications-api/internal/modules/tenant"
	"github.com/bengobox/notifications-api/internal/modules/tenantmerge"
	"github.com/bengobox/notifications-api/internal/modules/wapool"
	"github.com/bengobox/notifications-api/internal/modules/whatsappinbox"
	"github.com/bengobox/notifications-api/internal/platform/database"
	"github.com/bengobox/notifications-api/internal/platform/events"
	"github.com/bengobox/notifications-api/internal/platform/outletview"
	"github.com/bengobox/notifications-api/internal/platform/templates"
	"github.com/bengobox/notifications-api/internal/platformkey"
	"github.com/bengobox/notifications-api/internal/providers"
	providerconfig "github.com/bengobox/notifications-api/internal/providers/config"
	"github.com/bengobox/notifications-api/internal/providers/gdrive"
	"github.com/bengobox/notifications-api/internal/rolesync"
	sandboxmod "github.com/bengobox/notifications-api/internal/sandbox"
	"github.com/bengobox/notifications-api/internal/shared/logger"
	"github.com/bengobox/notifications-api/internal/ticketing"
	waprofile "github.com/bengobox/notifications-api/internal/whatsapp/profile"
	"github.com/bengobox/notifications-api/internal/whatsapp/templatecat"
	"github.com/bengobox/notifications-api/internal/whatsapp/tenanttemplates"
	_ "github.com/jackc/pgx/v5/stdlib"
)

type App struct {
	cfg                    *config.Config
	log                    *zap.Logger
	httpServer             *http.Server
	db                     *pgxpool.Pool
	entClient              *ent.Client
	cache                  *redis.Client
	events                 *nats.Conn
	templates              *templates.Loader
	outboxPublisher        *eventslib.Publisher
	crossServiceSubscriber *eventsmod.Subscriber
	whatsappInboxHub       *whatsappinbox.Hub
	// Meta's WhatsApp template categories: a sweep re-reads them every few hours (Run).
	templateCats     *templatecat.Store
	templateAccounts func(context.Context) ([]templatecat.Account, error)
	templateAlert    templatecat.Alerter
	// roleSync pushes notifications_admin and operator to auth-api in the background at start.
	roleSync *rolesync.Syncer
}

// whatsappTemplateAccounts lists every WABA we send from with a token that can read it.
func whatsappTemplateAccounts(m *providers.Manager) func(context.Context) ([]templatecat.Account, error) {
	return func(ctx context.Context) ([]templatecat.Account, error) {
		in, err := m.WhatsAppCostAccounts(ctx)
		if err != nil {
			return nil, err
		}
		out := make([]templatecat.Account, 0, len(in))
		for _, a := range in {
			out = append(out, templatecat.Account{WABAID: a.WABAID, Token: a.AccessToken, APIVersion: a.APIVersion})
		}
		return out, nil
	}
}

// tenantExportHandler serves auth-api's SSO tenant backups (httpware/tenantexport). Nil without an
// INTERNAL_SERVICE_KEY, so the export is never reachable unauthenticated.
func tenantExportHandler(db *sql.DB, internalKey string) http.Handler {
	if internalKey == "" {
		return nil
	}
	return tenantexport.Handler(db, tenantexport.Options{Service: "notifications", InternalKey: internalKey})
}

func New(ctx context.Context) (*App, error) {
	cfg, err := config.Load()
	if err != nil {
		return nil, err
	}

	log, err := logger.New(cfg.App.Env)
	if err != nil {
		return nil, fmt.Errorf("logger init: %w", err)
	}

	dbPool, err := database.NewPool(ctx, cfg.Postgres)
	if err != nil {
		return nil, fmt.Errorf("postgres init: %w", err)
	}

	// Shared constructor: pool, 500ms timeouts. A failed ping is logged, not fatal; the client
	// reconnects on its own (same posture as before).
	redisClient, redisErr := sharedcache.NewRedis(ctx, sharedcache.RedisConfig{
		Addr: cfg.Redis.Addr, Password: cfg.Redis.Password, DB: cfg.Redis.DB, DialTimeout: cfg.Redis.DialTimeout,
	})
	if redisErr != nil {
		log.Warn("redis not reachable at startup", zap.Error(redisErr))
	}

	natsConn, err := events.Connect(cfg.Events)
	if err != nil {
		log.Warn("event bus connection failed", zap.Error(err))
	}
	if natsConn != nil {
		// Drop revoked/rotated API keys from every validator on this pod at once
		// (auth-api broadcasts the key hash; see authclient.InvalidateAPIKeyHash).
		_ = eventslib.NewBroadcaster(log, natsConn, "auth").Subscribe("apikey.changed", func(m eventslib.BroadcastMessage) {
			authclient.InvalidateAPIKeyHash(string(m.Data))
		})
	}

	templateLoader := templates.New(cfg.Templates)

	// Initialize Ent client for provider management
	entClient, err := entdb.NewClient(ctx, cfg.Postgres)
	if err != nil {
		return nil, fmt.Errorf("ent client init: %w", err)
	}
	outletview.Register(entClient)
	// Provider lookups are cached per pod for a few seconds; any saved credential clears this
	// pod's cache so a "test connection" right after saving uses the new values.
	entClient.ProviderSetting.Use(func(next ent.Mutator) ent.Mutator {
		return ent.MutateFunc(func(ctx context.Context, m ent.Mutation) (ent.Value, error) {
			v, err := next.Mutate(ctx, m)
			providerconfig.InvalidateCache()
			return v, err
		})
	})
	// Schema migrations run once per rollout in cmd/migrate (advisory-locked, direct DSN), not
	// here: running them from every API pod on start raced the schema diff across replicas.

	// Dedicated small sql.DB for the tenant export auth-api collects for SSO tenant backups (tenant
	// backups are made from the SSO client area; the platform pg_dumpall covers disaster recovery).
	exportSQLDB, err := sql.Open("pgx", cfg.Postgres.URL)
	if err != nil {
		return nil, fmt.Errorf("export sql.DB init: %w", err)
	}
	exportSQLDB.SetMaxOpenConns(2)
	exportSQLDB.SetMaxIdleConns(1)

	// Sync platform owner tenant
	tenantSyncer := tenant.NewSyncer(entClient, cfg.Services.AuthAPI)
	// Refresh so a rename in auth-api (the platform's legal name signs platform emails) is picked
	// up on every deploy; fall back to the local copy when auth-api is unreachable.
	platformID, err := tenantSyncer.Refresh(ctx, "codevertex")
	if err != nil {
		platformID, err = tenantSyncer.SyncTenant(ctx, "codevertex")
	}
	if err != nil {
		log.Warn("failed to sync platform owner, using fallback", zap.Error(err))
	}
	platformIDStr := platformID.String()

	healthHandler := handlers.NewHealthHandler(log, dbPool, redisClient, natsConn)
	// SMS and WhatsApp balances, plans, bundles and overage are owned by subscriptions-api.
	creditsClient := credits.New(serviceclient.New(serviceclient.DefaultConfig(cfg.Services.SubscriptionsAPI, "subscriptions-api", log.Named("credits.client"))), cfg.Security.APIKey)
	if redisClient != nil {
		creditsClient.TellWith(credits.NewRefusedNotice(natsConn, redisClient, log.Named("refused_notice")))
	}
	// The API publishes too (enqueue, broadcasts, inbox): the same source-side gate as the worker
	// drops SMS and WhatsApp messages for a tenant with no plan, bundle or credit.
	messaging.SetChannelGate(credits.NewSendGate(creditsClient, func(ctx context.Context, t string) (uuid.UUID, bool) {
		if id, err := uuid.Parse(t); err == nil {
			return id, true
		}
		row, err := entClient.Tenant.Query().Where(enttenant.SlugEQ(t)).Only(ctx)
		if err != nil {
			return uuid.Nil, false
		}
		return row.ID, true
	}, time.Minute, log.Named("send_gate")).Blocked)
	notificationHandler := handlers.NewNotificationHandler(log, natsConn, redisClient, cfg.Events, entClient, cfg.Services.SubscriptionsURL, creditsClient, platformIDStr)
	// Template repository backed by DB + Redis cache (2h TTL)
	var templateCache *sharedcache.Aside
	if redisClient != nil {
		templateCache = sharedcache.New(redisClient, log)
	}
	templateRepo := templatesmod.NewRepository(entClient, templateCache)
	// Platform template edits live in the DB (every pod, survives redeploys) and clear every
	// pod's loader cache when saved.
	templateLoader.SetStore(templatesmod.NewOverrideStore(entClient))
	if natsConn != nil {
		templateLoader.SetInvalidator(eventslib.NewBroadcaster(log, natsConn, "notifications"))
	}
	templateHandler := handlers.NewTemplateHandler(templateLoader, templateRepo, notificationHandler)
	// Rendering without sending uses the same loader and the same tenant branding as the worker.
	notificationHandler.SetRenderer(templateLoader, cfg.Templates.Directory, tenantBranding(entClient, templateCache, cfg.Services.AuthAPI, cfg.Services.OutletBrandTTL))
	// Provider-credential encryption key: DB-first (platform-owner configurable via
	// ServiceConfig encryption_key, tenant_id IS NULL), env fallback
	// (SECURITY_ENCRYPTION_KEY). No dev fallback; absent => encryption disabled.
	keyProvider := encryption.NewKeyProvider(entClient, cfg.Security.EncryptionKey)

	// The provider Manager (used by the worker/test paths) consumes a bare key for
	// decryption at rest; seed it with the resolved primary key.
	providerManager := providers.NewManager(dbPool, cfg.Postgres, cfg.Providers, keyProvider.Primary(ctx), cfg.App.Env, platformIDStr)
	signer := tenant.NewSigner(entClient, tenant.NewReach(cfg.Services.AuthAPI, cfg.Security.APIKey))
	providerManager.SignerName = signer.Name
	platformProviders := handlers.NewPlatformProviders(entClient, log, keyProvider, providerManager).
		WithChannelHealth(channelhealth.NATS(natsConn, log))
	outletBrand := waprofile.AuthAPIOutletBrand(entClient, templateCache, cfg.Services.AuthAPI, cfg.Services.OutletBrandTTL)
	tenantProviders := handlers.NewTenantProviders(entClient, log, platformIDStr, keyProvider, providerManager, creditsClient).
		WithOutlets(handlers.OutletLookup(outletBrand))
	encryptionKeyHandler := handlers.NewEncryptionKeyHandler(entClient, log, keyProvider)
	analyticsHandler := handlers.NewAnalyticsHandler(entClient, log)
	announcementSvc := announcements.NewService(entClient)
	announcementHandler := handlers.NewAnnouncementHandler(announcementSvc, log).WithPlatformTenant(platformIDStr)
	// Expired announcements are hard deleted (hourly, once fleet-wide). The branch keeps a nil
	// client from turning into a non-nil interface value.
	if redisClient != nil {
		announcementSvc.StartPurger(ctx, redisClient, log)
	} else {
		announcementSvc.StartPurger(ctx, nil, log)
	}

	// Broadcasts and occasions: the API manages drafts, approvals and opt-outs; the worker sends.
	occasionSvc := occasions.NewService(entClient, log).
		WithGazetted(erpcalendar.New(cfg.Services.ERPAPI, cfg.Security.APIKey, cfg.Services.ERPPlatformTenantID))
	// One opt-out list for links, STOP replies and buttons; each opt-out is announced so MarketFlow
	// clears the contact's consent flag.
	suppressionSvc := suppression.NewService(entClient, keyProvider.Candidates(ctx)...).
		WithNotifier(broadcasts.UnsubscribeNotifier(natsConn, log))
	broadcastHandler := handlers.NewBroadcastHandler(entClient,
		broadcasts.NewService(entClient, log),
		&broadcasts.Drafter{Client: entClient, Occasions: occasionSvc, PlatformID: platformIDStr, Log: log, Signer: signer},
		occasionSvc,
		suppressionSvc,
		broadcasts.DefaultResolvers(broadcasts.ResolverConfig{AuthAPI: cfg.Services.AuthAPI, MarketflowAPI: cfg.Services.MarketflowAPI, MaskaniAPI: cfg.Services.MaskaniAPI, APIKey: cfg.Security.APIKey, PlatformTenantID: platformIDStr, ExcludedTenants: cfg.Services.BroadcastExcludedTenants,
			MoreExcluded: broadcasts.ExcludedTenantsSetting(entClient), Logger: log.Named("broadcasts.audience")}),
		log).WithCompose(cfg.Services.MarketflowAPI, cfg.Services.MarketflowAI, cfg.Security.APIKey)

	deviceTokenHandler := handlers.NewDeviceTokenHandler(log, entClient)
	deviceTokenHandler.SetPushResolver(providerManager)

	settingsHandler := handlers.NewSettingsHandler(log, keyProvider)

	// Initialize RBAC module (constructed before identity so identity.NewService can merge
	// locally-assigned permissions into every resolved user — see identity.Service.GetUser).
	rbacRepo := rbac.NewEntRepository(entClient)
	rbacService := rbac.NewService(rbacRepo, log.Named("rbac"))

	// Initialize identity module (RBAC)
	identityRepo := identity.NewEntRepository(entClient)
	identityService := identity.NewService(identityRepo, log, tenantSyncer, rbacService)

	// Subscribe to auth-service events for user sync (if NATS available)
	if natsConn != nil {
		identityEvents := identity.NewEventHandler(identityService, log)
		if err := identityEvents.SubscribeToAuthEvents(natsConn); err != nil {
			log.Warn("failed to subscribe to auth events for identity sync", zap.Error(err))
		}
	}

	// Initialize auth-service JWT validator
	var authMiddleware *authclient.AuthMiddleware
	var authenticator *identityhandler.Authenticator
	if cfg.Security.RequireJWT {
		authConfig := authclient.DefaultConfig(
			cfg.Security.JWKSURL,
			cfg.Security.Issuer,
			cfg.Security.Audience,
		)
		// For local Docker development, skip TLS verification when connecting to auth-service
		// This allows mkcert certificates to work from inside containers
		var httpClient *http.Client
		if strings.Contains(cfg.Security.JWKSURL, "auth.codevertex.local") ||
			strings.Contains(cfg.Security.JWKSURL, "host.docker.internal") {
			tr := &http.Transport{
				TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
			}
			httpClient = &http.Client{
				Timeout:   10 * time.Second,
				Transport: tr,
			}
			authConfig.HTTPClient = httpClient
		}
		validator, err := authclient.NewValidator(authConfig)
		if err != nil {
			return nil, fmt.Errorf("auth validator init: %w", err)
		}

		// Create identity authenticator with RBAC middleware
		authenticator = identityhandler.NewAuthenticator(log, identityService, validator)

		// Add API key validator if enabled and database URL is provided
		if cfg.Security.EnableAPIKeyAuth && cfg.Security.APIKeyDBURL != "" {
			// Create HTTP client for API key validation
			apiKeyHTTPClient := &http.Client{Timeout: 10 * time.Second}
			// For local Docker development, skip TLS verification when connecting to auth-service
			if strings.Contains(cfg.Security.APIKeyDBURL, "auth.codevertex.local") ||
				strings.Contains(cfg.Security.APIKeyDBURL, "host.docker.internal") {
				tr := &http.Transport{
					TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
				}
				apiKeyHTTPClient = &http.Client{
					Timeout:   10 * time.Second,
					Transport: tr,
				}
			}
			apiKeyValidator := authclient.NewAPIKeyValidator(cfg.Security.APIKeyDBURL, apiKeyHTTPClient)
			authMiddleware = authclient.NewAuthMiddlewareWithAPIKey(validator, apiKeyValidator)
		} else {
			authMiddleware = authclient.NewAuthMiddleware(validator)
		}
	}

	// Ensure JetStream stream for notifications events
	if natsConn != nil {
		if err := events.EnsureStream(ctx, natsConn, cfg.Events); err != nil {
			log.Warn("failed to ensure notifications JetStream stream (non-fatal)", zap.Error(err))
		} else {
			log.Info("notifications JetStream stream ensured", zap.String("stream", cfg.Events.StreamName))
		}
	}

	// Initialize outbox publisher
	var outboxPublisher *eventslib.Publisher
	if natsConn != nil && dbPool != nil {
		js, err := natsConn.JetStream()
		if err != nil {
			log.Warn("failed to get jetstream context, outbox publisher disabled", zap.Error(err))
		} else {
			// Get underlying sql.DB for outbox repository
			sqlDB, err := sql.Open("pgx", cfg.Postgres.URL)
			if err == nil {
				sqlDB.SetMaxOpenConns(2)
				sqlDB.SetMaxIdleConns(1)
				sqlDB.SetConnMaxLifetime(5 * time.Minute)
				sqlDB.SetConnMaxIdleTime(1 * time.Minute)
				outboxRepo := eventslib.NewSQLOutboxRepository(sqlDB)
				pubCfg := eventslib.DefaultPublisherConfig(js, outboxRepo, log)
				outboxPublisher = eventslib.NewPublisher(pubCfg)
				log.Info("outbox publisher initialized")
				// tenant.purge (dormancy, a deleted tenant, a declined registration): delete every row this
				// service holds for the tenant, by the shared schema-driven purger.
				purger := &eventslib.TenantPurger{DB: sqlDB, Log: log.Named("tenant-purge"), Service: "notifications"}
				if err := purger.Subscribe(js); err != nil {
					log.Warn("tenant purge consumer not started", zap.Error(err))
				}
				// auth.tenant.merge.requested: move a merged business's records to the business it
				// joined, as the outlet it became, and answer auth through the outbox.
				tenantmerge.NewConsumer(log, tenantmerge.New(sqlDB, outboxRepo, func(ctx context.Context, id uuid.UUID) error {
					_, err := tenantSyncer.SyncTenantByID(ctx, id)
					return err
				}, log)).Subscribe(ctx, js)
			} else {
				log.Warn("failed to create sql.DB for outbox, publisher disabled", zap.Error(err))
			}
		}
	}

	rbacHandler := handlers.NewRBACHandler(log.Named("rbac.handler"), rbacService, rbacRepo, identityService)
	authMeHandler := handlers.NewAuthMeHandler(rbacService, log.Named("auth.me"), platformIDStr)

	// Initialize Redis-backed rate limiter for email sending by subscription plan
	var rateLimiter *ratelimit.Quota
	if redisClient != nil {
		rateLimiter = ratelimit.NewQuota(redisClient)
		log.Info("email rate limiter initialized (subscription plan limits via JWT claims)")
	}

	// Initialize service config handler for platform admin + tenant settings
	serviceConfigHandler := handlers.NewServiceConfigHandler(entClient, log)

	// Per-tenant notification-type toggles (feed the worker's dispatch gate; the gate
	// instance here is only used to invalidate the Redis cache on settings writes).
	prefGate := preferences.NewGate(entClient, redisClient, log)
	notificationPrefsHandler := handlers.NewPreferencesHandler(log, entClient, prefGate, templateLoader)

	developerKeyAuth := devauth.NewDeveloperKeyAuth(cfg.Services.AuthAPI, log)
	notificationHandler.SetSandboxStore(sandboxmod.New(redisClient))

	swaggerHandler, err := handlers.NewSwaggerHandler(authclient.NewAPIKeyValidator(cfg.Services.AuthAPI, nil))
	if err != nil {
		return nil, fmt.Errorf("build swagger handler: %w", err)
	}
	// MarketFlow's endpoint discovery reads the full spec with the shared service key.
	swaggerHandler.WithInternalKey(cfg.Security.APIKey)

	whatsappInboxHub := whatsappinbox.NewHub(log)
	if natsConn != nil {
		whatsappInboxHub.SetRelay(eventslib.NewBroadcaster(log, natsConn, "notifications"))
	}
	// Staff replies spend "Replies to customers" WhatsApp credits (owner, 12 November 2026).
	whatsappInboxService := whatsappinbox.NewService(entClient, providerManager, whatsappInboxHub, natsConn, cfg.Events, log).WithCharger(creditsClient)
	// A staff reply from the shared number makes its business the one the answer goes back to.
	if redisClient != nil {
		poolRouter := wapool.NewRouter(redisClient)
		whatsappInboxService.WithSentHook(func(ctx context.Context, tenantID, phone, messageID string) {
			if _, ok := providerManager.SharedPool(ctx, tenantID); ok {
				poolRouter.Remember(ctx, phone, tenantID, messageID)
			}
		})
	}
	// Convert to ticket: ticketing-api owns tickets; the action shows only to tenants whose plan
	// includes ticketing (subscriptions-api entitlement, cached, fail-open like every service).
	if cfg.Services.TicketingAPI != "" {
		whatsappInboxService.WithTickets(ticketing.New(serviceclient.New(serviceclient.DefaultConfig(cfg.Services.TicketingAPI, "ticketing-api", log.Named("ticketing.client"))), cfg.Security.APIKey))
	}
	entitlements := authclient.NewEntitlementClient(cfg.Services.SubscriptionsAPI, cfg.Security.APIKey)
	whatsappInboxHandler := handlers.NewWhatsAppInboxHandler(whatsappInboxService, whatsappInboxHub, cfg.HTTP.AllowedOrigins, log).
		WithTicketing(func(ctx context.Context, tenantID string) bool {
			return cfg.Services.TicketingAPI != "" && entitlements.UsesService(ctx, tenantID, "ticketing")
		}, cfg.Services.TicketingConsoleURL)
	// Meta's live template categories and recent send outcomes, shared with the worker (Redis).
	var templateRedis redis.UniversalClient
	if redisClient != nil {
		templateRedis = redisClient
	}
	whatsappInboxHandler.Backup = handlers.NewWhatsAppInboxBackupHandler(&whatsappinbox.DriveBackup{
		Client: entClient, Keys: keyProvider, Redis: templateRedis, Log: log,
		Drive: &gdrive.Client{ClientID: cfg.Services.GoogleDriveClientID, ClientSecret: cfg.Services.GoogleDriveClientSecret, RedirectURL: cfg.Services.GoogleDriveRedirectURL},
	}, log)
	templateCats := templatecat.NewStore(templateRedis)
	// The Test button waits a few seconds for Meta's verdict on its message.
	handlers.SetWhatsAppTestOutcomes(templateCats)
	webhookHandler := handlers.NewWebhookHandler(entClient, log, cfg.HTTP.PublicBaseURL, whatsappInboxService).WithOptOut(suppressionSvc).WithCredits(creditsClient).
		WithMetaAppSecret(func(ctx context.Context) string {
			s, err := providerManager.LoadPlatformMetaCredentials(ctx)
			if err != nil {
				return ""
			}
			return s["app_secret"]
		}, handlers.WhatsAppSignatureRequired())
	// Nurture engagement (delivered, read, bounced, replied) goes back to MarketFlow; the
	// correlations the worker keeps at send time live in Redis.
	var engagementTracker *engagement.Tracker
	if redisClient != nil {
		webhookHandler.WithWhatsAppFallback(redisClient, natsConn, cfg.Events)
		webhookHandler.WithSharedPool(wapool.NewRouter(redisClient))
		engagementTracker = engagement.New(redisClient, natsConn, log)
	}
	webhookHandler.WithEngagement(engagementTracker)
	// Messages to the platform WhatsApp number go to MarketFlow's assistant (Sprint 17).
	webhookHandler.WithAssistantInbound(natsConn).WithOpenChats(openChats(providerManager, creditsClient, log))
	if natsConn != nil && redisClient != nil {
		startSharedPoolAsker(ctx, natsConn, entClient, providerManager, whatsappInboxService, creditsClient, webhookHandler.PublishOpenChat, signer, tenantSyncer,
			wapool.NewRouter(redisClient), cfg.Services.MarketflowServiceURL, cfg.Security.APIKey, log)
		startWaitingChatAnswers(ctx, natsConn, whatsappInboxService, providerManager.AssistantNumber, canReply(creditsClient, log), webhookHandler.PublishOpenChat, log)
	}
	// Per-tenant template sync: the templates each tenant uses, to its own WABA (see package
	// tenanttemplates for the service-to-prefix map and WHATSAPP_TENANT_TEMPLATE_MAP_FILE).
	tenantTemplateSelection, selErr := tenanttemplates.LoadSelection()
	if selErr != nil {
		log.Error("tenant whatsapp template map unreadable, using the built-in map", zap.Error(selErr))
		tenantTemplateSelection = tenanttemplates.DefaultSelection()
	}
	tenantTemplates := tenanttemplates.New(providerManager.LoadTenantWhatsAppTemplateCredentials, tenantTemplateSelection, log,
		tenanttemplates.ClaimsServices, tenanttemplates.DeliveryLogServices(entClient, tenanttemplates.DeliveryLogWindow),
		tenanttemplates.TenantSlugServices(entClient))
	// Business profile of a tenant's own number (name status, photo, about), filled from the
	// tenant's auth-api branding on connect and editable under Settings > Providers > WhatsApp.
	whatsappProfileService := waprofile.New(
		func(ctx context.Context, tenantID string) (waprofile.Credentials, error) {
			id, token, ver, err := providerManager.LoadTenantWhatsAppProfileCredentials(ctx, tenantID)
			return waprofile.Credentials{PhoneNumberID: id, AccessToken: token, APIVersion: ver}, err
		},
		func(ctx context.Context) (string, error) {
			s, err := providerManager.LoadPlatformMetaCredentials(ctx)
			if id := strings.TrimSpace(s["app_id"]); id != "" {
				return id, nil
			}
			if id := strings.TrimSpace(os.Getenv("WHATSAPP_APP_ID")); id != "" {
				return id, nil
			}
			if err == nil {
				err = errors.New("no WhatsApp app_id configured")
			}
			return "", err
		},
		waprofile.AuthAPIBranding(entClient, templateCache, cfg.Services.AuthAPI, outletBrand),
		log)
	whatsappProfileHandler := handlers.NewWhatsAppProfileHandler(whatsappProfileService, log)
	whatsappEmbeddedSignupHandler := handlers.NewWhatsAppEmbeddedSignupHandler(entClient, log, providerManager).
		WithTemplateAutoSync(tenantTemplates.AutoSync).
		WithProfileAutoSync(whatsappProfileService.AutoSync).
		WithOutlets(handlers.OutletLookup(outletBrand)).
		WithVerifyLimitStore(redisClient)
	whatsappTemplatesHandler := handlers.NewWhatsAppTemplates(providerManager, log, tenantTemplates).WithDeliveryLog(entClient)
	mailDeliveryHandler := handlers.NewMailDeliveryHandler(
		maildelivery.NewService(maildelivery.NewEntStore(entClient), handlers.NewMailDeliverySuppressor(redisClient), log).
			WithBounceHook(func(ctx context.Context, b maildelivery.Bounce, rows []maildelivery.Marked) {
				engagementTracker.EmailBounced(ctx, b.Token)
				for _, row := range rows {
					if ref, ok := messaging.ReferenceOf(row.Metadata); ok {
						deliverystatus.Publish(natsConn, deliverystatus.Outcome{TenantID: row.TenantID, Reference: ref, Channel: "email", Template: row.Template,
							Recipients: []string{row.Recipient}, Status: deliverystatus.Bounced, RequestID: row.RequestID, Reason: b.Reason()}, log)
					}
				}
			}),
		maildelivery.NewKeys(platformkey.NewStore(entClient)),
		maildelivery.ProvisionerApplier(cfg.Services.EmailProvisioner, cfg.Services.MailDeliveryWebhookURL, cfg.Security.APIKey, nil),
		redisClient, cfg.Services.MailDeliveryWebhookURL, log)

	// Platform > WhatsApp costs: Meta's charges next to tenant credits (owner decision 2026-11-12).
	var fxRedis redis.UniversalClient
	if redisClient != nil {
		fxRedis = redisClient
	}
	fxRates := fxrate.New(cfg.Services.TreasuryAPI, cfg.Security.APIKey, cfg.Services.FXPlatformTenantSlug, fxRedis)
	whatsappCosts := whatsappCostsHandler(providerManager, creditsClient, entClient, redisClient, fxRates, log)

	httpRouter := router.New(log, healthHandler, notificationHandler, templateHandler, platformProviders, tenantProviders, analyticsHandler, settingsHandler, rbacHandler, authMeHandler, deviceTokenHandler, cfg.Security.APIKey, authMiddleware, authenticator, cfg.HTTP.AllowedOrigins, tenantSyncer, rateLimiter, serviceConfigHandler, encryptionKeyHandler, notificationPrefsHandler, developerKeyAuth, swaggerHandler, webhookHandler, whatsappEmbeddedSignupHandler, whatsappTemplatesHandler, whatsappProfileHandler, whatsappInboxHandler, announcementHandler, broadcastHandler, mailDeliveryHandler, whatsappCosts,
		tenantExportHandler(exportSQLDB, cfg.Security.APIKey), outletview.Middleware(entClient))

	httpServer := &http.Server{
		Addr:              fmt.Sprintf("%s:%d", cfg.HTTP.Host, cfg.HTTP.Port),
		Handler:           httpRouter,
		ReadTimeout:       cfg.HTTP.ReadTimeout,
		ReadHeaderTimeout: 5 * time.Second,
		WriteTimeout:      cfg.HTTP.WriteTimeout,
		IdleTimeout:       cfg.HTTP.IdleTimeout,
	}

	var crossServiceSubscriber *eventsmod.Subscriber
	if natsConn != nil {
		crossServiceSubscriber = eventsmod.New(natsConn, cfg.Events, log).
			WithAuthAPI(cfg.Services.AuthAPI).
			WithInternalKey(cfg.Security.APIKey).
			WithEntClient(entClient).
			WithTemplates(templateLoader).
			// Escrow shortfall alerts keep their one-per-incident state in Redis (nil: in process).
			WithCache(redisClient).
			// Receipt requests for CRM-linked customers carry only crm_contact_id.
			WithContacts(contacts.New(crm.New(cfg.Services.MarketflowServiceURL, cfg.Security.APIKey, log.Named("crm")), log.Named("contacts")))
	}
	// Meta's template webhooks and send outcomes: categories and statuses into Redis, template
	// moves and review outcomes to ops by email and Slack (never WhatsApp).
	var templateAlert templatecat.Alerter
	if crossServiceSubscriber != nil {
		templateAlert = crossServiceSubscriber
	}
	webhookHandler.WithTemplateCategories(templateCats, templateAlert)

	return &App{
		cfg:                    cfg,
		log:                    log,
		httpServer:             httpServer,
		db:                     dbPool,
		entClient:              entClient,
		cache:                  redisClient,
		events:                 natsConn,
		templates:              templateLoader,
		outboxPublisher:        outboxPublisher,
		crossServiceSubscriber: crossServiceSubscriber,
		whatsappInboxHub:       whatsappInboxHub,
		templateCats:           templateCats,
		templateAccounts:       whatsappTemplateAccounts(providerManager),
		templateAlert:          templateAlert,
		roleSync:               newRoleSync(cfg.Services.AuthAPI, cfg.Security.APIKey, log),
	}, nil
}

func (a *App) Run(ctx context.Context) error {
	// Push the notification roles to auth-api (bounded retries with backoff; never blocks).
	a.roleSync.Start(ctx)

	if a.whatsappInboxHub != nil {
		a.log.Info("whatsapp inbox hub ready (cross-replica relay via shared-events Broadcaster)")
	}

	// Start outbox publisher worker
	if a.outboxPublisher != nil {
		go func() {
			if err := a.outboxPublisher.Start(ctx); err != nil {
				a.log.Error("outbox publisher failed", zap.Error(err))
			}
		}()
		a.log.Info("outbox publisher started")
	}

	// Start cross-service event subscriber (inventory/KDS/payroll notifications)
	if a.crossServiceSubscriber != nil {
		go func() {
			if err := a.crossServiceSubscriber.Start(ctx); err != nil {
				a.log.Error("cross-service event subscriber stopped", zap.Error(err))
			}
		}()
		a.log.Info("cross-service NATS event subscriber started")
	}

	// Re-read Meta's template categories every few hours, alerting on moves the webhook missed.
	a.templateCats.RunSweeps(ctx, a.templateAccounts, templatecat.GraphFetcher, a.templateAlert, a.log.Named("whatsapp-template-sweep"))

	errCh := make(chan error, 1)
	if a.cfg.HTTP.TLSCertFile != "" && a.cfg.HTTP.TLSKeyFile != "" {
		a.log.Info("notifications service starting with HTTPS",
			zap.String("addr", a.httpServer.Addr),
			zap.String("cert", a.cfg.HTTP.TLSCertFile),
			zap.String("key", a.cfg.HTTP.TLSKeyFile),
		)
		go func() {
			errCh <- a.httpServer.ListenAndServeTLS(a.cfg.HTTP.TLSCertFile, a.cfg.HTTP.TLSKeyFile)
		}()
	} else {
		a.log.Info("notifications service starting with HTTP", zap.String("addr", a.httpServer.Addr))
		go func() {
			errCh <- a.httpServer.ListenAndServe()
		}()
	}

	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		if err := a.httpServer.Shutdown(shutdownCtx); err != nil {
			return fmt.Errorf("http shutdown: %w", err)
		}

		return nil
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return fmt.Errorf("http server error: %w", err)
	}
}

func (a *App) Close() {
	if a.events != nil {
		if err := a.events.Drain(); err != nil {
			a.log.Warn("nats drain failed", zap.Error(err))
		}
		a.events.Close()
	}

	if a.cache != nil {
		if err := a.cache.Close(); err != nil {
			a.log.Warn("redis close failed", zap.Error(err))
		}
	}

	if a.entClient != nil {
		if err := a.entClient.Close(); err != nil {
			a.log.Warn("ent client close failed", zap.Error(err))
		}
	}

	if a.db != nil {
		a.db.Close()
	}

	_ = a.log.Sync()
}
