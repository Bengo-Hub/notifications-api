package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/Bengo-Hub/pagination"
	authclient "github.com/Bengo-Hub/shared-auth-client"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"go.uber.org/zap"
	"nhooyr.io/websocket"

	"github.com/bengobox/notifications-api/internal/ent"
	"github.com/bengobox/notifications-api/internal/modules/whatsappinbox"
	"github.com/bengobox/notifications-api/internal/ticketing"
)

// WhatsAppInboxHandler exposes the tenant-scoped WhatsApp conversation inbox — list conversations,
// read a thread, mark read, and reply. All routes read the tenant from the JWT (never a client-
// supplied value) via httpware.GetTenantID, same convention as every other tenant-scoped route.
type WhatsAppInboxHandler struct {
	service        *whatsappinbox.Service
	hub            *whatsappinbox.Hub
	allowedOrigins []string
	log            *zap.Logger

	// usesTicketing reports whether the tenant's plan includes the ticketing service; nil means
	// Convert to ticket is not wired. ticketingConsole is the ticketing console's base URL.
	usesTicketing    func(ctx context.Context, tenantID string) bool
	ticketingConsole string

	// Backup manages the business's Google Drive connection; nil leaves its routes out.
	Backup *WhatsAppInboxBackupHandler
}

// WithTicketing enables Convert to ticket. usesTicketing answers whether a tenant has the
// ticketing service; consoleURL is where a ticket link points.
func (h *WhatsAppInboxHandler) WithTicketing(usesTicketing func(ctx context.Context, tenantID string) bool, consoleURL string) *WhatsAppInboxHandler {
	h.usesTicketing = usesTicketing
	h.ticketingConsole = consoleURL
	return h
}

func NewWhatsAppInboxHandler(service *whatsappinbox.Service, hub *whatsappinbox.Hub, allowedOrigins []string, log *zap.Logger) *WhatsAppInboxHandler {
	return &WhatsAppInboxHandler{service: service, hub: hub, allowedOrigins: allowedOrigins, log: log.Named("whatsapp-inbox-handler")}
}

type conversationResponse struct {
	ID                 string  `json:"id"`
	CustomerWaID       string  `json:"customer_wa_id"`
	CustomerName       string  `json:"customer_name,omitempty"`
	LastMessageAt      string  `json:"last_message_at"`
	LastMessagePreview string  `json:"last_message_preview,omitempty"`
	UnreadCount        int     `json:"unread_count"`
	WindowOpen         bool    `json:"window_open"`
	WindowExpiresAt    *string `json:"window_expires_at,omitempty"`
}

type messageResponse struct {
	ID           string `json:"id"`
	Direction    string `json:"direction"`
	MessageType  string `json:"message_type"`
	Body         string `json:"body"`
	Status       string `json:"status"`
	CreatedAt    string `json:"created_at"`
	SentByUserID string `json:"sent_by_user_id,omitempty"`
}

func toMessageResponse(m *ent.WhatsAppMessage) messageResponse {
	mr := messageResponse{
		ID:          m.ID.String(),
		Direction:   string(m.Direction),
		MessageType: m.MessageType,
		Body:        m.Body,
		Status:      m.Status,
		// Sub-second, so a device that stores messages keeps two from the same second in order.
		CreatedAt: m.CreatedAt.Format(time.RFC3339Nano),
	}
	if m.SentByUserID != nil {
		mr.SentByUserID = m.SentByUserID.String()
	}
	return mr
}

// messagePageResponse is one cursor page of a thread: data is oldest first, has_more says older
// messages remain, next_before is the cursor for them (the oldest id on this page).
type messagePageResponse struct {
	Data       []messageResponse `json:"data"`
	HasMore    bool              `json:"has_more"`
	NextBefore string            `json:"next_before,omitempty"`
}

func toConversationResponse(c *ent.WhatsAppConversation) conversationResponse {
	resp := conversationResponse{
		ID:                 c.ID.String(),
		CustomerWaID:       c.CustomerWaID,
		CustomerName:       c.CustomerName,
		LastMessageAt:      c.LastMessageAt.Format(time.RFC3339),
		LastMessagePreview: c.LastMessagePreview,
		UnreadCount:        c.UnreadCount,
	}
	if c.LastInboundAt != nil {
		expires := c.LastInboundAt.Add(whatsappinbox.ReplyWindow)
		resp.WindowOpen = time.Now().Before(expires)
		s := expires.Format(time.RFC3339)
		resp.WindowExpiresAt = &s
	}
	return resp
}

// ListConversations returns the calling tenant's conversations, most recently active first.
//
// @Summary List WhatsApp conversations, most recently active first
// @Tags WhatsApp inbox
// @Produce json
// @Param search query string false "Matches the customer's name, number or last message"
// @Param page query int false "Page, from 1"
// @Param limit query int false "Page size"
// @Success 200 {object} map[string]any "data, total, page, limit, hasMore"
// @Security bearerAuth
// @Router /whatsapp/conversations [get]
func (h *WhatsAppInboxHandler) ListConversations(w http.ResponseWriter, r *http.Request) {
	tenantID, ok := tenantUUID(r)
	if !ok {
		jsonError(w, http.StatusBadRequest, "tenant ID required")
		return
	}
	p := pagination.Parse(r)
	data, total, err := h.service.ListConversations(r.Context(), tenantID, r.URL.Query().Get("search"), p)
	if err != nil {
		h.log.Error("list conversations", zap.Error(err))
		jsonError(w, http.StatusInternalServerError, "failed to list conversations")
		return
	}
	out := make([]conversationResponse, 0, len(data))
	for _, c := range data {
		out = append(out, toConversationResponse(c))
	}
	jsonResponse(w, http.StatusOK, pagination.NewResponse(out, total, p))
}

// GetConversation returns one conversation of the calling tenant (the thread header).
//
// @Summary Get one WhatsApp conversation
// @Tags WhatsApp inbox
// @Produce json
// @Param conversationId path string true "Conversation id"
// @Success 200 {object} conversationResponse
// @Failure 404 {object} map[string]any
// @Security bearerAuth
// @Router /whatsapp/conversations/{conversationId} [get]
func (h *WhatsAppInboxHandler) GetConversation(w http.ResponseWriter, r *http.Request) {
	tenantID, ok := tenantUUID(r)
	if !ok {
		jsonError(w, http.StatusBadRequest, "tenant ID required")
		return
	}
	convID, err := uuid.Parse(chi.URLParam(r, "conversationId"))
	if err != nil {
		jsonError(w, http.StatusBadRequest, "invalid conversation id")
		return
	}
	c, err := h.service.GetConversation(r.Context(), tenantID, convID)
	if err != nil {
		if errors.Is(err, whatsappinbox.ErrNotFound) {
			jsonError(w, http.StatusNotFound, "conversation not found")
			return
		}
		h.log.Error("get conversation", zap.Error(err))
		jsonError(w, http.StatusInternalServerError, "failed to load conversation")
		return
	}
	jsonResponse(w, http.StatusOK, toConversationResponse(c))
}

// ListMessages returns one conversation's thread, oldest first. With a before parameter it pages
// by cursor from the newest message backwards (before empty = the newest page, before=<message
// id> = the page older than that message) and answers messagePageResponse; without it, the
// offset page and total as before.
//
// @Summary List a conversation's messages, oldest first
// @Tags WhatsApp inbox
// @Produce json
// @Param conversationId path string true "Conversation id"
// @Param before query string false "Cursor: empty for the newest page, or next_before for the page older than it"
// @Param limit query int false "Page size"
// @Success 200 {object} messagePageResponse "With before; without it, an offset page with total"
// @Failure 404 {object} map[string]any
// @Security bearerAuth
// @Router /whatsapp/conversations/{conversationId}/messages [get]
func (h *WhatsAppInboxHandler) ListMessages(w http.ResponseWriter, r *http.Request) {
	tenantID, ok := tenantUUID(r)
	if !ok {
		jsonError(w, http.StatusBadRequest, "tenant ID required")
		return
	}
	convID, err := uuid.Parse(chi.URLParam(r, "conversationId"))
	if err != nil {
		jsonError(w, http.StatusBadRequest, "invalid conversation id")
		return
	}
	p := pagination.Parse(r)
	if r.URL.Query().Has("before") {
		h.listMessagesBefore(w, r, tenantID, convID, p.Limit)
		return
	}
	data, total, err := h.service.ListMessages(r.Context(), tenantID, convID, p)
	if err != nil {
		if errors.Is(err, whatsappinbox.ErrNotFound) {
			jsonError(w, http.StatusNotFound, "conversation not found")
			return
		}
		h.log.Error("list messages", zap.Error(err))
		jsonError(w, http.StatusInternalServerError, "failed to list messages")
		return
	}
	out := make([]messageResponse, 0, len(data))
	for _, m := range data {
		out = append(out, toMessageResponse(m))
	}
	jsonResponse(w, http.StatusOK, pagination.NewResponse(out, total, p))
}

// syncMessage is a message with the conversation it belongs to.
type syncMessage struct {
	messageResponse
	ConversationID string `json:"conversation_id"`
}

// syncPageResponse is one page of the device feed. Keep next_after and send it as after next time.
type syncPageResponse struct {
	Data      []syncMessage `json:"data"`
	NextAfter string        `json:"next_after,omitempty"`
	HasMore   bool          `json:"has_more"`
}

// SyncMessages feeds a staff device that keeps its own copy of the inbox: the tenant's messages
// after the cursor, oldest first, across conversations. Messages of the last few seconds come on
// the next call.
//
// @Summary Messages since a cursor, for a device that keeps its own copy of the inbox
// @Tags WhatsApp inbox
// @Produce json
// @Param after query string false "next_after of the previous call; empty starts from the oldest message"
// @Param limit query int false "Page size, at most 100"
// @Success 200 {object} syncPageResponse
// @Failure 400 {object} map[string]any
// @Security bearerAuth
// @Router /whatsapp/conversations/sync [get]
func (h *WhatsAppInboxHandler) SyncMessages(w http.ResponseWriter, r *http.Request) {
	tenantID, ok := tenantUUID(r)
	if !ok {
		jsonError(w, http.StatusBadRequest, "tenant ID required")
		return
	}
	after, err := whatsappinbox.ParseSyncCursor(strings.TrimSpace(r.URL.Query().Get("after")))
	if err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	rows, next, more, err := h.service.ListMessagesAfter(r.Context(), tenantID, after, pagination.Parse(r).Limit)
	if err != nil {
		h.log.Error("sync messages", zap.Error(err))
		jsonError(w, http.StatusInternalServerError, "failed to sync messages")
		return
	}
	resp := syncPageResponse{Data: make([]syncMessage, 0, len(rows)), NextAfter: next.String(), HasMore: more}
	for _, m := range rows {
		resp.Data = append(resp.Data, syncMessage{messageResponse: toMessageResponse(m), ConversationID: m.ConversationID.String()})
	}
	jsonResponse(w, http.StatusOK, resp)
}

func (h *WhatsAppInboxHandler) listMessagesBefore(w http.ResponseWriter, r *http.Request, tenantID, convID uuid.UUID, limit int) {
	before := uuid.Nil
	if s := strings.TrimSpace(r.URL.Query().Get("before")); s != "" {
		id, err := uuid.Parse(s)
		if err != nil {
			jsonError(w, http.StatusBadRequest, "invalid before cursor")
			return
		}
		before = id
	}
	data, hasMore, err := h.service.ListMessagesBefore(r.Context(), tenantID, convID, before, limit)
	if err != nil {
		switch {
		case errors.Is(err, whatsappinbox.ErrNotFound):
			jsonError(w, http.StatusNotFound, "conversation not found")
		case errors.Is(err, whatsappinbox.ErrBadCursor):
			jsonError(w, http.StatusBadRequest, err.Error())
		default:
			h.log.Error("list messages before", zap.Error(err))
			jsonError(w, http.StatusInternalServerError, "failed to list messages")
		}
		return
	}
	resp := messagePageResponse{Data: make([]messageResponse, 0, len(data)), HasMore: hasMore}
	for _, m := range data {
		resp.Data = append(resp.Data, toMessageResponse(m))
	}
	if hasMore && len(data) > 0 {
		resp.NextBefore = data[0].ID.String()
	}
	jsonResponse(w, http.StatusOK, resp)
}

// MarkRead zeroes a conversation's unread counter.
//
// @Summary Mark a WhatsApp conversation read
// @Tags WhatsApp inbox
// @Produce json
// @Param conversationId path string true "Conversation id"
// @Success 200 {object} map[string]any
// @Failure 404 {object} map[string]any
// @Security bearerAuth
// @Router /whatsapp/conversations/{conversationId}/read [post]
func (h *WhatsAppInboxHandler) MarkRead(w http.ResponseWriter, r *http.Request) {
	tenantID, ok := tenantUUID(r)
	if !ok {
		jsonError(w, http.StatusBadRequest, "tenant ID required")
		return
	}
	convID, err := uuid.Parse(chi.URLParam(r, "conversationId"))
	if err != nil {
		jsonError(w, http.StatusBadRequest, "invalid conversation id")
		return
	}
	if err := h.service.MarkRead(r.Context(), tenantID, convID); err != nil {
		if errors.Is(err, whatsappinbox.ErrNotFound) {
			jsonError(w, http.StatusNotFound, "conversation not found")
			return
		}
		jsonError(w, http.StatusInternalServerError, "failed to mark read")
		return
	}
	jsonResponse(w, http.StatusOK, map[string]string{"message": "marked read"})
}

type replyRequest struct {
	Body string `json:"body"`
}

// Reply sends a free-form staff reply. Fails with 409 when Meta's 24h customer-service window has
// closed — checked server-side, not just in the UI.
//
// @Summary Reply to a customer in a WhatsApp conversation
// @Tags WhatsApp inbox
// @Accept json
// @Produce json
// @Param conversationId path string true "Conversation id"
// @Param request body replyRequest true "The message"
// @Success 200 {object} messageResponse
// @Failure 402 {object} map[string]any "No WhatsApp credit left"
// @Failure 404 {object} map[string]any
// @Failure 409 {object} map[string]any "The 24 hour reply window is closed"
// @Failure 502 {object} map[string]any
// @Security bearerAuth
// @Router /whatsapp/conversations/{conversationId}/messages [post]
func (h *WhatsAppInboxHandler) Reply(w http.ResponseWriter, r *http.Request) {
	tenantID, ok := tenantUUID(r)
	if !ok {
		jsonError(w, http.StatusBadRequest, "tenant ID required")
		return
	}
	convID, err := uuid.Parse(chi.URLParam(r, "conversationId"))
	if err != nil {
		jsonError(w, http.StatusBadRequest, "invalid conversation id")
		return
	}
	claims, ok := authclient.ClaimsFromContext(r.Context())
	if !ok {
		jsonError(w, http.StatusUnauthorized, "user identity required")
		return
	}
	userID, uerr := claims.UserID()
	if uerr != nil {
		jsonError(w, http.StatusUnauthorized, "user identity required")
		return
	}

	var req replyRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Body == "" {
		jsonError(w, http.StatusBadRequest, "body is required")
		return
	}

	msg, err := h.service.Reply(r.Context(), tenantID, convID, userID, req.Body)
	if err != nil {
		switch {
		case errors.Is(err, whatsappinbox.ErrNotFound):
			jsonError(w, http.StatusNotFound, "conversation not found")
		case errors.Is(err, whatsappinbox.ErrNoCredits):
			jsonResponse(w, http.StatusPaymentRequired, map[string]string{
				"error":   "insufficient_credits",
				"service": "whatsapp_service",
				"message": err.Error(),
			})
		case errors.Is(err, whatsappinbox.ErrWindowClosed):
			jsonResponse(w, http.StatusConflict, map[string]string{
				"error":   "window_closed",
				"message": "The 24h customer-service window has closed. Free-form replies aren't allowed by Meta outside this window.",
			})
		default:
			h.log.Error("send whatsapp reply", zap.Error(err))
			jsonError(w, http.StatusBadGateway, "failed to send reply: "+err.Error())
		}
		return
	}

	jsonResponse(w, http.StatusOK, toMessageResponse(msg))
}

// StreamInbox upgrades to a WebSocket and pushes a lightweight "whatsapp_message" event whenever
// any conversation in the caller's tenant changes (new inbound message or a staff reply) — the
// client re-fetches the affected conversation/thread rather than receiving the full payload over
// the socket, keeping this hub simple. Tenant-scoped: a connection only ever receives its own
// tenant's events (see whatsappinbox.Hub.BroadcastToTenant).
func (h *WhatsAppInboxHandler) StreamInbox(w http.ResponseWriter, r *http.Request) {
	if h.hub == nil {
		jsonError(w, http.StatusServiceUnavailable, "live updates are not configured")
		return
	}
	tenantID, ok := tenantUUID(r)
	if !ok {
		jsonError(w, http.StatusBadRequest, "tenant ID required")
		return
	}

	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{OriginPatterns: wsOriginPatterns(h.allowedOrigins)})
	if err != nil {
		h.log.Warn("whatsapp inbox: websocket upgrade failed", zap.Error(err))
		return
	}
	defer conn.Close(websocket.StatusNormalClosure, "")

	h.hub.ServeWS(r.Context(), conn, tenantID)
}

// PlatformOrigins are the platform's own apps (apex and every subdomain), allowed on top of the
// configured HTTP origins by the router's CORS and by the inbox websocket alike.
var PlatformOrigins = []string{"https://codevertexafrica.com", "https://*.codevertexafrica.com"}

// wsOriginPatterns turns the HTTP allowed origins (full URLs such as
// https://notifications.codevertexafrica.com) into the host patterns the websocket library
// matches the Origin header's host against. Passing the URLs as they are matched nothing, so the
// inbox socket refused the notifications UI (15 November 2026). No configured origins means any.
func wsOriginPatterns(allowed []string) []string {
	if len(allowed) == 0 {
		return []string{"*"}
	}
	out := make([]string, 0, len(allowed)+len(PlatformOrigins))
	for _, o := range append(append([]string(nil), allowed...), PlatformOrigins...) {
		o = strings.TrimSpace(o)
		if i := strings.Index(o, "://"); i >= 0 {
			o = o[i+3:]
		}
		o = strings.TrimRight(o, "/")
		if o != "" {
			out = append(out, o)
		}
	}
	return out
}

// ticketingServiceTag is the ticketing service's tag in a tenant's subscription.
const ticketingServiceTag = "ticketing"

// ticketingAvailable reports whether Convert to ticket is wired and the tenant has the service.
func (h *WhatsAppInboxHandler) ticketingAvailable(r *http.Request, tenantID uuid.UUID) bool {
	return h.usesTicketing != nil && h.usesTicketing(r.Context(), tenantID.String())
}

// TicketingStatus tells the inbox whether to offer Convert to ticket for the calling tenant.
//
// @Summary Whether the tenant can turn a WhatsApp message into a ticket
// @Tags WhatsApp inbox
// @Produce json
// @Success 200 {object} map[string]bool "available"
// @Security bearerAuth
// @Router /whatsapp/conversations/ticketing [get]
func (h *WhatsAppInboxHandler) TicketingStatus(w http.ResponseWriter, r *http.Request) {
	tenantID, ok := tenantUUID(r)
	if !ok {
		jsonError(w, http.StatusBadRequest, "tenant ID required")
		return
	}
	jsonResponse(w, http.StatusOK, map[string]bool{"available": h.ticketingAvailable(r, tenantID)})
}

type convertToTicketRequest struct {
	// MessageID is the inbound message to convert; empty takes the latest customer message.
	MessageID string `json:"message_id"`
}

type convertToTicketResponse struct {
	TicketID     string `json:"ticket_id"`
	TicketNumber string `json:"ticket_number"`
	Status       string `json:"status"`
	Created      bool   `json:"created"`
	URL          string `json:"url,omitempty"`
}

// ConvertToTicket opens a support ticket in ticketing-api for one customer message (or the
// conversation's latest one) and answers with its number and console link. Converting the same
// message again answers 200 with the same ticket; a new ticket answers 201.
//
// @Summary Open a support ticket from a WhatsApp message
// @Tags WhatsApp inbox
// @Accept json
// @Produce json
// @Param conversationId path string true "Conversation id"
// @Param request body convertToTicketRequest false "The message to convert; empty takes the latest customer message"
// @Success 200 {object} convertToTicketResponse "The message already had this ticket"
// @Success 201 {object} convertToTicketResponse
// @Failure 403 {object} map[string]any "The plan has no ticketing"
// @Failure 404 {object} map[string]any
// @Failure 422 {object} map[string]any
// @Failure 502 {object} map[string]any
// @Failure 503 {object} map[string]any
// @Security bearerAuth
// @Router /whatsapp/conversations/{conversationId}/ticket [post]
func (h *WhatsAppInboxHandler) ConvertToTicket(w http.ResponseWriter, r *http.Request) {
	tenantID, ok := tenantUUID(r)
	if !ok {
		jsonError(w, http.StatusBadRequest, "tenant ID required")
		return
	}
	convID, err := uuid.Parse(chi.URLParam(r, "conversationId"))
	if err != nil {
		jsonError(w, http.StatusBadRequest, "invalid conversation id")
		return
	}
	var req convertToTicketRequest
	if r.ContentLength != 0 {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
			jsonError(w, http.StatusBadRequest, "invalid request body")
			return
		}
	}
	messageID := uuid.Nil
	if s := strings.TrimSpace(req.MessageID); s != "" {
		if messageID, err = uuid.Parse(s); err != nil {
			jsonError(w, http.StatusBadRequest, "invalid message id")
			return
		}
	}
	if !h.ticketingAvailable(r, tenantID) {
		jsonResponse(w, http.StatusForbidden, map[string]string{
			"error":   "ticketing_unavailable",
			"message": "Support tickets are not part of this workspace's plan.",
		})
		return
	}

	ticket, err := h.service.ConvertToTicket(r.Context(), tenantID, convID, messageID)
	if err != nil {
		switch {
		case errors.Is(err, whatsappinbox.ErrNotFound):
			jsonError(w, http.StatusNotFound, "message not found")
		case errors.Is(err, whatsappinbox.ErrNotConvertible):
			jsonError(w, http.StatusUnprocessableEntity, err.Error())
		case errors.Is(err, ticketing.ErrDisabled):
			jsonError(w, http.StatusServiceUnavailable, "ticketing is not configured")
		default:
			h.log.Error("convert whatsapp message to ticket", zap.String("tenant_id", tenantID.String()),
				zap.String("conversation_id", convID.String()), zap.Error(err))
			jsonError(w, http.StatusBadGateway, "the ticket could not be opened, try again")
		}
		return
	}
	status := http.StatusOK
	if ticket.Created {
		status = http.StatusCreated
	}
	jsonResponse(w, status, convertToTicketResponse{
		TicketID:     ticket.ID,
		TicketNumber: ticket.TicketNumber,
		Status:       ticket.Status,
		Created:      ticket.Created,
		URL:          ticketing.TicketURL(h.ticketingConsole, h.service.TenantSlug(r.Context(), tenantID), ticket.ID),
	})
}
