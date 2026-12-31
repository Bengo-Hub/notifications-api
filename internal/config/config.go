package config

import (
	"fmt"
	"time"

	"github.com/joho/godotenv"
	"github.com/kelseyhightower/envconfig"
)

// Empty namespace so envconfig reads unprefixed keys (POSTGRES_URL, REDIS_ADDR, etc.).
const namespace = ""

// Config captures environment configuration for the Notifications-API service.
// Note: Empty envconfig tags on nested structs prevent field names from being added to the key prefix.
// Without empty tags, envconfig adds field names to prefix, e.g., Postgres.URL becomes POSTGRES_POSTGRES_URL.
// With empty tags, it becomes POSTGRES_URL as expected.
type Config struct {
	App       AppConfig      `envconfig:""`
	HTTP      HTTPConfig     `envconfig:""`
	Postgres  PostgresConfig `envconfig:""`
	Redis     RedisConfig    `envconfig:""`
	Events    EventsConfig   `envconfig:""`
	Providers ProviderConfig `envconfig:""`
	Templates TemplateConfig `envconfig:""`
	Security  SecurityConfig `envconfig:""`
	Services  ServicesConfig `envconfig:""`
}

type ServicesConfig struct {
	AuthAPI          string `envconfig:"SERVICES_AUTH_API_URL" default:"https://sso.codevertexafrica.com"`
	SubscriptionsAPI string `envconfig:"SUBSCRIPTION_BASE_URL" default:"https://pricingapi.codevertexafrica.com"`
	SubscriptionsURL string `envconfig:"SERVICES_SUBSCRIPTIONS_UPGRADE_URL" default:"https://pricingapi.codevertexafrica.com/upgrade"`
	// OutletBrandTTL is how long an outlet's brand and sender mode (auth's public outlet list) is
	// reused before auth is asked again.
	OutletBrandTTL time.Duration `envconfig:"OUTLET_BRAND_TTL" default:"10m"`
	// MarketflowAPI is where a tenant's customer list lives (broadcast audiences, AI drafts).
	// In-cluster by default, like every other caller of marketflow-api.
	MarketflowAPI string `envconfig:"MARKETFLOW_API_URL" default:"http://marketflow-api.marketflow.svc.cluster.local:4000"`
	// MarketflowServiceURL is the CRM base URL for the shared crm client: customer name, email
	// and phone are looked up there at send time. Same env name as the other services. In-cluster.
	MarketflowServiceURL string `envconfig:"MARKETFLOW_SERVICE_URL" default:"http://marketflow-api.marketflow.svc.cluster.local:4000"`
	// MarketflowAI writes broadcast copy ("Generate with AI" and "Optimise with AI" in the
	// composer) through its service-key field writer. In-cluster.
	MarketflowAI string `envconfig:"MARKETFLOW_AI_URL" default:"http://marketflow-ai.marketflow.svc.cluster.local:4001"`
	// TicketingWhatsAppReplies sends agent replies on WhatsApp tickets to the customer on WhatsApp
	// too: the reply as text inside the 24-hour window, the ticketing_ticket_reply_v1_btn notice
	// after it. Off by owner decision of 2026-11-17: ticket replies go by email only for now.
	TicketingWhatsAppReplies bool `envconfig:"TICKETING_WHATSAPP_REPLIES" default:"false"`
	// Google OAuth client of the WhatsApp inbox backup. Empty switches the backup off. The redirect
	// is the notifications-ui page Google returns to; it must be registered on the client.
	GoogleDriveClientID     string `envconfig:"GOOGLE_DRIVE_CLIENT_ID"`
	GoogleDriveClientSecret string `envconfig:"GOOGLE_DRIVE_CLIENT_SECRET"`
	GoogleDriveRedirectURL  string `envconfig:"GOOGLE_DRIVE_REDIRECT_URL" default:"https://notifications.codevertexafrica.com/whatsapp/backup"`
	// TicketingAPI is where the WhatsApp inbox's Convert to ticket opens tickets (S2S internal
	// create). In-cluster; same env name and default as projects-api.
	TicketingAPI string `envconfig:"TICKETING_SERVICE_URL" default:"http://ticketing-api.ticketing.svc.cluster.local:4009"`
	// TicketingConsoleURL is the ticketing console a converted ticket links to
	// (<console>/<tenant slug>/tickets/<id>).
	TicketingConsoleURL string `envconfig:"TICKETING_CONSOLE_URL" default:"https://ticketing.codevertexafrica.com"`
	// EmailProvisioner is the only service holding the mail server's admin login; the delivery
	// webhook key is pushed to Stalwart through it. In-cluster.
	EmailProvisioner string `envconfig:"EMAIL_PROVISIONER_URL" default:"http://email-provisioner.email.svc.cluster.local:8080"`
	// MailDeliveryWebhookURL is where the mail server posts delivery events (in-cluster address of this API).
	MailDeliveryWebhookURL string `envconfig:"MAIL_DELIVERY_WEBHOOK_URL" default:"http://notifications-api.notifications.svc.cluster.local:4000/api/v1/webhooks/stalwart/delivery"`
	// MaskaniAPI owns estate owners and residents (maskani_residents broadcast audiences). In-cluster.
	MaskaniAPI string `envconfig:"MASKANI_API_URL" default:"http://maskani-api.maskani.svc.cluster.local:4000"`
	// BroadcastExcludedTenants are tenants platform broadcasts never go to, matched against each
	// tenant's slug and name (case-insensitive, part of the word is enough): partner and internal
	// tenants that are not platform customers.
	BroadcastExcludedTenants []string `envconfig:"BROADCAST_EXCLUDED_TENANTS" default:"masterspace,kura,mccl,migori"`
	// TreasuryAPI is the platform's one source of exchange rates (S2S convert endpoint), used to
	// show Meta's WhatsApp charges in KES on the platform cost report. Same env name and default
	// as marketflow-ai.
	TreasuryAPI string `envconfig:"TREASURY_API_URL" default:"https://booksapi.codevertexafrica.com"`
	// FXPlatformTenantSlug is the tenant whose platform-level rates treasury converts with.
	FXPlatformTenantSlug string `envconfig:"FX_PLATFORM_TENANT_SLUG" default:"codevertex"`
	// ERPAPI is the platform's public holiday calendar (erp-api, S2S). Occasions with dates the
	// Kenya Gazette declares each year (Idd-ul-Fitr, Idd-ul-Azha) take a year's missing date from
	// it, so the platform owner enters a gazetted day once, in the ERP. Empty switches it off.
	ERPAPI string `envconfig:"ERP_SERVICE_URL" default:"http://erp-api.erp.svc.cluster.local:80"`
	// ERPPlatformTenantID is erp-api's system tenant, which owns the platform calendar.
	ERPPlatformTenantID string `envconfig:"ERP_PLATFORM_TENANT_ID" default:"00000000-0000-0000-0000-0000000005ff"`
}

type AppConfig struct {
	Name    string `envconfig:"APP_NAME" default:"notifications-api"`
	Env     string `envconfig:"APP_ENV" default:"development"`
	Version string `envconfig:"APP_VERSION" default:"0.1.0"`
}

type HTTPConfig struct {
	Host           string        `envconfig:"HTTP_HOST" default:"0.0.0.0"`
	Port           int           `envconfig:"HTTP_PORT" default:"4004"`
	ReadTimeout    time.Duration `envconfig:"HTTP_READ_TIMEOUT" default:"15s"`
	WriteTimeout   time.Duration `envconfig:"HTTP_WRITE_TIMEOUT" default:"90s"` // longer than the ingress 60s, or a slow success answers 502
	IdleTimeout    time.Duration `envconfig:"HTTP_IDLE_TIMEOUT" default:"60s"`
	TLSCertFile    string        `envconfig:"HTTP_TLS_CERT_FILE"`
	TLSKeyFile     string        `envconfig:"HTTP_TLS_KEY_FILE"`
	AllowedOrigins []string      `envconfig:"HTTP_ALLOWED_ORIGINS" default:"https://notifications.codevertexafrica.com,https://ordering.codevertexafrica.com,https://riderapp.codevertexafrica.com,https://accounts.codevertexafrica.com,https://theurbanloftcafe.com,http://localhost:3000,http://localhost:3001,http://127.0.0.1:3000"`
	// PublicBaseURL is this service's own externally-reachable base URL — used to compose
	// provider-facing callback URLs (WhatsApp/Meta webhook, Africa's Talking DLR) shown to
	// admins in Settings so they never have to be hand-typed/guessed.
	PublicBaseURL string `envconfig:"PUBLIC_BASE_URL" default:"https://notificationsapi.codevertexafrica.com"`
}

type PostgresConfig struct {
	URL             string        `envconfig:"POSTGRES_URL" required:"true"`
	MigrateURL      string        `envconfig:"POSTGRES_MIGRATE_URL"` // direct PG for migrate/seed; bypasses PgBouncer transaction mode
	MaxOpenConns    int           `envconfig:"POSTGRES_MAX_OPEN_CONNS" default:"4"`
	MaxIdleConns    int           `envconfig:"POSTGRES_MAX_IDLE_CONNS" default:"2"`
	ConnMaxLifetime time.Duration `envconfig:"POSTGRES_CONN_MAX_LIFETIME" default:"5m"`
}

type RedisConfig struct {
	Addr        string        `envconfig:"REDIS_ADDR" default:"localhost:6381"`
	Password    string        `envconfig:"REDIS_PASSWORD"`
	DB          int           `envconfig:"REDIS_DB" default:"0"`
	DialTimeout time.Duration `envconfig:"REDIS_DIAL_TIMEOUT" default:"5s"`
}

type EventsConfig struct {
	Bus        string        `envconfig:"EVENTS_BUS" default:"nats"`
	NATSURL    string        `envconfig:"EVENTS_NATS_URL" default:"nats://localhost:4222"`
	StreamName string        `envconfig:"EVENTS_NATS_STREAM" default:"notifications"`
	Subject    string        `envconfig:"EVENTS_NATS_SUBJECT" default:"notifications.events"`
	AckWait    time.Duration `envconfig:"EVENTS_NATS_ACK_WAIT" default:"30s"`

	// PlatformAlertEmails receives internal platform-ops notices: the "a new tenant
	// just registered" alert, which carries the registrant's contact details so the
	// team can follow up, and the "PayHero service wallet needs a top up" alert.
	// Comma-separated for multiple recipients. Set to an empty value to switch the
	// alerts off entirely.
	PlatformAlertEmails string `envconfig:"PLATFORM_ALERT_EMAILS" default:"codevertexitsolutions@gmail.com"`

	// AdminConsoleURL builds the "open in admin console" deep link in that alert.
	AdminConsoleURL string `envconfig:"ADMIN_CONSOLE_URL" default:"https://accounts.codevertexafrica.com"`
}

type ProviderConfig struct {
	BrevoAPIKey            string `envconfig:"PROVIDERS_BREVO_API_KEY"`
	MailgunDomain          string `envconfig:"PROVIDERS_MAILGUN_DOMAIN"`
	MailgunAPIKey          string `envconfig:"PROVIDERS_MAILGUN_API_KEY"`
	AfricasTalkingKey      string `envconfig:"PROVIDERS_AFRICAS_TALKING_KEY"`
	AfricasTalkingUsername string `envconfig:"PROVIDERS_AFRICAS_TALKING_USERNAME"`
	SMTPHost               string `envconfig:"PROVIDERS_SMTP_HOST"`
	SMTPPort               int    `envconfig:"PROVIDERS_SMTP_PORT" default:"587"`
	SMTPUsername           string `envconfig:"PROVIDERS_SMTP_USERNAME"`
	SMTPPassword           string `envconfig:"PROVIDERS_SMTP_PASSWORD"`
	SMTPFrom               string `envconfig:"PROVIDERS_SMTP_FROM" default:"no-reply@codevertexafrica.com"`
	SMTPStartTLS           bool   `envconfig:"PROVIDERS_SMTP_STARTTLS" default:"false"`
	FCMServiceAccount      string `envconfig:"PROVIDERS_FCM_SERVICE_ACCOUNT"`
	// Platform Firebase project fallback (used when no platform/tenant push provider settings
	// are saved). The web values are public browser config served by GET /push/web-config.
	FCMProjectID            string `envconfig:"PROVIDERS_FCM_PROJECT_ID"`
	FCMWebAPIKey            string `envconfig:"PROVIDERS_FCM_WEB_API_KEY"`
	FCMWebAuthDomain        string `envconfig:"PROVIDERS_FCM_WEB_AUTH_DOMAIN"`
	FCMWebStorageBucket     string `envconfig:"PROVIDERS_FCM_WEB_STORAGE_BUCKET"`
	FCMWebMessagingSenderID string `envconfig:"PROVIDERS_FCM_WEB_MESSAGING_SENDER_ID"`
	FCMWebAppID             string `envconfig:"PROVIDERS_FCM_WEB_APP_ID"`
	FCMWebVAPIDKey          string `envconfig:"PROVIDERS_FCM_WEB_VAPID_KEY"`
	APNSCert                string `envconfig:"PROVIDERS_APNS_CERT"`
	APNSKey                 string `envconfig:"PROVIDERS_APNS_KEY"`
	// Platform mail (approval codes, billing, alerts) goes out as Codevertex unless a tenant has its
	// own sender. It was "Urban Cafe <hello@bengobox.com>" until 13 November 2026.
	DefaultEmailSender string `envconfig:"PROVIDERS_DEFAULT_EMAIL_SENDER" default:"Codevertex <no-reply@codevertexafrica.com>"`
	DefaultSMSSender   string `envconfig:"PROVIDERS_DEFAULT_SMS_SENDER" default:"codevertex"`
	// WhatsAppSharedNumberTenants are the tenant IDs allowed to send their own (tenant-scoped)
	// WhatsApp from the platform's number. Every other tenant needs its own registered number
	// (owner, 9 November 2026). Default: the codevertex-demo tenant, for sales demos.
	WhatsAppSharedNumberTenants []string `envconfig:"PROVIDERS_WHATSAPP_SHARED_NUMBER_TENANTS" default:"982ffb25-0e07-4bbb-8e04-c4c2af2550b6"`
	DefaultPushTopic            string   `envconfig:"PROVIDERS_DEFAULT_PUSH_TOPIC" default:"general"`
	// Email send protection — avoid provider rate-limit blocks (e.g. Zoho "mail rate
	// exceeded") by pacing sends, and protect sender reputation / reduce failure logs by
	// validating recipients (syntax + MX) and suppressing hard-bounced addresses.
	EmailMaxPerHour int  `envconfig:"PROVIDERS_EMAIL_MAX_PER_HOUR" default:"200"`
	EmailBurst      int  `envconfig:"PROVIDERS_EMAIL_BURST" default:"25"`
	EmailValidateMX bool `envconfig:"PROVIDERS_EMAIL_VALIDATE_MX" default:"true"`
	// The pauses before an email the mail server turned down for now is tried again, twice in the
	// first hour and then every few hours (RFC 5321 section 4.5.4.1). An empty value means one try
	// only. Emails with a sign-in code have their own short list: a late code is worthless.
	EmailRetryWaits     []time.Duration `envconfig:"PROVIDERS_EMAIL_RETRY_WAITS" default:"10m,30m,2h,3h,3h,3h"`
	EmailCodeRetryWaits []time.Duration `envconfig:"PROVIDERS_EMAIL_CODE_RETRY_WAITS" default:"1m,3m"`
	// EmailNoticeSpread is the time over which a notice to every user (new terms, new privacy policy)
	// goes out, so sign-in codes and receipts are not held up behind it. "0s" sends all at once.
	EmailNoticeSpread time.Duration `envconfig:"PROVIDERS_EMAIL_NOTICE_SPREAD" default:"1h"`
}

type TemplateConfig struct {
	Directory string        `envconfig:"TEMPLATES_DIRECTORY" default:"./templates"`
	CacheTTL  time.Duration `envconfig:"TEMPLATES_CACHE_TTL" default:"5m"`
}

type SecurityConfig struct {
	// Shared internal service key for S2S calls (same key across all services).
	APIKey string `envconfig:"INTERNAL_SERVICE_KEY"`
	// Auth Service SSO (JWT) integration
	RequireJWT bool   `envconfig:"SECURITY_REQUIRE_JWT" default:"true"`
	JWKSURL    string `envconfig:"SECURITY_JWKS_URL" default:"https://sso.codevertexafrica.com/api/v1/.well-known/jwks.json"`
	Issuer     string `envconfig:"SECURITY_JWT_ISSUER" default:"https://sso.codevertexafrica.com"`
	Audience   string `envconfig:"SECURITY_JWT_AUDIENCE" default:"codevertex"`
	// API key validation database URL (optional, enables API key authentication)
	APIKeyDBURL string `envconfig:"SECURITY_API_KEY_DB_URL"`
	// Enable API key authentication as fallback when JWT is not provided (default: true)
	EnableAPIKeyAuth bool `envconfig:"SECURITY_ENABLE_API_KEY_AUTH" default:"true"`
	// Encryption key for provider secrets at rest (32 bytes, base64). If empty, secrets are stored plain.
	EncryptionKey string `envconfig:"SECURITY_ENCRYPTION_KEY"`
}

func Load() (*Config, error) {
	_ = godotenv.Load()

	var cfg Config
	if err := envconfig.Process(namespace, &cfg); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	return &cfg, nil
}

// LoadDatabaseOnly loads only PostgresConfig, avoiding validation failures
// from missing provider secrets or OAuth config during migration/seed.
func LoadDatabaseOnly() (*PostgresConfig, error) {
	_ = godotenv.Load()

	var cfg PostgresConfig
	if err := envconfig.Process(namespace, &cfg); err != nil {
		return nil, fmt.Errorf("config(db): %w", err)
	}
	return &cfg, nil
}
