package config

import (
	"context"
	"maps"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bengobox/notifications-api/internal/config"
	"github.com/bengobox/notifications-api/internal/database"
	"github.com/bengobox/notifications-api/internal/encryption"
	"github.com/bengobox/notifications-api/internal/ent"
	"github.com/bengobox/notifications-api/internal/ent/providersetting"
)

type Settings map[string]string

// LoadTenantProviderSettings loads provider settings for a tenant/channel/provider using Ent.
// Resolution hierarchy:
// 1. Platform-managed settings (is_platform_managed=true, tenant_id='platform')
// 2. Tenant-specific settings (tenant_id=tenantID)
// 3. Platform fallback settings (is_platform_managed=false, tenant_id='platform')
// If decryptionKey is non-nil (32 bytes), values stored with is_encrypted=true are decrypted.
func LoadTenantProviderSettings(ctx context.Context, dbCfg config.PostgresConfig, tenantID, environment, channel, provider string, decryptionKey []byte) (Settings, error) {
	return LoadScopedProviderSettings(ctx, dbCfg, Scope{TenantID: tenantID}, environment, channel, provider, decryptionKey, true)
}

// Scope names whose settings a send uses: a tenant and, optionally, one of its outlets.
// OwnSender means the outlet sends as itself (its brand's sender is "own"), so the tenant's own
// rows are skipped and only the outlet's and the platform's count. Without an outlet OwnSender
// has no effect.
type Scope struct {
	TenantID  string
	OutletID  string
	OwnSender bool
}

func (s Scope) skipsTenant() bool { return s.OutletID != "" && s.OwnSender }

// LoadScopedProviderSettings merges, key by key: platform fallback < the tenant's own rows
// (skipped when the scope's outlet sends as itself) < the outlet's rows < platform managed.
// includePlatformTiers false leaves out both platform tiers, as LoadTenantOnlyProviderSettings
// does. Another outlet's rows never count.
func LoadScopedProviderSettings(ctx context.Context, dbCfg config.PostgresConfig, scope Scope, environment, channel, provider string, decryptionKey []byte, includePlatformTiers bool) (Settings, error) {
	return loadProviderSettings(ctx, dbCfg, scope, environment, channel, provider, decryptionKey, includePlatformTiers)
}

// LoadTenantOnlyProviderSettings is LoadTenantProviderSettings with the platform-fallback and
// platform-managed tiers excluded — only rows saved directly under tenantID are considered. Unlike
// email (shared SMTP) and SMS (shared shortcode), a WhatsApp number is inherently tenant-specific:
// there is no sensible "shared platform WhatsApp number" a tenant without their own configured
// number should silently start sending through. Used by GetWhatsAppProvider so an unconfigured
// tenant gets a clear "not configured" error instead of unknowingly sending through whichever
// number the platform tier happens to hold (e.g. the platform's own operational WhatsApp account).
func LoadTenantOnlyProviderSettings(ctx context.Context, dbCfg config.PostgresConfig, tenantID, environment, channel, provider string, decryptionKey []byte) (Settings, error) {
	return LoadScopedProviderSettings(ctx, dbCfg, Scope{TenantID: tenantID}, environment, channel, provider, decryptionKey, false)
}

// settingsTTL is how long a resolved provider lookup is reused on this pod. A credential change
// takes effect within this window everywhere, which keeps bulk sends from querying the same rows
// for every message.
const settingsTTL = 30 * time.Second

var (
	clientsMu sync.Mutex
	clients   = map[string]*ent.Client{} // one pooled client per DSN for the process lifetime

	cacheMu sync.Mutex
	cache   = map[string]cachedSettings{}
)

type cachedSettings struct {
	settings Settings
	expires  time.Time
}

// sharedClient opens the ent client for dsn once and reuses it. Opening (and closing) a client
// per call, three times per send, was the main cost of a send under load.
func sharedClient(ctx context.Context, dsn string) (*ent.Client, error) {
	clientsMu.Lock()
	defer clientsMu.Unlock()
	if c, ok := clients[dsn]; ok {
		return c, nil
	}
	c, err := database.NewClient(ctx, config.PostgresConfig{URL: dsn})
	if err != nil {
		return nil, err
	}
	clients[dsn] = c
	return c, nil
}

// InvalidateCache drops every cached lookup on this pod (call after saving provider settings).
func InvalidateCache() {
	cacheMu.Lock()
	cache = map[string]cachedSettings{}
	cacheMu.Unlock()
}

// ListScopesWithSetting returns the tenants and outlets (never the literal "platform" tiers)
// holding an active, non-empty key of their own for channel/provider, e.g. everyone with a
// whatsapp/meta_cloud waba_id. Used by platform reports that walk every connected account.
func ListScopesWithSetting(ctx context.Context, dbCfg config.PostgresConfig, environment, channel, provider, key string) ([]Scope, error) {
	dsn := dbCfg.URL
	if env := os.Getenv("POSTGRES_URL"); env != "" {
		dsn = env
	} else if env := os.Getenv("NOTIFICATIONS_POSTGRES_URL"); env != "" {
		dsn = env
	}
	if dsn == "" {
		return nil, nil
	}
	client, err := sharedClient(ctx, dsn)
	if err != nil {
		return nil, err
	}
	var rows []struct {
		TenantID string `json:"tenant_id"`
		OutletID string `json:"outlet_id"`
	}
	err = client.ProviderSetting.Query().
		Where(
			providersetting.TenantIDNEQ("platform"),
			providersetting.Or(
				providersetting.EnvironmentEQ(environment),
				providersetting.EnvironmentEQ("production"),
			),
			providersetting.ChannelEQ(channel),
			providersetting.ProviderEQ(provider),
			providersetting.KeyEQ(key),
			providersetting.ValueNEQ(""),
			providersetting.IsActive(true),
		).
		Order(providersetting.ByTenantID(), providersetting.ByOutletID()).
		Unique(true).
		Select(providersetting.FieldTenantID, providersetting.FieldOutletID).
		Scan(ctx, &rows)
	if err != nil {
		return nil, err
	}
	out := make([]Scope, 0, len(rows))
	for _, r := range rows {
		out = append(out, Scope{TenantID: r.TenantID, OutletID: r.OutletID, OwnSender: r.OutletID != ""})
	}
	return out, nil
}

func loadProviderSettings(ctx context.Context, dbCfg config.PostgresConfig, scope Scope, environment, channel, provider string, decryptionKey []byte, includePlatformTiers bool) (Settings, error) {
	dsn := dbCfg.URL
	if env := os.Getenv("POSTGRES_URL"); env != "" {
		dsn = env
	} else if env := os.Getenv("NOTIFICATIONS_POSTGRES_URL"); env != "" {
		dsn = env
	}
	if dsn == "" {
		return Settings{}, nil
	}

	key := strings.Join([]string{scope.TenantID, scope.OutletID, strconv.FormatBool(scope.skipsTenant()), environment, channel, provider, strconv.FormatBool(includePlatformTiers)}, "|")
	cacheMu.Lock()
	if hit, ok := cache[key]; ok && time.Now().Before(hit.expires) {
		cacheMu.Unlock()
		return maps.Clone(hit.settings), nil
	}
	cacheMu.Unlock()

	client, err := sharedClient(ctx, dsn)
	if err != nil {
		return Settings{}, err
	}
	out, err := querySettings(ctx, client, scope, environment, channel, provider, decryptionKey, includePlatformTiers)
	if err != nil {
		return Settings{}, err
	}
	cacheMu.Lock()
	cache[key] = cachedSettings{settings: maps.Clone(out), expires: time.Now().Add(settingsTTL)}
	cacheMu.Unlock()
	return out, nil
}

func querySettings(ctx context.Context, client *ent.Client, scope Scope, environment, channel, provider string, decryptionKey []byte, includePlatformTiers bool) (Settings, error) {

	// Query tenant settings, plus platform settings too unless the caller explicitly wants only
	// what's saved directly under the tenant (see LoadTenantOnlyProviderSettings). Rows of an
	// outlet other than the scope's are never read.
	tenantIDs := []string{scope.TenantID}
	if includePlatformTiers {
		tenantIDs = append(tenantIDs, "platform")
	}
	outletIDs := []string{""}
	if scope.OutletID != "" {
		outletIDs = append(outletIDs, scope.OutletID)
	}
	rows, err := client.ProviderSetting.
		Query().
		Where(
			providersetting.TenantIDIn(tenantIDs...),
			providersetting.OutletIDIn(outletIDs...),
			providersetting.Or(
				providersetting.EnvironmentEQ(environment),
				providersetting.EnvironmentEQ("production"),
			),
			providersetting.ChannelEQ(channel),
			providersetting.ProviderEQ(provider),
			providersetting.IsActive(true),
		).
		All(ctx)
	if err != nil {
		return Settings{}, err
	}

	platformManaged := Settings{}
	tenantSpecific := Settings{}
	outletSpecific := Settings{}
	platformFallback := Settings{}

	for _, r := range rows {
		val := r.Value
		if r.IsEncrypted && len(decryptionKey) == 32 {
			if dec, err := encryption.Decrypt(val, decryptionKey); err == nil {
				val = dec
			}
		}

		switch {
		case r.TenantID == "platform" && r.IsPlatformManaged:
			platformManaged[r.Key] = val
		case r.TenantID == "platform":
			platformFallback[r.Key] = val
		case r.OutletID != "":
			outletSpecific[r.Key] = val
		case !scope.skipsTenant():
			tenantSpecific[r.Key] = val
		}
	}

	// Merge with hierarchy: platformFallback < tenantSpecific < outletSpecific < platformManaged
	out := platformFallback
	for _, tier := range []Settings{tenantSpecific, outletSpecific, platformManaged} {
		maps.Copy(out, tier)
	}
	return out, nil
}
