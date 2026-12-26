package handlers

import (
	"context"
	"net/http"

	httpware "github.com/Bengo-Hub/httpware"
	"go.uber.org/zap"

	"github.com/bengobox/notifications-api/internal/ent/serviceconfig"
	"github.com/bengobox/notifications-api/internal/modules/wapool"
	pcfg "github.com/bengobox/notifications-api/internal/providers/config"
	"github.com/bengobox/notifications-api/internal/providers/whatsapp"
)

// The shared number belongs to no tenant, so it never goes through a link, which is what registers
// a number on Cloud API and subscribes our webhook. Naming it in the platform setting alone left
// people unable to find it on WhatsApp (26 December 2026).

// sharedNumberState is the shared number as Meta sees it now.
type sharedNumberState struct {
	PhoneNumberID          string `json:"phone_number_id"`
	WABAID                 string `json:"waba_id"`
	DisplayPhoneNumber     string `json:"display_phone_number"`
	VerifiedName           string `json:"verified_name"`
	NameStatus             string `json:"name_status"`
	Status                 string `json:"status"`
	PlatformType           string `json:"platform_type"`
	CodeVerificationStatus string `json:"code_verification_status"`
	// Registered is true when people can reach the number on WhatsApp.
	Registered bool `json:"registered"`
}

// loadSharedConfig reads the platform's shared number setting.
func (h *WhatsAppEmbeddedSignupHandler) loadSharedConfig(ctx context.Context) (wapool.Config, bool) {
	row, err := h.client.ServiceConfig.Query().
		Where(serviceconfig.ConfigKey(wapool.ConfigKey), serviceconfig.TenantIDIsNil()).First(ctx)
	if err != nil {
		return wapool.Config{}, false
	}
	return wapool.ParseConfig(row.ConfigValue)
}

// sharedNumberTarget answers who may not act and what is missing, else the number, the platform
// token and the Graph version to use.
func (h *WhatsAppEmbeddedSignupHandler) sharedNumberTarget(ctx context.Context, w http.ResponseWriter, r *http.Request) (c wapool.Config, token, version string, ok bool) {
	if !httpware.IsPlatformOwner(r.Context()) {
		jsonError(w, http.StatusForbidden, "only a platform owner can manage the shared number")
		return c, "", "", false
	}
	if c, ok = h.sharedConfig(ctx); !ok {
		jsonError(w, http.StatusNotFound, "no shared number is set up")
		return c, "", "", false
	}
	creds, err := h.creds(ctx)
	if err != nil || creds["access_token"] == "" {
		jsonError(w, http.StatusServiceUnavailable, "the platform WhatsApp access token is not set: add it under Platform > Providers > WhatsApp (Meta Cloud)")
		return c, "", "", false
	}
	return c, creds["access_token"], whatsapp.GraphVersion(creds["api_version"]), true
}

func (h *WhatsAppEmbeddedSignupHandler) readSharedNumber(ctx context.Context, c wapool.Config, token, version string) (sharedNumberState, error) {
	var s sharedNumberState
	err := h.graphGetJSON(ctx, version, c.PhoneNumberID+"?fields=display_phone_number,verified_name,name_status,status,platform_type,code_verification_status", token, &s)
	s.PhoneNumberID, s.WABAID = c.PhoneNumberID, c.WABAID
	s.Registered = registeredOnCloudAPI(s.PlatformType, s.Status)
	return s, err
}

// SharedNumber reports the shared number as Meta sees it now. Platform owners only.
//
// @Summary Live state of the shared WhatsApp number
// @Tags WhatsApp
// @Produce json
// @Success 200 {object} sharedNumberState
// @Failure 403,404,422,502,503 {object} errorResponse
// @Security bearerAuth
// @Router /billing/whatsapp/shared-number [get]
func (h *WhatsAppEmbeddedSignupHandler) SharedNumber(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), graphCallTimeout)
	defer cancel()
	c, token, version, ok := h.sharedNumberTarget(ctx, w, r)
	if !ok {
		return
	}
	s, err := h.readSharedNumber(ctx, c, token, version)
	if err != nil {
		writeMetaRefusal(w, err, token, "Meta refused to show the shared number", systemUserHint)
		return
	}
	jsonResponse(w, http.StatusOK, s)
}

// ActivateSharedNumber puts the shared number to work: it subscribes our webhook to its WhatsApp
// account and registers the number on Cloud API when it is not connected. It is safe to call
// again. Platform owners only.
//
// @Summary Register the shared WhatsApp number and receive its messages
// @Tags WhatsApp
// @Produce json
// @Success 200 {object} sharedNumberState
// @Failure 403,404,422,500,502,503 {object} errorResponse
// @Security bearerAuth
// @Router /billing/whatsapp/shared-number/activate [post]
func (h *WhatsAppEmbeddedSignupHandler) ActivateSharedNumber(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), signupTimeout)
	defer cancel()
	c, token, version, ok := h.sharedNumberTarget(ctx, w, r)
	if !ok {
		return
	}
	s, err := h.readSharedNumber(ctx, c, token, version)
	if err != nil {
		writeMetaRefusal(w, err, token, "Meta refused to show the shared number", systemUserHint)
		return
	}
	if err := h.graphPost(ctx, version, c.WABAID+"/subscribed_apps", token, nil); err != nil {
		h.log.Error("shared number: webhook subscription failed", zap.String("waba_id", c.WABAID), zap.Error(err))
		writeMetaRefusal(w, err, token, "Meta refused to subscribe our webhook to the WhatsApp account", systemUserHint)
		return
	}
	if !s.Registered {
		// The PIN is kept under the shared number's own id, as a tenant's is kept under the tenant.
		owner := wapool.OptOutTenant.String()
		pin, err := h.registerNumber(ctx, owner, version, c.PhoneNumberID, token)
		if err != nil {
			h.log.Error("shared number: registration failed", zap.String("phone_number_id", c.PhoneNumberID), zap.Error(err))
			writeMetaRefusal(w, err, token, "Meta refused to register the shared number for Cloud API", "")
			return
		}
		encPIN, err := h.encrypt(pin)
		if err == nil {
			err = h.save(ctx, owner, []signupSetting{{key: "registration_pin", value: encPIN, secret: true}})
		}
		if err != nil {
			h.log.Error("shared number: could not save the PIN", zap.Error(err))
			jsonError(w, http.StatusInternalServerError, "the number was registered but its PIN could not be saved, contact support")
			return
		}
		pcfg.InvalidateCache()
		if s, err = h.readSharedNumber(ctx, c, token, version); err != nil {
			writeMetaRefusal(w, err, token, "The number is registered, but Meta refused to show it", systemUserHint)
			return
		}
	}
	h.log.Info("shared number active", zap.String("phone_number_id", c.PhoneNumberID), zap.String("status", s.Status))
	jsonResponse(w, http.StatusOK, s)
}
