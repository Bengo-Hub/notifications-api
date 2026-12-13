package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"go.uber.org/zap"

	"github.com/bengobox/notifications-api/internal/modules/broadcasts"
)

// The composer's helpers (owner, 13 December 2026): starter templates, the sender's MarketFlow
// segments for the audience picker, and AI copy written by marketflow-ai's field writer.

// composeDeps are the MarketFlow services the composer calls with the internal key.
type composeDeps struct {
	marketflowAPI string
	marketflowAI  string
	apiKey        string
	http          *http.Client
}

// WithCompose wires the composer helpers. Without it the starters still work and the AI and
// segment endpoints answer 503.
func (h *BroadcastHandler) WithCompose(marketflowAPI, marketflowAI, apiKey string) *BroadcastHandler {
	h.compose = &composeDeps{marketflowAPI: strings.TrimRight(marketflowAPI, "/"), marketflowAI: strings.TrimRight(marketflowAI, "/"),
		apiKey: apiKey, http: &http.Client{Timeout: 45 * time.Second}}
	return h
}

// Starters godoc
// @Summary Preloaded marketing messages to start a broadcast from
// @Tags Broadcasts
// @Produce json
// @Success 200 {object} map[string]any
// @Router /broadcasts/starters [get]
func (h *BroadcastHandler) Starters(w http.ResponseWriter, r *http.Request) {
	respondJSON(w, http.StatusOK, map[string]any{"data": broadcasts.Starters})
}

// crmTenant is the tenant whose MarketFlow data the composer reads: the sender, or the platform
// tenant for platform broadcasts.
func (h *BroadcastHandler) crmTenant(s broadcasts.Sender) string {
	if s.TenantID != nil {
		return s.TenantID.String()
	}
	return h.drafter.PlatformID
}

// Segments godoc
// @Summary The sender's MarketFlow segments, for the audience picker
// @Tags Broadcasts
// @Produce json
// @Success 200 {object} map[string]any
// @Router /broadcasts/segments [get]
func (h *BroadcastHandler) Segments(w http.ResponseWriter, r *http.Request) {
	s, ok := h.senderOr400(w, r)
	if !ok {
		return
	}
	if h.compose == nil || h.compose.marketflowAPI == "" {
		jsonError(w, http.StatusServiceUnavailable, "segments are not available")
		return
	}
	u := h.compose.marketflowAPI + "/api/v1/internal/segments?tenant_id=" + url.QueryEscape(h.crmTenant(s))
	status, body, err := h.compose.do(r.Context(), http.MethodGet, u, nil)
	if err != nil || status != http.StatusOK {
		h.log.Warn("marketflow segments failed", zap.Int("status", status), zap.Error(err))
		// No segments is not fatal for the composer: the whole list stays available.
		respondJSON(w, http.StatusOK, map[string]any{"data": []any{}})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body)
}

// aiWriteRequest asks for one field of the composer.
type aiWriteRequest struct {
	Field string            `json:"field"` // email_subject, email_body, sms, banner_title, banner_summary
	Form  map[string]string `json:"form"`  // brief, template, audience, current, and the other fields
}

var aiFields = map[string]string{
	"email_subject":  "broadcast_email_subject",
	"email_body":     "broadcast_email_body",
	"sms":            "broadcast_sms",
	"banner_title":   "broadcast_banner_title",
	"banner_summary": "broadcast_banner_summary",
}

// AIWrite godoc
// @Summary Write or improve one broadcast field with AI
// @Description Generates the field from a brief and template, or rewrites form.current. A tenant uses its free daily AI turns, then AI credits (402 when none are left); platform broadcasts are free.
// @Tags Broadcasts
// @Accept json
// @Produce json
// @Success 200 {object} map[string]any
// @Failure 402 {object} map[string]string
// @Router /broadcasts/ai/write [post]
func (h *BroadcastHandler) AIWrite(w http.ResponseWriter, r *http.Request) {
	s, ok := h.senderOr400(w, r)
	if !ok {
		return
	}
	if h.compose == nil || h.compose.marketflowAI == "" {
		jsonError(w, http.StatusServiceUnavailable, "AI writing is not available")
		return
	}
	var req aiWriteRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10)).Decode(&req); err != nil {
		jsonError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	field, known := aiFields[req.Field]
	if !known {
		jsonError(w, http.StatusBadRequest, "this field cannot be written with AI")
		return
	}
	form := map[string]string{"placeholders": "{first_name}, {name}, {business_name}, {sender_name}, {year}, {occasion}"}
	for k, v := range req.Form {
		if len(form) >= 25 {
			break
		}
		if k = strings.TrimSpace(k); k != "" && k != "placeholders" {
			form[k] = v
		}
	}
	if strings.TrimSpace(form["brief"]) == "" && strings.TrimSpace(form["current"]) == "" && strings.TrimSpace(form["template"]) == "" {
		jsonError(w, http.StatusBadRequest, "say what the message is about, pick a template, or write some text to improve")
		return
	}
	payload, _ := json.Marshal(map[string]any{"tenant_id": h.crmTenant(s), "field": field, "form": form, "charge": !s.Platform})
	status, body, err := h.compose.do(r.Context(), http.MethodPost, h.compose.marketflowAI+"/api/v1/internal/os/field-suggest", payload)
	if err != nil {
		h.log.Warn("marketflow-ai write failed", zap.Error(err))
		jsonError(w, http.StatusBadGateway, "the AI writer is not reachable just now; try again")
		return
	}
	if status != http.StatusOK {
		var e struct {
			Error   string `json:"error"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(body, &e)
		msg := e.Message
		if msg == "" {
			msg = e.Error
		}
		if msg == "" {
			msg = "the AI writer could not write this just now; try again"
		}
		// 402 (no AI turns or credits) and 422 (the text failed the checks) reach the sender as they are.
		if status != http.StatusPaymentRequired && status != http.StatusUnprocessableEntity && status != http.StatusBadRequest {
			status = http.StatusBadGateway
		}
		jsonError(w, status, msg)
		return
	}
	var out struct {
		Text string `json:"text"`
	}
	_ = json.Unmarshal(body, &out)
	respondJSON(w, http.StatusOK, map[string]any{"field": req.Field, "text": out.Text})
}

func (c *composeDeps) do(ctx context.Context, method, u string, body []byte) (int, []byte, error) {
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("X-API-Key", c.apiKey)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, b, err
}
