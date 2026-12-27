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
	defaultIntro         = "Hello, and thank you for contacting Forever. We are happy to help you with your health, wellness and beauty products."
	defaultAskDailyLimit = 8
	heldTTL              = 24 * time.Hour
	maxHeld              = 10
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

// Business is one business the person can pick: who runs it, and the business name as Detail.
type Business struct {
	TenantID string `json:"tenant_id"`
	Name     string `json:"name"`
	Detail   string `json:"detail"`
}

// Answer is MarketFlow's reading of the message: the business meant, or the ones to offer. Named
// is true when those fit a name in the message, false when they only know the person's phone.
type Answer struct {
	TenantID string     `json:"tenant_id"`
	Name     string     `json:"name"`
	Matches  []Business `json:"matches"`
	Named    bool       `json:"named"`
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
	// Name is who the business signs as, "" when unknown.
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
		return a.handOver(ctx, ans, m)
	}
	return a.ask(ctx, cfg, ans, m)
}

// handOver files the chat with the business the person named, with everything they wrote before
// naming it.
func (a *Asker) handOver(ctx context.Context, ans Answer, m Inbound) error {
	id, err := uuid.Parse(ans.TenantID)
	if err != nil {
		a.Log.Warn("shared number: lookup answered an invalid business id", zap.String("tenant_id", ans.TenantID))
		return nil
	}
	for _, held := range a.Router.Held(ctx, m.From) {
		if held.MessageID == m.MessageID {
			continue
		}
		if err := a.Record(ctx, id, held); err != nil {
			return fmt.Errorf("record earlier message: %w", err)
		}
	}
	if err := a.Record(ctx, id, m); err != nil {
		return fmt.Errorf("record message: %w", err)
	}
	a.Router.Remember(ctx, m.From, ans.TenantID, "")
	a.Router.Forget(ctx, m.From)

	name := ans.Name
	if name == "" {
		name = a.Name(ctx, id)
	}
	body := "Thank you. You are now chatting with your Forever Business Owner. They will reply to you here."
	if name != "" {
		body = "Thank you. You are now chatting with *" + name + "*, your Forever Business Owner. They will reply to you here."
	}
	// The chat is already filed; a lost confirmation is not worth filing it twice.
	if err := a.Send(ctx, m.PhoneNumberID, m.From, body, nil); err != nil {
		a.Log.Warn("shared number: confirmation not sent", zap.Error(err))
	}
	return nil
}

// ask finds out who the person wants. It stops after a daily limit per person, so another
// automated number cannot keep the two talking.
func (a *Asker) ask(ctx context.Context, cfg Config, ans Answer, m Inbound) error {
	askedBefore := false
	for _, held := range a.Router.Held(ctx, m.From) {
		askedBefore = askedBefore || held.MessageID != m.MessageID
	}
	a.Router.Hold(ctx, m)
	limit := cfg.AskDailyLimit
	if limit <= 0 {
		limit = defaultAskDailyLimit
	}
	ok, err := a.Router.Allow(ctx, "ask:"+digits(m.From), 1, limit)
	if err != nil || !ok {
		return err
	}
	return a.Send(ctx, m.PhoneNumberID, m.From, question(cfg, ans, askedBefore), choices(ans.Matches))
}

// question is what to say when the message does not settle who the person wants: the greeting once,
// then an answer to what they typed.
func question(cfg Config, ans Answer, askedBefore bool) string {
	const again = "or type the full name if it is not listed."
	switch {
	case ans.Named && len(ans.Matches) == 1:
		return "Did you mean " + ans.Matches[0].Name + "? Tap below to confirm, " + again
	case ans.Named:
		return "We found more than one person with that name. Please choose below, " + again
	case askedBefore:
		return "Sorry, we could not match your message to a name. Please type the first and last name of the " +
			"person you want to talk to, for example Jane Wanjiku. Their FBO ID also works."
	}
	intro := strings.TrimSpace(cfg.Intro)
	if intro == "" {
		intro = defaultIntro
	}
	if len(ans.Matches) > 0 {
		return intro + "\n\nWho would you like to talk to? Please choose below, " + again
	}
	return intro + "\n\nWho would you like to talk to? Please type their full name and we will connect you."
}

// choices are the list rows for the businesses offered, nil when there are none.
func choices(matches []Business) map[string]any {
	if len(matches) == 0 {
		return nil
	}
	rows := make([]map[string]any, 0, len(matches))
	for _, b := range matches {
		detail := b.Detail
		if detail == "" {
			detail = b.Name
		}
		rows = append(rows, map[string]any{"id": "pool:" + b.TenantID, "title": b.Name, "description": detail})
	}
	return map[string]any{"interactive_list_rows": rows, "interactive_list_button": "Choose"}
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

// Hold keeps a message from a person who has not said who they want, for the business they pick.
func (r *Router) Hold(ctx context.Context, m Inbound) {
	for _, held := range r.Held(ctx, m.From) {
		if held.MessageID == m.MessageID {
			return // a retry of the same message
		}
	}
	b, err := json.Marshal(m)
	if err != nil {
		return
	}
	pipe := r.rdb.Pipeline()
	pipe.RPush(ctx, heldKey(m.From), b)
	pipe.LTrim(ctx, heldKey(m.From), 0, maxHeld-1) // the first ones say what they came for
	pipe.Expire(ctx, heldKey(m.From), heldTTL)
	_, _ = pipe.Exec(ctx)
}

// Held lists the messages kept for phone, oldest first.
func (r *Router) Held(ctx context.Context, phone string) []Inbound {
	raw, err := r.rdb.LRange(ctx, heldKey(phone), 0, -1).Result()
	if err != nil {
		return nil
	}
	out := make([]Inbound, 0, len(raw))
	for _, b := range raw {
		var m Inbound
		if json.Unmarshal([]byte(b), &m) == nil {
			out = append(out, m)
		}
	}
	return out
}

// Forget drops the held messages once they are filed.
func (r *Router) Forget(ctx context.Context, phone string) {
	_ = r.rdb.Del(ctx, heldKey(phone)).Err()
}

func heldKey(phone string) string { return "wa:pool:held:" + digits(phone) }
