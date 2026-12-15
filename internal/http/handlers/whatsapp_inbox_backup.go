package handlers

import (
	"encoding/json"
	"errors"
	"net/http"

	httpware "github.com/Bengo-Hub/httpware"
	authclient "github.com/Bengo-Hub/shared-auth-client"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/bengobox/notifications-api/internal/modules/whatsappinbox"
	"github.com/bengobox/notifications-api/internal/providers/gdrive"
)

// WhatsAppInboxBackupHandler connects a business's Google Drive for the WhatsApp inbox backup. The
// router lets only owners and admins in.
type WhatsAppInboxBackupHandler struct {
	backup *whatsappinbox.DriveBackup
	log    *zap.Logger
}

// NewWhatsAppInboxBackupHandler builds the handler.
func NewWhatsAppInboxBackupHandler(backup *whatsappinbox.DriveBackup, log *zap.Logger) *WhatsAppInboxBackupHandler {
	return &WhatsAppInboxBackupHandler{backup: backup, log: log.Named("inbox-backup")}
}

// caller is the signed-in person and their own tenant. A platform owner looking at another business
// is refused: the Drive must belong to that business, not to the platform.
func (h *WhatsAppInboxBackupHandler) caller(w http.ResponseWriter, r *http.Request) (tenantID, userID uuid.UUID, ok bool) {
	tenantID, ok = tenantUUID(r)
	if !ok {
		jsonError(w, http.StatusBadRequest, "tenant ID required")
		return
	}
	if own, err := uuid.Parse(httpware.GetTenantID(r.Context())); err != nil || own != tenantID {
		jsonError(w, http.StatusForbidden, "only the business itself can manage its backup")
		return tenantID, userID, false
	}
	claims, found := authclient.ClaimsFromContext(r.Context())
	if !found {
		jsonError(w, http.StatusUnauthorized, "sign in to manage the backup")
		return tenantID, userID, false
	}
	userID, err := claims.UserID()
	if err != nil {
		jsonError(w, http.StatusUnauthorized, "sign in to manage the backup")
		return tenantID, userID, false
	}
	return tenantID, userID, true
}

func (h *WhatsAppInboxBackupHandler) fail(w http.ResponseWriter, tenantID uuid.UUID, err error) {
	status, code := http.StatusBadGateway, "google_failed"
	switch {
	case errors.Is(err, whatsappinbox.ErrBackupUnavailable):
		status, code = http.StatusServiceUnavailable, "not_available"
	case errors.Is(err, whatsappinbox.ErrBadBackupState), errors.Is(err, gdrive.ErrAccessRevoked):
		status, code = http.StatusBadRequest, "expired"
	case errors.Is(err, gdrive.ErrScopeMissing):
		status, code = http.StatusBadRequest, "permission_missing"
	default:
		h.log.Error("inbox backup request failed", zap.String("tenant_id", tenantID.String()), zap.Error(err))
	}
	jsonResponse(w, status, map[string]string{"error": code})
}

// Status reports whether a Google Drive is connected and how the last backup went.
//
// @Summary WhatsApp inbox backup status
// @Tags WhatsApp Inbox
// @Produce json
// @Success 200 {object} whatsappinbox.BackupStatus
// @Failure 403 {object} map[string]string
// @Security bearerAuth
// @Router /whatsapp/inbox-backup [get]
func (h *WhatsAppInboxBackupHandler) Status(w http.ResponseWriter, r *http.Request) {
	tenantID, _, ok := h.caller(w, r)
	if !ok {
		return
	}
	st, err := h.backup.Status(r.Context(), tenantID)
	if err != nil {
		h.log.Error("read inbox backup status", zap.String("tenant_id", tenantID.String()), zap.Error(err))
		jsonError(w, http.StatusInternalServerError, "failed to read the backup status")
		return
	}
	jsonResponse(w, http.StatusOK, st)
}

// Connect starts the Google consent: the browser goes to the returned url.
//
// @Summary Start connecting Google Drive
// @Tags WhatsApp Inbox
// @Produce json
// @Success 200 {object} map[string]string
// @Failure 403,503 {object} map[string]string
// @Security bearerAuth
// @Router /whatsapp/inbox-backup/google/connect [post]
func (h *WhatsAppInboxBackupHandler) Connect(w http.ResponseWriter, r *http.Request) {
	tenantID, userID, ok := h.caller(w, r)
	if !ok {
		return
	}
	u, err := h.backup.Start(r.Context(), tenantID, userID)
	if err != nil {
		h.fail(w, tenantID, err)
		return
	}
	jsonResponse(w, http.StatusOK, map[string]string{"url": u})
}

type completeBackupRequest struct {
	Code  string `json:"code"`
	State string `json:"state"`
}

// Complete finishes the consent with the code and state Google gave the page it returned to. error
// is expired, permission_missing, not_available or google_failed.
//
// @Summary Finish connecting Google Drive
// @Tags WhatsApp Inbox
// @Accept json
// @Produce json
// @Param request body completeBackupRequest true "Code and state from Google"
// @Success 200 {object} whatsappinbox.BackupStatus
// @Failure 400,403,502,503 {object} map[string]string
// @Security bearerAuth
// @Router /whatsapp/inbox-backup/google/complete [post]
func (h *WhatsAppInboxBackupHandler) Complete(w http.ResponseWriter, r *http.Request) {
	tenantID, userID, ok := h.caller(w, r)
	if !ok {
		return
	}
	var req completeBackupRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil || req.Code == "" || req.State == "" {
		jsonError(w, http.StatusBadRequest, "code and state are required")
		return
	}
	if err := h.backup.Finish(r.Context(), tenantID, userID, req.State, req.Code); err != nil {
		h.fail(w, tenantID, err)
		return
	}
	h.Status(w, r)
}

// Disconnect removes the connection. Files already in the Drive stay there.
//
// @Summary Disconnect Google Drive
// @Tags WhatsApp Inbox
// @Success 204
// @Failure 403,500 {object} map[string]string
// @Security bearerAuth
// @Router /whatsapp/inbox-backup [delete]
func (h *WhatsAppInboxBackupHandler) Disconnect(w http.ResponseWriter, r *http.Request) {
	tenantID, _, ok := h.caller(w, r)
	if !ok {
		return
	}
	if err := h.backup.Disconnect(r.Context(), tenantID); err != nil {
		h.log.Error("disconnect inbox backup", zap.String("tenant_id", tenantID.String()), zap.Error(err))
		jsonError(w, http.StatusInternalServerError, "failed to disconnect")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
