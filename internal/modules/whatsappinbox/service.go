// Package whatsappinbox persists inbound WhatsApp messages (previously only logged, never stored —
// see webhooks.go's WhatsAppIncoming) and lets tenant staff reply, so a Meta Cloud API-registered
// number — which can't be used from the regular WhatsApp app once registered — actually has a
// usable inbox instead of vanishing into a log line.
package whatsappinbox

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Bengo-Hub/pagination"
	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"go.uber.org/zap"

	"github.com/bengobox/notifications-api/internal/config"
	"github.com/bengobox/notifications-api/internal/ent"
	"github.com/bengobox/notifications-api/internal/ent/devicetoken"
	"github.com/bengobox/notifications-api/internal/ent/predicate"
	entrole "github.com/bengobox/notifications-api/internal/ent/role"
	entuser "github.com/bengobox/notifications-api/internal/ent/user"
	"github.com/bengobox/notifications-api/internal/ent/whatsappconversation"
	"github.com/bengobox/notifications-api/internal/ent/whatsappmessage"
	"github.com/bengobox/notifications-api/internal/messaging"
	"github.com/bengobox/notifications-api/internal/modules/credits"
	"github.com/bengobox/notifications-api/internal/modules/identity"
	"github.com/bengobox/notifications-api/internal/providers"
	"github.com/bengobox/notifications-api/internal/providers/whatsapp"
	"github.com/bengobox/notifications-api/internal/platform/outletview"
)

// ReplyWindow is Meta's own rule, not ours: a business can only send free-form text within 24h of
// the customer's last inbound message; outside it Meta rejects the send outright.
const ReplyWindow = 24 * time.Hour

// ErrWindowClosed is returned by Reply when the 24h customer-service window has closed — checked
// server-side before ever calling Meta, since Meta would reject it anyway.
var ErrWindowClosed = errors.New("the 24h customer-service window has closed for this conversation")

// ErrNotFound is returned when a conversation doesn't exist or doesn't belong to the caller's tenant.
var ErrNotFound = errors.New("conversation not found")

// ErrNoCredits is returned by Reply when the tenant has no "Replies to customers" WhatsApp
// credits (or WhatsApp is not activated). The wrapped text says what to buy.
var ErrNoCredits = errors.New("no WhatsApp credits for replies to customers")

// ReplyCharger spends WhatsApp "Replies to customers" credits for a staff reply and refunds them
// when Meta refuses it (credits.Client).
type ReplyCharger interface {
	Consume(ctx context.Context, tenantID uuid.UUID, service string, units int64, key, description string, platformScope bool) (credits.Decision, error)
	Refund(ctx context.Context, tenantID uuid.UUID, service, consumeKey string) error
}

type Service struct {
	client      *ent.Client
	providerMgr *providers.Manager
	hub         *Hub
	nc          *nats.Conn
	eventsCfg   config.EventsConfig
	log         *zap.Logger
	charger     ReplyCharger
	tickets     TicketCreator
	sent        func(ctx context.Context, tenantID, phone, messageID string)
}

// WithSentHook is told of each staff reply that Meta accepted.
func (s *Service) WithSentHook(fn func(ctx context.Context, tenantID, phone, messageID string)) *Service {
	s.sent = fn
	return s
}

// WithCharger charges each staff reply one "Replies to customers" credit (owner, 12 November
// 2026: the lowest charge is KES 1 a message, replies included). Without it replies are free.
func (s *Service) WithCharger(c ReplyCharger) *Service {
	s.charger = c
	return s
}

func NewService(client *ent.Client, providerMgr *providers.Manager, hub *Hub, nc *nats.Conn, eventsCfg config.EventsConfig, log *zap.Logger) *Service {
	return &Service{client: client, providerMgr: providerMgr, hub: hub, nc: nc, eventsCfg: eventsCfg, log: log.Named("whatsapp-inbox")}
}

// inboxReplyRoles are the local roles that may answer customers (identity.PermWhatsAppInboxReply).
// Viewer is excluded: every synced user, riders and customers included, defaults to it.
func inboxReplyRoles() []string {
	var out []string
	for _, r := range []identity.Role{identity.RoleViewer, identity.RoleManager, identity.RoleAdmin, identity.RoleSuperAdmin} {
		for _, p := range identity.DefaultPermissions(r) {
			if p == identity.PermWhatsAppInboxReply {
				out = append(out, string(r))
				break
			}
		}
	}
	return out
}

// notifyStaff pushes a new-message alert to the devices of the tenant's inbox staff (users whose
// role can reply; no per-assignee targeting). Best-effort: a tenant with no registered staff
// devices, or push not configured, just means no push goes out; the message is already persisted
// and visible in the inbox regardless.
func (s *Service) notifyStaff(ctx context.Context, tenantID uuid.UUID, customerName, customerWaID, preview string) {
	if s.nc == nil {
		return
	}
	// Only staff who answer customers. Every app user registers devices here (riders, customers),
	// and a customer's name and message must never reach their phones.
	staff, err := s.client.User.Query().
		Where(entuser.TenantID(tenantID), entuser.HasRolesWith(entrole.IDIn(inboxReplyRoles()...))).
		IDs(ctx)
	if err != nil {
		s.log.Warn("whatsapp inbox: staff lookup failed", zap.Error(err))
		return
	}
	if len(staff) == 0 {
		return
	}
	tokens, err := s.client.DeviceToken.Query().
		Where(devicetoken.TenantID(tenantID), devicetoken.UserIDIn(staff...), devicetoken.IsActive(true)).
		All(ctx)
	if err != nil {
		s.log.Warn("whatsapp inbox: device token lookup failed", zap.Error(err))
		return
	}
	if len(tokens) == 0 {
		return
	}
	toks := make([]string, 0, len(tokens))
	for _, t := range tokens {
		toks = append(toks, t.Token)
	}
	msg := messaging.Message{
		TenantID:    tenantID.String(),
		Channel:     "push",
		TemplateID:  "whatsapp/new_message",
		SenderScope: messaging.SenderScopeTenant,
		Target:      messaging.TargetStaff,
		To:          messaging.NormalizeRecipients(toks, "push"),
		Data: map[string]any{
			"customer_name":  customerName,
			"customer_wa_id": customerWaID,
			"preview":        preview,
		},
		Metadata:  map[string]any{"push_title": "New WhatsApp message"},
		RequestID: uuid.New().String(),
		QueuedAt:  time.Now(),
	}
	if _, err := messaging.Publish(ctx, s.nc, s.eventsCfg, msg); err != nil {
		s.log.Warn("whatsapp inbox: push publish failed", zap.Error(err))
	}
}

// broadcast is nil-safe — the hub is optional so this package still works if it's never wired.
func (s *Service) broadcast(tenantID uuid.UUID, conversationID uuid.UUID) {
	if s.hub == nil {
		return
	}
	s.hub.BroadcastToTenant(tenantID, StreamMessage{
		Type:    "whatsapp_message",
		Payload: map[string]any{"conversation_id": conversationID.String()},
	})
}

// RecordInbound persists one inbound customer message, idempotent on waMessageID — Meta redelivers
// webhooks, this must never double-insert. Find-or-creates the owning conversation and advances
// both last_message_at and last_inbound_at (the latter is what the reply-window check reads).
func (s *Service) RecordInbound(ctx context.Context, tenantID uuid.UUID, phoneNumberID, waMessageID, fromWaID, msgType, body, contactName string) error {
	if waMessageID != "" {
		exists, err := s.client.WhatsAppMessage.Query().
			Where(whatsappmessage.WaMessageID(waMessageID)).
			Exist(ctx)
		if err != nil {
			return fmt.Errorf("check existing message: %w", err)
		}
		if exists {
			return nil // already recorded — redelivered webhook, not an error
		}
	}
	if body == "" {
		body = inboundPlaceholder(msgType)
	}

	conv, err := s.findOrCreateConversation(ctx, tenantID, phoneNumberID, fromWaID, contactName)
	if err != nil {
		return fmt.Errorf("find or create conversation: %w", err)
	}

	now := time.Now()
	preview := truncateRunes(body, 140)

	create := s.client.WhatsAppMessage.Create().
		SetConversationID(conv.ID).
		SetTenantID(tenantID).
		SetDirection(whatsappmessage.DirectionInbound).
		SetMessageType(msgType).
		SetBody(body)
	if waMessageID != "" {
		create = create.SetWaMessageID(waMessageID)
	}
	if _, err := create.Save(ctx); err != nil {
		return fmt.Errorf("save inbound message: %w", err)
	}

	update := conv.Update().
		SetLastMessageAt(now).
		SetLastInboundAt(now).
		SetLastMessagePreview(preview).
		AddUnreadCount(1)
	if contactName != "" && conv.CustomerName != contactName {
		update = update.SetCustomerName(contactName)
	}
	if _, err := update.Save(ctx); err != nil {
		return fmt.Errorf("update conversation: %w", err)
	}
	s.broadcast(tenantID, conv.ID)
	s.notifyStaff(ctx, tenantID, contactName, fromWaID, preview)
	return nil
}

// RecordStatusUpdate updates an outbound message's delivery status from Meta's status webhook.
// Best-effort: a status event for a message sent through the template/notification pipeline
// (not through this inbox) simply won't be found, which is expected, not an error. Meta does not
// promise ordered delivery of status webhooks, so a late "delivered" never replaces "read" (see
// statusAdvances). The open inbox is told so its ticks update live.
func (s *Service) RecordStatusUpdate(ctx context.Context, waMessageID, status string) error {
	if waMessageID == "" {
		return nil
	}
	msg, err := s.client.WhatsAppMessage.Query().
		Where(whatsappmessage.WaMessageID(waMessageID)).
		Only(ctx)
	if err != nil {
		return nil // not found (or not ours) — no-op, not an error
	}
	if !statusAdvances(msg.Status, status) {
		return nil
	}
	if _, err = msg.Update().SetStatus(status).Save(ctx); err != nil {
		return err
	}
	s.broadcast(msg.TenantID, msg.ConversationID)
	return nil
}

// statusRank orders Meta's outbound statuses. failed is final from any earlier state.
var statusRank = map[string]int{"queued": 1, "sent": 2, "delivered": 3, "read": 4, "failed": 5}

// statusAdvances reports whether next may replace current. Unknown statuses are stored as they
// come so a new Meta status is never dropped.
func statusAdvances(current, next string) bool {
	next = strings.ToLower(strings.TrimSpace(next))
	if next == "" || next == current {
		return false
	}
	cr, cok := statusRank[current]
	nr, nok := statusRank[next]
	if !cok || !nok {
		return true
	}
	if current == "failed" {
		return false
	}
	return nr > cr
}

func (s *Service) findOrCreateConversation(ctx context.Context, tenantID uuid.UUID, phoneNumberID, customerWaID, contactName string) (*ent.WhatsAppConversation, error) {
	conv, err := s.client.WhatsAppConversation.Query().
		Where(
			whatsappconversation.TenantID(tenantID),
			whatsappconversation.PhoneNumberID(phoneNumberID),
			whatsappconversation.CustomerWaID(customerWaID),
		).
		Only(ctx)
	if err == nil {
		return conv, nil
	}
	if !ent.IsNotFound(err) {
		return nil, err
	}
	create := s.client.WhatsAppConversation.Create().
		SetTenantID(tenantID).
		SetPhoneNumberID(phoneNumberID).
		SetCustomerWaID(customerWaID)
	if contactName != "" {
		create = create.SetCustomerName(contactName)
	}
	return create.Save(ctx)
}

// ListConversations returns a tenant's conversations, most recently active first. search, when
// set, matches the customer's name, phone number or last message (case-insensitive).
func (s *Service) ListConversations(ctx context.Context, tenantID uuid.UUID, search string, p pagination.Params) ([]*ent.WhatsAppConversation, int, error) {
	q := s.client.WhatsAppConversation.Query().
		Where(whatsappconversation.TenantID(tenantID)).
		Order(ent.Desc(whatsappconversation.FieldLastMessageAt))
	if term := strings.TrimSpace(truncateRunes(search, 100)); term != "" {
		or := []predicate.WhatsAppConversation{
			whatsappconversation.CustomerNameContainsFold(term),
			whatsappconversation.LastMessagePreviewContainsFold(term),
		}
		// Phone numbers are stored as bare digits; "+254 712" still finds 254712...
		if digits := NormalizeWaID(term); digits != "" {
			or = append(or, whatsappconversation.CustomerWaIDContains(digits))
		}
		q = q.Where(whatsappconversation.Or(or...))
	}

	total, err := q.Clone().Count(ctx)
	if err != nil {
		return nil, 0, err
	}
	data, err := q.Offset(p.Offset).Limit(p.Limit).All(ctx)
	if err != nil {
		return nil, 0, err
	}
	return data, total, nil
}

// ListMessages returns one conversation's messages, oldest first (thread reading order), scoped to
// tenantID — a conversation belonging to another tenant returns ErrNotFound, never its content.
func (s *Service) ListMessages(ctx context.Context, tenantID, conversationID uuid.UUID, p pagination.Params) ([]*ent.WhatsAppMessage, int, error) {
	if _, err := s.getOwnedConversation(ctx, tenantID, conversationID); err != nil {
		return nil, 0, err
	}
	q := s.client.WhatsAppMessage.Query().
		Where(whatsappmessage.ConversationID(conversationID)).
		Order(ent.Asc(whatsappmessage.FieldCreatedAt))

	total, err := q.Clone().Count(ctx)
	if err != nil {
		return nil, 0, err
	}
	data, err := q.Offset(p.Offset).Limit(p.Limit).All(ctx)
	if err != nil {
		return nil, 0, err
	}
	return data, total, nil
}

// GetConversation returns one conversation of the tenant, ErrNotFound for another tenant's.
func (s *Service) GetConversation(ctx context.Context, tenantID, conversationID uuid.UUID) (*ent.WhatsAppConversation, error) {
	return s.getOwnedConversation(ctx, tenantID, conversationID)
}

// ErrBadCursor is returned when a before cursor is not a message of the conversation.
var ErrBadCursor = errors.New("before is not a message of this conversation")

// MaxPageSize caps one page of messages.
const MaxPageSize = 100

// ListMessagesBefore returns up to limit messages older than the message before (the newest
// ones when before is uuid.Nil), in reading order (oldest first), and whether older ones remain.
// The order is (created_at, id) so two messages stored in the same instant never repeat or vanish
// between pages.
func (s *Service) ListMessagesBefore(ctx context.Context, tenantID, conversationID, before uuid.UUID, limit int) ([]*ent.WhatsAppMessage, bool, error) {
	if _, err := s.getOwnedConversation(ctx, tenantID, conversationID); err != nil {
		return nil, false, err
	}
	if limit <= 0 || limit > MaxPageSize {
		limit = MaxPageSize
	}
	q := s.client.WhatsAppMessage.Query().
		Where(whatsappmessage.ConversationID(conversationID), whatsappmessage.TenantID(tenantID))
	if before != uuid.Nil {
		cur, err := s.client.WhatsAppMessage.Query().
			Where(whatsappmessage.ID(before), whatsappmessage.ConversationID(conversationID), whatsappmessage.TenantID(tenantID)).
			Only(ctx)
		if err != nil {
			if ent.IsNotFound(err) {
				return nil, false, ErrBadCursor
			}
			return nil, false, err
		}
		q = q.Where(whatsappmessage.Or(
			whatsappmessage.CreatedAtLT(cur.CreatedAt),
			whatsappmessage.And(whatsappmessage.CreatedAt(cur.CreatedAt), whatsappmessage.IDLT(cur.ID)),
		))
	}
	rows, err := q.Order(ent.Desc(whatsappmessage.FieldCreatedAt), ent.Desc(whatsappmessage.FieldID)).
		Limit(limit + 1).
		All(ctx)
	if err != nil {
		return nil, false, err
	}
	hasMore := len(rows) > limit
	if hasMore {
		rows = rows[:limit]
	}
	for i, j := 0, len(rows)-1; i < j; i, j = i+1, j-1 {
		rows[i], rows[j] = rows[j], rows[i]
	}
	return rows, hasMore, nil
}

// MarkRead zeroes a conversation's unread counter and tells the tenant's open inboxes.
func (s *Service) MarkRead(ctx context.Context, tenantID, conversationID uuid.UUID) error {
	conv, err := s.getOwnedConversation(ctx, tenantID, conversationID)
	if err != nil {
		return err
	}
	if conv.UnreadCount == 0 {
		return nil
	}
	if _, err = conv.Update().SetUnreadCount(0).Save(ctx); err != nil {
		return err
	}
	s.broadcast(tenantID, conv.ID)
	return nil
}

// Reply sends a free-form staff reply through the tenant's own configured WhatsApp number and
// persists it. Enforces Meta's 24h window server-side before ever calling Meta — a UI-only check
// is not enough, since the API must remain correct for any other caller too.
func (s *Service) Reply(ctx context.Context, tenantID, conversationID, senderUserID uuid.UUID, body string) (*ent.WhatsAppMessage, error) {
	conv, err := s.getOwnedConversation(ctx, tenantID, conversationID)
	if err != nil {
		return nil, err
	}
	if conv.LastInboundAt == nil || time.Since(*conv.LastInboundAt) >= ReplyWindow {
		return nil, ErrWindowClosed
	}

	// A conversation on an outlet's number is answered from that number.
	outlet := outletview.OfNumber(ctx, s.client, conv.PhoneNumberID)
	ctx = providers.WithOutlet(ctx, providers.OutletScope{ID: outlet})
	prov, err := s.providerMgr.GetWhatsAppProvider(ctx, tenantID.String(), "meta_cloud")
	if err != nil {
		return nil, fmt.Errorf("resolve whatsapp provider: %w", err)
	}

	// One "Replies to customers" credit, taken before the send and given back if Meta refuses it.
	// A billing service that cannot answer holds the reply (never a free send).
	chargeKey := "inbox-reply:" + conv.ID.String() + ":" + uuid.NewString()
	charged := false
	if s.charger != nil {
		dec, cerr := s.charger.Consume(ctx, tenantID, credits.ServiceWhatsAppService, 1, chargeKey, "WhatsApp: inbox reply", false)
		if cerr != nil {
			return nil, fmt.Errorf("check whatsapp credits: %w", cerr)
		}
		if !dec.Allowed {
			return nil, fmt.Errorf("%w: %s", ErrNoCredits, credits.RefusalMessage(credits.ServiceWhatsAppService, dec.Reason))
		}
		charged = dec.Charged()
	}

	var waMessageID string
	if mc, ok := prov.(*whatsapp.MetaCloudProvider); ok {
		waMessageID, err = mc.SendTextMessage(ctx, conv.CustomerWaID, body)
	} else {
		err = prov.SendWhatsApp(ctx, "", []string{conv.CustomerWaID}, body, nil)
	}
	if err != nil {
		if charged {
			rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			if rerr := s.charger.Refund(rctx, tenantID, credits.ServiceWhatsAppService, chargeKey); rerr != nil {
				s.log.Error("whatsapp reply refund failed; support must reconcile", zap.String("key", chargeKey), zap.Error(rerr))
			}
			cancel()
		}
		return nil, fmt.Errorf("send reply: %w", err)
	}

	if s.sent != nil {
		s.sent(ctx, tenantID.String(), conv.CustomerWaID, waMessageID)
	}

	create := s.client.WhatsAppMessage.Create().
		SetConversationID(conv.ID).
		SetTenantID(tenantID).
		SetDirection(whatsappmessage.DirectionOutbound).
		SetBody(body).
		SetStatus("sent").
		SetSentByUserID(senderUserID)
	if waMessageID != "" {
		create = create.SetWaMessageID(waMessageID)
	}
	msg, err := create.Save(ctx)
	if err != nil {
		return nil, fmt.Errorf("save outbound message: %w", err)
	}

	// WhatsApp inbox replies send directly through the provider (not the standard
	// messaging.Publish -> worker dispatch pipeline, since a reply must go out synchronously
	// within the request), so cmd/worker's recordDeliveryLog never sees them — without this, the
	// Monitoring page's stats/channel-distribution would never reflect real WhatsApp traffic no
	// matter how much inbox activity occurs. Best-effort: a logging failure must never fail the
	// reply itself, the message already sent successfully.
	logMeta := map[string]any{}
	if outlet != "" {
		logMeta[outletview.Key] = outlet
	}
	if _, dlErr := s.client.DeliveryLog.Create().
		SetMetadata(logMeta).
		SetTenantID(tenantID.String()).
		SetTemplateID("whatsapp/inbox_reply").
		SetChannel("whatsapp").
		SetRecipient(conv.CustomerWaID).
		SetStatus("sent").
		Save(ctx); dlErr != nil {
		s.log.Warn("failed to record delivery log for whatsapp reply", zap.Error(dlErr))
	}

	preview := truncateRunes(body, 140)
	if _, err := conv.Update().SetLastMessageAt(time.Now()).SetLastMessagePreview(preview).Save(ctx); err != nil {
		s.log.Warn("failed to update conversation after reply", zap.Error(err))
	}
	s.broadcast(tenantID, conv.ID)
	return msg, nil
}

func (s *Service) getOwnedConversation(ctx context.Context, tenantID, conversationID uuid.UUID) (*ent.WhatsAppConversation, error) {
	conv, err := s.client.WhatsAppConversation.Query().
		Where(
			whatsappconversation.ID(conversationID),
			whatsappconversation.TenantID(tenantID),
		).
		Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return conv, nil
}

// NormalizeWaID strips a leading "+" and any formatting — Meta's webhook payload already sends
// bare digits for `from`, but this guards any caller that passes a human-typed number instead.
func NormalizeWaID(raw string) string {
	var b strings.Builder
	for _, r := range raw {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}
