package wapool

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"
)

// Defaults for the platform settings the asker reads.
const (
	defaultIntro = "Hello. This number is shared by independent Forever Business Owners. " +
		"Forever Living Products makes aloe vera based health, wellness and beauty products."
	defaultAskDailyLimit = 5
	firstMessageTTL      = 24 * time.Hour
	claimTTL             = 24 * time.Hour
)

// Inbound is a message on the shared number that belongs to no business yet.
type Inbound struct {
	PhoneNumberID string `json:"phone_number_id"`
	MessageID     string `json:"wa_message_id"`
	From          string `json:"from"`
	Type          string `json:"type"`
	Text          string `json:"text"`
	ReplyID       string `json:"reply_id,omitempty"`
	ContactName   string `json:"contact_name"`
}

// Business is one business the person can pick.
type Business struct {
	TenantID string `json:"tenant_id"`
	Name     string `json:"name"`
}

// Answer is MarketFlow's reading of the message: the business meant, or the ones to offer.
type Answer struct {
	TenantID string     `json:"tenant_id"`
	Matches  []Business `json:"matches"`
}

// Asker asks an unknown sender which business they mean and hands the chat to it.
type Asker struct {
	Router *Router
	Config func(ctx context.Context) (Config, bool)
	Lookup func(ctx context.Context, phone, text, replyID string) (Answer, error)
	// Send sends from the shared number; metadata carries the list rows.
	Send func(ctx context.Context, phoneNumberID, to, body string, metadata map[string]any) error
	// Record files a message in the business's inbox. It is a no-op for a message already filed.
	Record func(ctx context.Context, tenantID uuid.UUID, m Inbound) error
	// Name is the business's display name, "" when unknown.
	Name func(ctx context.Context, tenantID uuid.UUID) string
	Log  *zap.Logger
}

// Handle deals with one message. An error means it is worth trying again.
func (a *Asker) Handle(ctx context.Context, m Inbound) (err error) {
	if m.From == "" || m.MessageID == "" || strings.TrimSpace(m.Text) == "" {
		return nil
	}
	cfg, ok := a.Config(ctx)
	if !ok || cfg.PhoneNumberID != m.PhoneNumberID {
		return nil
	}
	first, err := a.Router.Claim(ctx, m.MessageID)
	if err != nil || !first {
		return err
	}
	defer func() {
		if err != nil {
			a.Router.Unclaim(context.WithoutCancel(ctx), m.MessageID)
		}
	}()

	ans, err := a.Lookup(ctx, m.From, m.Text, m.ReplyID)
	if err != nil {
		return fmt.Errorf("look up business: %w", err)
	}
	if ans.TenantID != "" {
		return a.handOver(ctx, ans.TenantID, m)
	}
	return a.ask(ctx, cfg, ans.Matches, m)
}

// handOver files the chat with the business the person named, their first question included.
func (a *Asker) handOver(ctx context.Context, tenantID string, m Inbound) error {
	id, err := uuid.Parse(tenantID)
	if err != nil {
		a.Log.Warn("shared number: lookup answered an invalid business id", zap.String("tenant_id", tenantID))
		return nil
	}
	if first, ok := a.Router.First(ctx, m.From); ok && first.MessageID != m.MessageID {
		if err := a.Record(ctx, id, first); err != nil {
			return fmt.Errorf("record first message: %w", err)
		}
	}
	if err := a.Record(ctx, id, m); err != nil {
		return fmt.Errorf("record message: %w", err)
	}
	a.Router.Remember(ctx, m.From, tenantID, "")
	a.Router.Forget(ctx, m.From)

	name := a.Name(ctx, id)
	if name == "" {
		name = "the business owner"
	}
	// The chat is already filed; a lost confirmation is not worth filing it twice.
	if err := a.Send(ctx, m.PhoneNumberID, m.From, "Thank you. You are now chatting with "+name+". They will reply to you here.", nil); err != nil {
		a.Log.Warn("shared number: confirmation not sent", zap.Error(err))
	}
	return nil
}

// ask sends the general introduction with the likely businesses to choose from. It stops after a
// daily limit per person, so another automated number cannot keep the two talking.
func (a *Asker) ask(ctx context.Context, cfg Config, matches []Business, m Inbound) error {
	a.Router.KeepFirst(ctx, m)
	limit := cfg.AskDailyLimit
	if limit <= 0 {
		limit = defaultAskDailyLimit
	}
	ok, err := a.Router.Allow(ctx, "ask:"+digits(m.From), 1, limit)
	if err != nil || !ok {
		return err
	}
	intro := strings.TrimSpace(cfg.Intro)
	if intro == "" {
		intro = defaultIntro
	}
	if len(matches) == 0 {
		return a.Send(ctx, m.PhoneNumberID, m.From,
			intro+"\n\nWho are you contacting? Please type their business name or FBO ID.", nil)
	}
	rows := make([]map[string]any, 0, len(matches))
	for _, b := range matches {
		rows = append(rows, map[string]any{"id": "pool:" + b.TenantID, "title": b.Name, "description": b.Name})
	}
	return a.Send(ctx, m.PhoneNumberID, m.From,
		intro+"\n\nWho are you contacting? Choose below, or type their business name or FBO ID if they are not listed.",
		map[string]any{"interactive_list_rows": rows, "interactive_list_button": "Choose"})
}

// ParseInbound reads the pool_inbound event.
func ParseInbound(data []byte) (Inbound, error) {
	var ev struct {
		Payload Inbound `json:"payload"`
	}
	if err := json.Unmarshal(data, &ev); err != nil {
		return Inbound{}, err
	}
	return ev.Payload, nil
}

// Claim marks a message as being handled; false means it already was.
func (r *Router) Claim(ctx context.Context, messageID string) (bool, error) {
	return r.rdb.SetNX(ctx, "wa:pool:ask:"+messageID, 1, claimTTL).Result()
}

// Unclaim lets a failed message be tried again.
func (r *Router) Unclaim(ctx context.Context, messageID string) {
	_ = r.rdb.Del(ctx, "wa:pool:ask:"+messageID).Err()
}

// KeepFirst holds the person's first unanswered message for the business they pick.
func (r *Router) KeepFirst(ctx context.Context, m Inbound) {
	if b, err := json.Marshal(m); err == nil {
		_ = r.rdb.SetNX(ctx, firstKey(m.From), b, firstMessageTTL).Err()
	}
}

// First is the message KeepFirst held for phone.
func (r *Router) First(ctx context.Context, phone string) (Inbound, bool) {
	var m Inbound
	b, err := r.rdb.Get(ctx, firstKey(phone)).Bytes()
	if err != nil || json.Unmarshal(b, &m) != nil {
		return Inbound{}, false
	}
	return m, true
}

// Forget drops the held message once it is filed.
func (r *Router) Forget(ctx context.Context, phone string) {
	_ = r.rdb.Del(ctx, firstKey(phone)).Err()
}

func firstKey(phone string) string { return "wa:pool:first:" + digits(phone) }
