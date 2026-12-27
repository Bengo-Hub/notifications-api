package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"go.uber.org/zap"

	cache "github.com/Bengo-Hub/cache"
	httpware "github.com/Bengo-Hub/httpware"
	"github.com/bengobox/notifications-api/internal/encryption"
	"github.com/bengobox/notifications-api/internal/ent"
	"github.com/bengobox/notifications-api/internal/ent/predicate"
	"github.com/bengobox/notifications-api/internal/ent/providersetting"
	"github.com/bengobox/notifications-api/internal/ent/tenant"
	"github.com/bengobox/notifications-api/internal/modules/credits"
	"github.com/bengobox/notifications-api/internal/platform/outletview"
	"github.com/bengobox/notifications-api/internal/providers"
	pcfg "github.com/bengobox/notifications-api/internal/providers/config"
	"github.com/bengobox/notifications-api/internal/whatsapp/templatecat"
)

// whatsappTestOutcomes holds Meta's webhook verdicts, so a WhatsApp Test can wait a few seconds for
// its own (SetWhatsAppTestOutcomes). Nil: the answer only says Meta accepted the message.
var whatsappTestOutcomes *templatecat.Store

// SetWhatsAppTestOutcomes lets the Test button report Meta's later verdict on its message.
func SetWhatsAppTestOutcomes(s *templatecat.Store) { whatsappTestOutcomes = s }

// testOutcomeWait bounds how long a WhatsApp Test waits for Meta's webhook: it usually arrives
// within a second or two of the send.
const testOutcomeWait = 6 * time.Second

// awaitWhatsAppTestOutcome adds Meta's verdict on the test message to info["delivery"] when it
// arrives within testOutcomeWait: delivered, read or failed (with Meta's code). "sent" is not a
// verdict, so it keeps waiting for one.
func awaitWhatsAppTestOutcome(ctx context.Context, providerType string, info map[string]interface{}) {
	id, _ := info["message_id"].(string)
	if providerType != "whatsapp" || id == "" || whatsappTestOutcomes == nil {
		return
	}
	deadline := time.Now().Add(testOutcomeWait)
	for {
		if st, ok := whatsappTestOutcomes.SendStatus(ctx, id); ok && st.Status != "sent" {
			info["delivery"] = st
			return
		}
		if time.Now().After(deadline) {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(400 * time.Millisecond):
		}
	}
}

// TenantProviders handles tenant-level notification provider selection.
type TenantProviders struct {
	client      *ent.Client
	logger      *zap.Logger
	PlatformID  string
	keyProvider *encryption.KeyProvider
	manager     *providers.Manager
	credits     *credits.Client
	outlets     OutletLookup
}

// WithOutlets lets the WhatsApp test go out from the picked outlet's number.
func (h *TenantProviders) WithOutlets(fn OutletLookup) *TenantProviders {
	h.outlets = fn
	return h
}

// NewTenantProviders creates a new TenantProviders handler.
// keyProvider resolves the provider-credential encryption key (DB-first, env fallback);
// when a key is available, secret values are encrypted at rest. manager is optional, used
// for the test-connection endpoint (mirrors PlatformProviders.TestProvider, tenant-scoped).
func NewTenantProviders(client *ent.Client, logger *zap.Logger, platformID string, keyProvider *encryption.KeyProvider, manager *providers.Manager, creditsClient *credits.Client) *TenantProviders {
	return &TenantProviders{client: client, logger: logger, PlatformID: platformID, keyProvider: keyProvider, manager: manager, credits: creditsClient}
}

type availableProviderResponse struct {
	ProviderType string `json:"provider_type"`
	ProviderName string `json:"provider_name"`
	Environment  string `json:"environment"`
	IsActive     bool   `json:"is_active"`
}

type selectProviderRequest struct {
	ProviderType string `json:"provider_type"` // email, sms
	ProviderName string `json:"provider_name"` // smtp, brevo, africastalking, meta_cloud, fcm
	Environment  string `json:"environment"`   // sandbox, production
}

type brandingRedirectResponse struct {
	TenantID   string `json:"tenant_id"`
	TenantSlug string `json:"tenant_slug"`
	Message    string `json:"message"`
	AuthAPIURL string `json:"auth_api_url"`
}

// ListAvailable lists platform providers available for tenant selection.
func (h *TenantProviders) ListAvailable(w http.ResponseWriter, r *http.Request) {
	settings, err := h.client.ProviderSetting.Query().
		Where(
			providersetting.Or(
				providersetting.TenantID(h.PlatformID),
				providersetting.TenantID("platform"),
			),
			providersetting.IsPlatform(true),
			providersetting.KeyEQ("_config"),
		).
		All(r.Context())
	if err != nil {
		h.logger.Error("failed to list available providers", zap.Error(err))
		jsonError(w, http.StatusInternalServerError, "failed to list providers")
		return
	}

	result := make([]availableProviderResponse, 0, len(settings))
	for _, s := range settings {
		result = append(result, availableProviderResponse{
			ProviderType: s.ProviderType,
			ProviderName: s.ProviderName,
			Environment:  s.Environment,
			IsActive:     s.IsActive,
		})
	}

	jsonResponse(w, http.StatusOK, map[string]any{"providers": result})
}

// SelectProvider sets the preferred provider of the tenant, or of the picked outlet, for a channel.
func (h *TenantProviders) SelectProvider(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tenantID := resolveActingTenantID(r)
	if tenantID == "" && httpware.IsPlatformOwner(ctx) {
		tenantID = h.PlatformID
	}

	if tenantID == "" {
		jsonError(w, http.StatusBadRequest, "tenant ID required")
		return
	}

	var req selectProviderRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	if req.ProviderType == "" || req.ProviderName == "" {
		jsonError(w, http.StatusBadRequest, "provider_type and provider_name are required")
		return
	}

	if req.Environment == "" {
		req.Environment = "production"
	}

	ctx = r.Context()

	// Verify platform provider exists
	count, _ := h.client.ProviderSetting.Query().
		Where(
			providersetting.Or(
				providersetting.TenantID(h.PlatformID),
				providersetting.TenantID("platform"),
			),
			providersetting.IsPlatform(true),
			providersetting.ProviderType(req.ProviderType),
			providersetting.ProviderName(req.ProviderName),
			providersetting.KeyEQ("_config"),
		).
		Count(ctx)
	if count == 0 {
		jsonError(w, http.StatusBadRequest, "provider not available on this platform")
		return
	}

	outletID, ok := h.changedOutlet(w, r, tenantID, req.ProviderType)
	if !ok {
		return
	}

	// Remove previous selection for this channel
	_, _ = h.client.ProviderSetting.Delete().
		Where(
			providersetting.TenantID(tenantID),
			providersetting.OutletIDEQ(outletID),
			providersetting.ProviderType(req.ProviderType),
			providersetting.EnvironmentEQ(req.Environment),
			providersetting.KeyEQ("_preferred"),
		).
		Exec(ctx)

	// Create preferred provider selection
	_, err := h.client.ProviderSetting.Create().
		SetTenantID(tenantID).
		SetOutletID(outletID).
		SetChannel(req.ProviderType).
		SetProvider(req.ProviderName).
		SetProviderType(req.ProviderType).
		SetProviderName(req.ProviderName).
		SetEnvironment(req.Environment).
		SetKey("_preferred").
		SetValue(req.ProviderName).
		SetIsPlatform(false).
		SetIsActive(true).
		SetStatus("active").
		Save(ctx)
	if err != nil {
		h.logger.Error("failed to select provider", zap.Error(err))
		jsonError(w, http.StatusInternalServerError, "failed to select provider")
		return
	}

	jsonResponse(w, http.StatusOK, map[string]string{
		"message":       "provider selected",
		"provider_type": req.ProviderType,
		"provider_name": req.ProviderName,
	})
}

// selectedProviders is the provider in use per channel: the one the tenant chose, or for WhatsApp
// the one its linked number is on. Linking a number saves the number and no choice, and the page
// then said "Not configured" for The Nook, whose number was connected (26 December 2026). An
// outlet's own choice comes before the business's.
func selectedProviders(rows []*ent.ProviderSetting) []map[string]string {
	result := make([]map[string]string, 0, len(rows))
	seen := map[string]bool{}
	add := func(s *ent.ProviderSetting) {
		if seen[s.ProviderType] {
			return
		}
		seen[s.ProviderType] = true
		result = append(result, map[string]string{"provider_type": s.ProviderType, "provider_name": s.ProviderName})
	}
	for _, ofOutlet := range []bool{true, false} {
		for _, s := range rows {
			if s.Key == "_preferred" && (s.OutletID != "") == ofOutlet {
				add(s)
			}
		}
	}
	for _, s := range rows {
		if s.Key == "phone_number_id" && s.ProviderType == "whatsapp" && strings.TrimSpace(s.Value) != "" {
			add(s)
		}
	}
	return result
}

// GetSelected returns the tenant's currently selected providers. With an outlet picked, its own
// choice comes first and a WhatsApp number linked to it counts too.
func (h *TenantProviders) GetSelected(w http.ResponseWriter, r *http.Request) {
	tenantID := resolveActingTenantID(r)

	if tenantID == "" {
		jsonError(w, http.StatusBadRequest, "tenant ID required")
		return
	}

	outletID, _ := outletview.Picked(r)
	settings, err := h.client.ProviderSetting.Query().
		Where(
			providersetting.TenantID(tenantID),
			providersetting.Or(
				providersetting.And(providersetting.OutletIDIn("", outletID), providersetting.KeyEQ("_preferred")),
				providersetting.And(
					providersetting.OutletIDEQ(outletID),
					providersetting.ProviderType("whatsapp"),
					providersetting.KeyEQ("phone_number_id"),
					providersetting.IsActive(true),
				),
			),
		).
		All(r.Context())
	if err != nil {
		jsonError(w, http.StatusNotFound, "no selected providers")
		return
	}

	jsonResponse(w, http.StatusOK, map[string]any{"selected": selectedProviders(settings)})
}

// GetBranding returns a redirect to auth-api for tenant branding.
// Branding data (logo, colors, contact info) is managed exclusively by auth-api.
func (h *TenantProviders) GetBranding(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tenantID := resolveActingTenantID(r)

	if tenantID == "" {
		jsonError(w, http.StatusBadRequest, "tenant ID required")
		return
	}

	t, err := h.client.Tenant.Query().
		Where(tenant.IDEQ(parseUUID(tenantID))).
		Only(ctx)
	if err != nil {
		jsonError(w, http.StatusNotFound, "tenant not found")
		return
	}

	resp := brandingRedirectResponse{
		TenantID:   t.ID.String(),
		TenantSlug: t.Slug,
		Message:    "Branding is managed by auth-api. Fetch branding from the auth_api_url below.",
		AuthAPIURL: "GET /api/v1/tenants/by-slug/" + t.Slug,
	}

	jsonResponse(w, http.StatusOK, resp)
}

// UpdateBranding returns 410 Gone — branding is managed at the SSO portal.
func (h *TenantProviders) UpdateBranding(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusGone)
	_ = json.NewEncoder(w).Encode(map[string]string{
		"error":   "gone",
		"message": "Branding is managed at the SSO portal. Visit accounts.codevertexafrica.com/dashboard/settings to manage tenant branding.",
	})
}

// GetProviderSettings returns the tenant's settings for a specific provider (non-secret values only),
// or the picked outlet's. settings holds only what that scope saved itself. When it has no account of
// its own the answer adds inherited_from ("business" or "platform"), effective (the non-secret values
// in force; the inherited account's host and username only for a platform owner) and inherited_keys
// (the keys of effective that are inherited).
func (h *TenantProviders) GetProviderSettings(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tenantID := resolveActingTenantID(r)
	if tenantID == "" && httpware.IsPlatformOwner(ctx) {
		tenantID = h.PlatformID
	}
	if tenantID == "" {
		jsonError(w, http.StatusBadRequest, "tenant ID required")
		return
	}

	providerType := r.URL.Query().Get("provider_type")
	providerName := r.URL.Query().Get("provider_name")
	if providerType == "" || providerName == "" {
		jsonError(w, http.StatusBadRequest, "provider_type and provider_name are required")
		return
	}

	outletID := settingsOutlet(r, providerType)

	settings, err := h.client.ProviderSetting.Query().
		Where(
			providersetting.TenantID(tenantID),
			providersetting.OutletIDEQ(outletID),
			providersetting.ProviderType(providerType),
			providersetting.ProviderName(providerName),
			providersetting.IsActive(true),
			providersetting.KeyNEQ("_config"),
			providersetting.KeyNEQ("_preferred"),
		).
		All(ctx)
	if err != nil {
		jsonError(w, http.StatusInternalServerError, "failed to load settings")
		return
	}

	result := make(map[string]string)
	for _, s := range settings {
		// Key-based check too: rows saved before a key was classed secret (e.g. an FCM
		// service_account saved in plain text) must still never be echoed back.
		if s.IsSecret || s.IsEncrypted || encryption.IsSecret(s.Key) {
			if s.Value != "" {
				result[s.Key] = "••••••••"
			} else {
				result[s.Key] = ""
			}
		} else {
			result[s.Key] = s.Value
		}
	}

	resp := map[string]any{
		"provider_type": providerType,
		"provider_name": providerName,
		"settings":      result,
	}
	// A scope without its own account sends with the one above it: an outlet with the business's, a
	// business with the platform's (Platform > Providers). Say so, with the values in force, so the
	// page shows them instead of an empty form with sample values.
	if _, ok := providers.SharedAccounts[providerType+"/"+providerName]; ok {
		platformRows, perr := h.client.ProviderSetting.Query().
			Where(
				providersetting.TenantID(platformTenantID),
				providersetting.IsPlatform(true),
				providersetting.ProviderType(providerType),
				providersetting.ProviderName(providerName),
				providersetting.EnvironmentEQ("production"),
				providersetting.IsActive(true),
				providersetting.KeyNEQ("_config"),
			).
			All(ctx)
		var businessRows []*ent.ProviderSetting
		if perr == nil && outletID != "" {
			businessRows, perr = h.client.ProviderSetting.Query().
				Where(
					providersetting.TenantID(tenantID),
					providersetting.OutletIDEQ(""),
					providersetting.ProviderType(providerType),
					providersetting.ProviderName(providerName),
					providersetting.IsActive(true),
				).
				All(ctx)
		}
		reveal := httpware.IsPlatformOwner(ctx)
		inh := inheritedProviderSettings(providerType, providerName, settingRows(settings), settingRows(platformRows), reveal)
		if outletID != "" {
			inh = inheritedOutletSettings(providerType, providerName, settingRows(settings), settingRows(businessRows), settingRows(platformRows), reveal)
		}
		if perr != nil {
			h.logger.Warn("failed to load the inherited provider settings", zap.String("provider", providerName), zap.Error(perr))
		} else if inh.From != "" {
			resp["inherited_from"] = inh.From
			resp["effective"] = inh.Effective
			resp["inherited_keys"] = inh.Keys
		}
	}

	jsonResponse(w, http.StatusOK, resp)
}

// outletChannels are the channels an outlet can have its own account on. Push is the whole
// business's: it belongs to the app, not to a branch.
var outletChannels = map[string]bool{"whatsapp": true, "email": true, "sms": true}

// settingsOutlet is the outlet whose provider settings a request reads, "" for the business's.
func settingsOutlet(r *http.Request, providerType string) string {
	if !outletChannels[providerType] {
		return ""
	}
	outlet, _ := outletview.Picked(r)
	return outlet
}

// changedOutlet is settingsOutlet for a request that changes settings. It answers and returns false
// when the picked outlet is not one of the business's (its settings would be saved where no send
// looks for them), or when a person limited to outlets would change the whole business's.
func (h *TenantProviders) changedOutlet(w http.ResponseWriter, r *http.Request, tenantID, providerType string) (string, bool) {
	outlet := settingsOutlet(r, providerType)
	if outlet == "" {
		if _, restricted := outletview.Picked(r); restricted {
			jsonError(w, http.StatusForbidden, "you can change your own outlet's settings only")
			return "", false
		}
		return "", true
	}
	if h.outlets != nil {
		if _, err := h.outlets(r.Context(), tenantID, outlet); err != nil {
			h.logger.Warn("provider settings: outlet not found", zap.String("tenant_id", tenantID), zap.String("outlet_id", outlet), zap.Error(err))
			jsonError(w, http.StatusConflict, "the picked outlet could not be found in this business: pick it again, then retry")
			return "", false
		}
	}
	return outlet, true
}

// ResetProviderSettings removes the email or SMS account saved for the business, or for the picked
// outlet, so it uses the one above it again: an outlet the business's, a business the platform's.
// A WhatsApp number is disconnected with its own route, which also releases it at Meta.
func (h *TenantProviders) ResetProviderSettings(w http.ResponseWriter, r *http.Request) {
	providerType, providerName := r.URL.Query().Get("provider_type"), r.URL.Query().Get("provider_name")
	if _, shared := providers.SharedAccounts[providerType+"/"+providerName]; !shared {
		jsonError(w, http.StatusBadRequest, "only an email or SMS account can be removed here")
		return
	}
	tenantID := resolveActingTenantID(r)
	if tenantID == "" {
		jsonError(w, http.StatusBadRequest, "tenant ID required")
		return
	}
	outletID, ok := h.changedOutlet(w, r, tenantID, providerType)
	if !ok {
		return
	}
	rows := []predicate.ProviderSetting{
		providersetting.TenantID(tenantID),
		providersetting.OutletIDEQ(outletID),
		providersetting.IsPlatform(false),
		providersetting.ProviderType(providerType),
		providersetting.ProviderName(providerName),
		providersetting.KeyNEQ("_config"),
	}
	if outletID == "" {
		rows = append(rows, providersetting.KeyNEQ("_preferred")) // the business keeps its choice of provider
	}
	n, err := h.client.ProviderSetting.Delete().Where(rows...).Exec(r.Context())
	if err != nil {
		h.logger.Error("failed to remove provider settings", zap.String("tenant_id", tenantID), zap.String("outlet_id", outletID), zap.Error(err))
		jsonError(w, http.StatusInternalServerError, "failed to remove the settings")
		return
	}
	pcfg.InvalidateCache()
	h.logger.Info("provider settings removed", zap.String("tenant_id", tenantID), zap.String("outlet_id", outletID),
		zap.String("provider", providerName), zap.Int("rows", n))
	jsonResponse(w, http.StatusOK, map[string]any{"message": "settings removed", "removed": n > 0})
}

type saveTenantSettingsRequest struct {
	ProviderType string            `json:"provider_type"`
	ProviderName string            `json:"provider_name"`
	Settings     map[string]string `json:"settings"`
}

// SaveProviderSettings saves the tenant's provider settings, or the picked outlet's.
func (h *TenantProviders) SaveProviderSettings(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tenantID := resolveActingTenantID(r)
	if tenantID == "" && httpware.IsPlatformOwner(ctx) {
		tenantID = h.PlatformID
	}
	if tenantID == "" {
		jsonError(w, http.StatusBadRequest, "tenant ID required")
		return
	}

	var req saveTenantSettingsRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.ProviderType == "" || req.ProviderName == "" {
		jsonError(w, http.StatusBadRequest, "provider_type and provider_name are required")
		return
	}

	outletID, ok := h.changedOutlet(w, r, tenantID, req.ProviderType)
	if !ok {
		return
	}

	// Fetch existing settings before delete so we can preserve values not supplied in the request
	existingRows, err := h.client.ProviderSetting.Query().
		Where(
			providersetting.TenantID(tenantID),
			providersetting.OutletIDEQ(outletID),
			providersetting.ProviderType(req.ProviderType),
			providersetting.ProviderName(req.ProviderName),
			providersetting.KeyNEQ("_config"),
			providersetting.KeyNEQ("_preferred"),
		).
		All(ctx)
	if err != nil {
		h.logger.Error("failed to read the saved provider settings", zap.String("tenant_id", tenantID), zap.Error(err))
		jsonError(w, http.StatusInternalServerError, "failed to save settings")
		return
	}

	type existingVal struct {
		Value       string
		IsSecret    bool
		IsEncrypted bool
	}
	existing := make(map[string]existingVal, len(existingRows))
	existingPlain := make(map[string]string, len(existingRows))
	for _, row := range existingRows {
		existing[row.Key] = existingVal{Value: row.Value, IsSecret: row.IsSecret, IsEncrypted: row.IsEncrypted}
		existingPlain[row.Key] = row.Value
	}
	if msg := managedWhatsAppEditRefusal(req.ProviderType, req.ProviderName, httpware.IsPlatformOwner(ctx), existingPlain, req.Settings); msg != "" {
		jsonError(w, http.StatusForbidden, msg)
		return
	}
	if msg := manualWhatsAppNumberRefusal(req.ProviderType, req.ProviderName, tenantID, h.PlatformID, httpware.IsPlatformOwner(ctx), existingPlain, req.Settings); msg != "" {
		jsonError(w, http.StatusUnprocessableEntity, msg)
		return
	}

	// All or nothing: the old rows, passwords included, are only gone once the new ones are saved.
	tx, err := h.client.Tx(ctx)
	if err != nil {
		h.logger.Error("failed to save provider settings", zap.String("tenant_id", tenantID), zap.Error(err))
		jsonError(w, http.StatusInternalServerError, "failed to save settings")
		return
	}
	defer func() { _ = tx.Rollback() }() // does nothing after the commit

	if _, err := tx.ProviderSetting.Delete().
		Where(
			providersetting.TenantID(tenantID),
			providersetting.OutletIDEQ(outletID),
			providersetting.ProviderType(req.ProviderType),
			providersetting.ProviderName(req.ProviderName),
			providersetting.KeyNEQ("_config"),
			providersetting.KeyNEQ("_preferred"),
		).
		Exec(ctx); err != nil {
		h.logger.Error("failed to replace provider settings", zap.String("tenant_id", tenantID), zap.Error(err))
		jsonError(w, http.StatusInternalServerError, "failed to save settings")
		return
	}

	// Track which keys we've processed from the request
	processed := make(map[string]bool, len(req.Settings))

	for k, v := range req.Settings {
		processed[k] = true
		value := v
		isEncrypted := false
		isSecret := encryption.IsSecret(k)
		if old, ok := existing[k]; ok {
			isSecret = isSecret || old.IsSecret
		}

		// For empty or masked values, preserve existing DB value (including its encrypted state)
		if v == "" || v == "••••••••" {
			if old, ok := existing[k]; ok && old.Value != "" {
				value = old.Value
				isEncrypted = old.IsEncrypted
			} else {
				continue
			}
		} else if isSecret {
			// Encrypt new secret values at rest using the resolved primary key (if any).
			if enc, ok, encErr := h.keyProvider.Encrypt(ctx, v); encErr == nil && ok {
				value = enc
				isEncrypted = true
			}
		}

		_, err := tx.ProviderSetting.Create().
			SetTenantID(tenantID).
			SetOutletID(outletID).
			SetChannel(req.ProviderType).
			SetProvider(req.ProviderName).
			SetProviderType(req.ProviderType).
			SetProviderName(req.ProviderName).
			SetEnvironment("production").
			SetKey(k).
			SetValue(value).
			SetIsSecret(isSecret).
			SetIsEncrypted(isEncrypted).
			SetIsPlatform(false).
			SetIsActive(true).
			SetStatus("active").
			Save(ctx)
		if err != nil {
			h.logger.Error("failed to save provider setting", zap.String("key", k), zap.Error(err))
			jsonError(w, http.StatusInternalServerError, "failed to save settings")
			return
		}
	}

	// Re-create existing settings that were not in the request (preserve untouched keys with their encrypted state)
	for k, old := range existing {
		if processed[k] || old.Value == "" {
			continue
		}
		_, err := tx.ProviderSetting.Create().
			SetTenantID(tenantID).
			SetOutletID(outletID).
			SetChannel(req.ProviderType).
			SetProvider(req.ProviderName).
			SetProviderType(req.ProviderType).
			SetProviderName(req.ProviderName).
			SetEnvironment("production").
			SetKey(k).
			SetValue(old.Value).
			SetIsSecret(old.IsSecret).
			SetIsEncrypted(old.IsEncrypted).
			SetIsPlatform(false).
			SetIsActive(true).
			SetStatus("active").
			Save(ctx)
		if err != nil {
			h.logger.Error("failed to keep an existing provider setting", zap.String("key", k), zap.Error(err))
			jsonError(w, http.StatusInternalServerError, "failed to save settings")
			return
		}
	}

	if err := tx.Commit(); err != nil {
		h.logger.Error("failed to save provider settings", zap.String("tenant_id", tenantID), zap.Error(err))
		jsonError(w, http.StatusInternalServerError, "failed to save settings")
		return
	}
	pcfg.InvalidateCache() // a test right after the save uses the new values
	jsonResponse(w, http.StatusOK, map[string]string{"message": "settings saved"})
}

type testTenantProviderRequest struct {
	ProviderType string `json:"provider_type"`
	ProviderName string `json:"provider_name"`
	To           string `json:"to"` // Email or phone for test message
}

// TestProvider sends a live test message through the calling tenant's own configured provider
// (mirrors PlatformProviders.TestProvider, but resolved via LoadTenantProviderSettings's
// tenant-over-platform hierarchy so it tests exactly what a real send for this tenant would use).
// The test is for the picked outlet: it goes out from the WhatsApp number, email or SMS account that
// outlet's real messages use, and the answer names it. Until 26 December 2026 it always used the
// business's, so The Nook's test arrived from Urban Loft.
func (h *TenantProviders) TestProvider(w http.ResponseWriter, r *http.Request) {
	if h.manager == nil {
		jsonError(w, http.StatusServiceUnavailable, "test connection is not available")
		return
	}
	ctx := r.Context()
	tenantID := resolveActingTenantID(r)
	if tenantID == "" {
		jsonError(w, http.StatusBadRequest, "tenant_id required")
		return
	}

	var req testTenantProviderRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.ProviderType == "" || req.ProviderName == "" {
		jsonError(w, http.StatusBadRequest, "provider_type and provider_name are required")
		return
	}
	if req.ProviderType == "email" && req.To == "" {
		jsonError(w, http.StatusBadRequest, "to is required to test an email provider")
		return
	}

	var outlet cache.OutletBranding
	if outletChannels[req.ProviderType] {
		var oerr error
		if ctx, outlet, oerr = sendingOutlet(r, tenantID, h.outlets); oerr != nil {
			h.logger.Warn("provider test: outlet not read", zap.String("tenant_id", tenantID), zap.String("provider", req.ProviderName), zap.Error(oerr))
			jsonResponse(w, http.StatusBadRequest, map[string]any{
				"success": false,
				"error":   "the picked outlet could not be read, so nothing was sent: pick it again and retry",
				"message": "test connection failed",
			})
			return
		}
	}

	req.To = strings.TrimSpace(req.To)
	if req.ProviderType == "sms" {
		req.To = strings.ReplaceAll(req.To, " ", "")
	}
	refund, refusal := h.billProviderTest(r, tenantID, req)
	if refusal != "" {
		jsonResponse(w, http.StatusBadRequest, map[string]any{
			"success": false,
			"error":   refusal,
			"message": "test connection failed",
		})
		return
	}

	info, err := h.manager.TestConnection(ctx, tenantID, req.ProviderType, req.ProviderName, req.To)
	if err != nil {
		refund()
		h.logger.Warn("tenant provider test failed",
			zap.String("tenant_id", tenantID), zap.String("outlet_id", outlet.OutletID), zap.String("provider", req.ProviderName), zap.Error(err))
		reason := err.Error()
		if outlet.Own() && errors.Is(err, providers.ErrNoWhatsAppNumber) {
			reason = outlet.Name + " sends only from its own WhatsApp number and none is linked to it yet: link one for it first"
		}
		jsonResponse(w, http.StatusBadRequest, map[string]any{
			"success": false,
			"error":   reason,
			"message": "test connection failed",
		})
		return
	}
	if req.ProviderType == "whatsapp" && req.To != "" {
		h.recordWhatsAppTest(ctx, tenantID, outlet.OutletID, req.To, info)
	}
	awaitWhatsAppTestOutcome(ctx, req.ProviderType, info)

	jsonResponse(w, http.StatusOK, map[string]any{
		"success":       true,
		"provider_type": req.ProviderType,
		"provider_name": req.ProviderName,
		"message": providerTestMessage(req.ProviderType, req.To, info) + whatsAppTestSender(info) +
			testAccount(h.manager.SenderAccount(ctx, tenantID, req.ProviderType, req.ProviderName), outlet.Name),
		"info": info,
	})
}

// testAccount says whose email or SMS account a test used, "" for another provider.
func testAccount(a providers.SenderAccount, outletName string) string {
	whose := ""
	switch a.Owner {
	case providers.OwnerOutlet:
		whose = firstNonBlank(outletName, "the outlet") + "'s own account"
	case providers.OwnerBusiness:
		whose = "the business's account"
	case providers.OwnerPlatform:
		whose = "the platform's account"
	default:
		return ""
	}
	if a.From == "" {
		return ". It uses " + whose
	}
	return ". It uses " + whose + " and sends as " + a.From
}

// whatsAppTestSender names the number a WhatsApp test went out from, "" when Meta did not say.
func whatsAppTestSender(info map[string]interface{}) string {
	number, _ := info["from_number"].(string)
	if number == "" {
		return ""
	}
	if name, _ := info["from_name"].(string); name != "" {
		number += " (" + name + ")"
	}
	return ". Sent from " + number
}

// recordWhatsAppTest puts a WhatsApp test in the delivery log, under the outlet it was for, where
// Meta's status webhook moves it on. The test is sent here and not by the worker, which logs every
// other message. A failed write never fails the test: the message is already on its way.
func (h *TenantProviders) recordWhatsAppTest(ctx context.Context, tenantID, outletID, to string, info map[string]interface{}) {
	from, _ := info["phone_number_id"].(string)
	h.logger.Info("whatsapp test sent", zap.String("tenant_id", tenantID), zap.String("outlet_id", outletID), zap.String("phone_number_id", from))
	if h.client == nil {
		return
	}
	row := h.client.DeliveryLog.Create().
		SetTenantID(tenantID).
		SetTemplateID("whatsapp/test_message").
		SetChannel("whatsapp").
		SetRecipient(to).
		SetStatus("sent")
	if id, _ := info["message_id"].(string); id != "" {
		row.SetProviderMessageID(id)
	}
	if outletID != "" {
		row.SetMetadata(map[string]any{outletview.Key: outletID})
	}
	if err := row.Exec(ctx); err != nil {
		h.logger.Warn("whatsapp test not recorded in the delivery log", zap.String("tenant_id", tenantID), zap.Error(err))
	}
}

// providerTestMessage is the Test button's answer. A WhatsApp test send reports how it went out:
// Meta accepts it at once and reports delivery seconds later, and only the free text fallback is
// limited to the 24 hour window (#131047).
func providerTestMessage(providerType, to string, info map[string]interface{}) string {
	if st, ok := info["delivery"].(templatecat.SendStatus); ok && providerType == "whatsapp" && to != "" {
		switch {
		case st.Status == "delivered" || st.Status == "read":
			return fmt.Sprintf("test message delivered to %s (template %v)", to, info["template"])
		case st.Status == "failed" && st.Code == 131049:
			return "Meta accepted the test but did not deliver it: error 131049, Meta's limit on marketing messages per person. " +
				"Meta bills this template as marketing on this WhatsApp account; check its category under Message templates"
		case st.Status == "failed" && st.Code == 131026:
			return "Meta accepted the test but did not deliver it: error 131026, " + to + " cannot receive WhatsApp messages " +
				"(no WhatsApp account, an old app, or Meta's terms not accepted on that phone)"
		case st.Status == "failed":
			return fmt.Sprintf("Meta accepted the test but did not deliver it: error %d, %s", st.Code, firstNonBlank(st.Detail, st.Title, "no reason given"))
		}
	}
	if providerType == "whatsapp" && to != "" {
		if info["sent_as"] == providers.TestSentAsTemplate {
			return fmt.Sprintf("test message accepted by Meta as the approved template %v; delivery shows in Monitoring", info["template"])
		}
		return fmt.Sprintf("the test template %v is not approved on this WhatsApp account yet, so a free text was sent instead. "+
			"It reaches the phone only if that person wrote to this WhatsApp number in the last 24 hours; delivery shows in Monitoring", info["template"])
	}
	if info != nil {
		return "connection verified"
	}
	return "test message sent successfully"
}

func parseUUID(s string) uuid.UUID {
	u, _ := uuid.Parse(s)
	return u
}

// RegisterTenantProviderRoutes registers tenant provider routes. read guards the routes that show
// the provider setup, manage the ones that change it or send a test. Branding stays readable by
// every signed-in user: the pages draw their logo and colours from it.
func (h *TenantProviders) RegisterTenantProviderRoutes(r chi.Router, read, manage func(http.Handler) http.Handler) {
	r.Route("/providers", func(prov chi.Router) {
		prov.With(read).Get("/available", h.ListAvailable)
		prov.With(read).Get("/selected", h.GetSelected)
		prov.With(read).Get("/settings", h.GetProviderSettings)
		prov.With(manage).Post("/select", h.SelectProvider)
		prov.With(manage).Post("/settings", h.SaveProviderSettings)
		prov.With(manage).Delete("/settings", h.ResetProviderSettings)
		prov.With(manage).Post("/test", h.TestProvider)
	})
	r.Get("/branding", h.GetBranding)
	r.Put("/branding", h.UpdateBranding)
}
