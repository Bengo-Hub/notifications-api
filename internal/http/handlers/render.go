package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"go.uber.org/zap"

	platformtemplates "github.com/bengobox/notifications-api/internal/platform/templates"
	"github.com/bengobox/notifications-api/internal/providers/email"
)

// BrandingFunc returns a tenant's saved branding, with the outlet's brand over it when outlet (an
// id or code) is not empty; false when it cannot be read (the caller's own brand values are then
// used as sent).
type BrandingFunc func(ctx context.Context, tenant, outlet string) (platformtemplates.Branding, bool)

// renderer is what the render endpoint needs; nil until SetRenderer wires it.
type renderer struct {
	loader   *platformtemplates.Loader
	dir      string
	branding BrandingFunc
}

// SetRenderer wires POST /notifications/messages/render: the template loader (platform edits
// included), the template root for the shared email layout, and the tenant branding lookup.
func (h *NotificationHandler) SetRenderer(loader *platformtemplates.Loader, dir string, branding BrandingFunc) {
	h.render = &renderer{loader: loader, dir: dir, branding: branding}
}

// RenderMessageRequest asks for one template rendered with the caller's data.
type RenderMessageRequest struct {
	Template string         `json:"template" example:"the_nook/booking_confirmed"`
	Tenant   string         `json:"tenant,omitempty"`
	Data     map[string]any `json:"data" swaggertype:"object"`
	// Outlet is the outlet id or code the message is for, as in a send's metadata outlet_id or
	// outlet_code; its brand is shown over the tenant's.
	Outlet string `json:"outlet,omitempty" example:"NOOK"`
}

// RenderMessageResponse is the same text the worker would send for that template. A channel the
// template has no file for comes back empty.
type RenderMessageResponse struct {
	Template string `json:"template"`
	Subject  string `json:"subject"`
	HTML     string `json:"html"`
	Text     string `json:"text"`
	SMS      string `json:"sms"`
	WhatsApp string `json:"whatsapp"`
}

var renderTemplateID = regexp.MustCompile(`^[a-z0-9_]+(/[a-z0-9_]+)+$`)

// renderBudget bounds one render, branding lookup included, so a slow cache never holds the caller.
const renderBudget = 5 * time.Second

// Render returns a template's email (subject, HTML, plain text), SMS and WhatsApp text for the
// caller's data, without sending anything. A tenant that sends from its own mailbox or SMS
// account uses it so the wording still lives here only. Same credential and permission as
// sending (a tenant API key or a signed-in user with the send permission); the tenant comes from
// the credential, and nothing is charged or logged.
//
// @Summary Render a message template without sending
// @Tags Notifications
// @Accept json
// @Produce json
// @Param request body RenderMessageRequest true "Template id and data"
// @Success 200 {object} RenderMessageResponse
// @Failure 400 {object} errorResponse
// @Failure 404 {object} errorResponse
// @Security bearerAuth
// @Security ApiKeyAuth
// @Router /notifications/messages/render [post]
func (h *NotificationHandler) Render(w http.ResponseWriter, r *http.Request) {
	reply := func(status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	if h.render == nil || h.render.loader == nil {
		reply(http.StatusServiceUnavailable, errorResponse{Error: "render_unavailable"})
		return
	}
	var req RenderMessageRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10)).Decode(&req); err != nil {
		reply(http.StatusBadRequest, errorResponse{Error: "invalid_body"})
		return
	}
	req.Template = strings.TrimSpace(req.Template)
	if !renderTemplateID.MatchString(req.Template) {
		reply(http.StatusBadRequest, errorResponse{Error: "invalid_template"})
		return
	}
	tenant := sendingTenant(r, req.Tenant, h.platformID)
	if tenant == "" {
		reply(http.StatusBadRequest, errorResponse{Error: "tenant required"})
		return
	}
	if o := keyOutlet(r); o != "" {
		req.Outlet = o // a key bound to one outlet renders as that outlet, as its sends go out
	}
	ctx, cancel := context.WithTimeout(r.Context(), renderBudget)
	defer cancel()

	out := RenderMessageResponse{Template: req.Template}
	found := false
	if content, err := h.render.loader.Get(ctx, "email/"+req.Template); err == nil {
		found = true
		data := make(map[string]any, len(req.Data)+4)
		for k, v := range req.Data {
			data[k] = v
		}
		if h.render.branding != nil {
			if b, ok := h.render.branding(ctx, tenant, strings.TrimSpace(req.Outlet)); ok {
				platformtemplates.ApplyBranding(data, b)
			}
		}
		platformtemplates.EmailDefaults(data, time.Now())
		base, _ := os.ReadFile(filepath.Join(h.render.dir, "email", "shared", "base.html"))
		body, subject, rerr := platformtemplates.RenderEmail(string(base), content, data)
		if rerr != nil {
			h.log.Warn("render email failed", zap.String("template", req.Template), zap.Error(rerr))
			reply(http.StatusUnprocessableEntity, errorResponse{Error: "render_failed"})
			return
		}
		out.HTML, out.Subject, out.Text = body, subject, email.HTMLToPlainText(body)
	}
	for _, ch := range []struct {
		channel string
		dst     *string
	}{{"sms", &out.SMS}, {"whatsapp", &out.WhatsApp}} {
		content, err := h.render.loader.Get(ctx, ch.channel+"/"+req.Template)
		if err != nil {
			continue
		}
		found = true
		text, rerr := platformtemplates.RenderText(content, req.Data)
		if rerr != nil {
			h.log.Warn("render text failed", zap.String("template", req.Template), zap.String("channel", ch.channel), zap.Error(rerr))
			reply(http.StatusUnprocessableEntity, errorResponse{Error: "render_failed"})
			return
		}
		*ch.dst = text
	}
	if !found {
		reply(http.StatusNotFound, errorResponse{Error: "template_not_found"})
		return
	}
	reply(http.StatusOK, out)
}
