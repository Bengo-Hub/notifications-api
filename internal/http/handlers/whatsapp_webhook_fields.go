package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"

	httpware "github.com/Bengo-Hub/httpware"
	"go.uber.org/zap"

	"github.com/bengobox/notifications-api/internal/providers/whatsapp"
)

// Which kinds of notice Meta sends us is a setting of the Meta app itself, one list for every
// WhatsApp account. A field that is off there never arrives, and nothing here says so.

const whatsAppWebhookObject = "whatsapp_business_account"

// whatsAppWebhookFields are the fields WhatsAppIncoming reads.
var whatsAppWebhookFields = []string{"messages", "message_template_status_update", "template_category_update"}

// appWebhook is the app's webhook for one object, as Meta keeps it.
type appWebhook struct {
	Object      string         `json:"object"`
	CallbackURL string         `json:"callback_url"`
	Fields      []webhookField `json:"fields"`
}

// webhookField is a field's name. Meta answers {"name","version"}; its reference also shows a
// plain string.
type webhookField string

func (f *webhookField) UnmarshalJSON(b []byte) error {
	if len(b) > 0 && b[0] == '"' {
		return json.Unmarshal(b, (*string)(f))
	}
	var o struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(b, &o); err != nil {
		return err
	}
	*f = webhookField(o.Name)
	return nil
}

func (a appWebhook) names() []string {
	out := make([]string, 0, len(a.Fields))
	for _, f := range a.Fields {
		out = append(out, string(f))
	}
	slices.Sort(out)
	return out
}

// without returns the names of a that are not in b.
func without(a, b []string) []string {
	out := []string{}
	for _, f := range a {
		if !slices.Contains(b, f) {
			out = append(out, f)
		}
	}
	return out
}

// webhookFieldsState is what Meta sends us now and what it does not.
type webhookFieldsState struct {
	Fields  []string `json:"fields"`
	Missing []string `json:"missing"`
	// Added is what this call switched on.
	Added []string `json:"added,omitempty"`
}

// metaApp is the platform's Meta app, with what is needed to change its own settings.
type metaApp struct {
	id, secret, version string
}

// token is the app's own access token, the only one Meta accepts for the app's webhooks.
func (a metaApp) token() string { return a.id + "|" + a.secret }

func (a metaApp) path() string { return url.PathEscape(a.id) + "/subscriptions" }

// webhookApp answers who may not act and what is missing, else the platform's Meta app.
func (h *WhatsAppEmbeddedSignupHandler) webhookApp(ctx context.Context, w http.ResponseWriter, r *http.Request) (metaApp, bool) {
	if !httpware.IsPlatformOwner(r.Context()) {
		jsonError(w, http.StatusForbidden, "only a platform owner can manage the Meta app's webhook")
		return metaApp{}, false
	}
	creds, err := h.creds(ctx)
	if err != nil || creds["app_id"] == "" || creds["app_secret"] == "" {
		jsonError(w, http.StatusServiceUnavailable, "the Meta app ID and app secret are not set: add them under Platform > Providers > WhatsApp (Meta Cloud)")
		return metaApp{}, false
	}
	return metaApp{id: creds["app_id"], secret: creds["app_secret"], version: whatsapp.GraphVersion(creds["api_version"])}, true
}

// readAppWebhook returns the app's WhatsApp webhook, empty when it has none.
func (h *WhatsAppEmbeddedSignupHandler) readAppWebhook(ctx context.Context, app metaApp) (appWebhook, error) {
	var out struct {
		Data []appWebhook `json:"data"`
	}
	if err := h.graphGetJSON(ctx, app.version, app.path(), app.token(), &out); err != nil {
		return appWebhook{}, err
	}
	for _, s := range out.Data {
		if s.Object == whatsAppWebhookObject {
			return s, nil
		}
	}
	return appWebhook{}, nil
}

// addAppWebhookFields switches fields on. Meta adds them to those already on, and checks the
// callback address with the verify token before it answers.
func (h *WhatsAppEmbeddedSignupHandler) addAppWebhookFields(ctx context.Context, app metaApp, callback string, fields []string) error {
	return h.graphPost(ctx, app.version, app.path(), app.token(), map[string]any{
		"object": whatsAppWebhookObject, "callback_url": callback, "verify_token": metaWebhookVerifyToken(),
		"fields": strings.Join(fields, ","), "include_values": true,
	})
}

// WebhookFields reports which WhatsApp notices Meta sends us. Platform owners only.
//
// @Summary WhatsApp webhook fields switched on in the Meta app
// @Tags WhatsApp
// @Produce json
// @Success 200 {object} webhookFieldsState
// @Failure 403,422,502,503 {object} errorResponse
// @Security bearerAuth
// @Router /billing/whatsapp/webhook-fields [get]
func (h *WhatsAppEmbeddedSignupHandler) WebhookFields(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), graphCallTimeout)
	defer cancel()
	app, ok := h.webhookApp(ctx, w, r)
	if !ok {
		return
	}
	hook, err := h.readAppWebhook(ctx, app)
	if err != nil {
		writeMetaRefusal(w, err, app.token(), "Meta refused to show the app's webhook", "", app.secret)
		return
	}
	jsonResponse(w, http.StatusOK, webhookFieldsState{Fields: hook.names(), Missing: without(whatsAppWebhookFields, hook.names())})
}

// SubscribeWebhookFields switches on the WhatsApp fields our webhook reads and the Meta app does
// not send yet. The callback address and every field already on stay as they are. It is safe to
// call again. Platform owners only.
//
// @Summary Switch on the missing WhatsApp webhook fields in the Meta app
// @Tags WhatsApp
// @Produce json
// @Success 200 {object} webhookFieldsState
// @Failure 403,409,422,502,503 {object} errorResponse
// @Security bearerAuth
// @Router /billing/whatsapp/webhook-fields [post]
func (h *WhatsAppEmbeddedSignupHandler) SubscribeWebhookFields(w http.ResponseWriter, r *http.Request) {
	// A caller that goes away must not stop a repair half way.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), signupTimeout)
	defer cancel()
	app, ok := h.webhookApp(ctx, w, r)
	if !ok {
		return
	}
	refused := func(err error, what string) {
		h.log.Error("whatsapp webhook fields: "+what, zap.String("error", sanitizeMetaText(err.Error(), app.token(), app.secret, metaWebhookVerifyToken())))
		writeMetaRefusal(w, err, app.token(), what, "", app.secret, metaWebhookVerifyToken())
	}
	hook, err := h.readAppWebhook(ctx, app)
	if err != nil {
		refused(err, "Meta refused to show the app's webhook")
		return
	}
	if hook.CallbackURL == "" {
		jsonError(w, http.StatusConflict, "the Meta app has no WhatsApp webhook yet: set its callback address in the Meta app first")
		return
	}
	before := hook.names()
	missing := without(whatsAppWebhookFields, before)
	if len(missing) == 0 {
		jsonResponse(w, http.StatusOK, webhookFieldsState{Fields: before, Missing: missing})
		return
	}
	if err := h.addAppWebhookFields(ctx, app, hook.CallbackURL, missing); err != nil {
		refused(err, "Meta refused to switch the webhook fields on")
		return
	}
	after, err := h.readAppWebhook(ctx, app)
	if err != nil {
		refused(err, "The fields were sent, but Meta refused to show the app's webhook")
		return
	}
	// Without "messages" no customer message would arrive, so anything dropped is put back.
	if lost := without(before, after.names()); len(lost) > 0 {
		h.log.Error("whatsapp webhook fields: Meta dropped fields that were on, putting them back", zap.Strings("lost", lost))
		if err := h.addAppWebhookFields(ctx, app, hook.CallbackURL, append(lost, missing...)); err != nil {
			refused(err, "Meta dropped fields that were on and refused to put them back ("+strings.Join(lost, ", ")+"): switch them on in the Meta app now")
			return
		}
		if after, err = h.readAppWebhook(ctx, app); err != nil {
			refused(err, "Dropped fields were sent again, but Meta refused to show the app's webhook")
			return
		}
		if lost = without(before, after.names()); len(lost) > 0 {
			h.log.Error("whatsapp webhook fields: fields still off after the repair", zap.Strings("lost", lost))
			jsonError(w, http.StatusBadGateway, "Meta dropped fields that were on: switch "+strings.Join(lost, ", ")+" on in the Meta app now")
			return
		}
	}
	now := after.names()
	h.log.Info("whatsapp webhook fields switched on", zap.Strings("added", without(now, before)), zap.Strings("fields", now))
	jsonResponse(w, http.StatusOK, webhookFieldsState{Fields: now, Missing: without(whatsAppWebhookFields, now), Added: without(now, before)})
}
