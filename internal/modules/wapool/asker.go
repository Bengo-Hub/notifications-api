package wapool

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/bengobox/notifications-api/internal/modules/occasions"
)

// Defaults for the platform settings the asker reads.
const (
	defaultIntro         = "Hello, and thank you for contacting Forever Living Products East Africa. We are happy to help you with your health, wellness and beauty products."
	defaultAskDailyLimit = 8
	// defaultNoticeDailyLimit is how many waiting people a business is told about in a day.
	defaultNoticeDailyLimit = 5
	heldTTL                 = 24 * time.Hour
	maxHeld                 = 10
	claimTTL                = 24 * time.Hour
)

// pickPrefix starts the id of a list row that names a business.
const pickPrefix = "pool:"

// Inbound is a message on the shared number, before it is filed with a business.
type Inbound struct {
	PhoneNumberID string `json:"phone_number_id"`
	MessageID     string `json:"wa_message_id"`
	From          string `json:"from"`
	Type          string `json:"type"`
	Text          string `json:"text"`
	ReplyID       string `json:"reply_id,omitempty"`
	ContactName   string `json:"contact_name"`
	// TenantID is the business the person is in a chat with, "" when there is none. Sure means
	// they replied to one of its messages, so it is not open to question.
	TenantID string `json:"tenant_id,omitempty"`
	Sure     bool   `json:"sure,omitempty"`
	// ConnectedAs is the name the person was just told they are chatting with, "" in a chat
	// already going. It is set for Filed only.
	ConnectedAs string `json:"-"`
}

// tapped reports whether m is a row picked from one of our own questions.
func (m Inbound) tapped() bool { return strings.HasPrefix(m.ReplyID, pickPrefix) }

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
	// Anyone is true when the person asks for whichever business can help.
	Anyone bool `json:"anyone"`
}

// Asker files each message on the shared number with the business it is for: the one the person is
// in a chat with, the one they ask for by name, or the one they pick when asked.
type Asker struct {
	Router *Router
	Config func(ctx context.Context) (Config, bool)
	// Lookup reads who the message names. With m.TenantID set it answers only when the person is
	// calling for somebody else.
	Lookup func(ctx context.Context, m Inbound) (Answer, error)
	// Send sends from the shared number; metadata carries the list rows.
	Send func(ctx context.Context, phoneNumberID, to, body string, metadata map[string]any) error
	// Record files a message in the business's inbox. It is a no-op for a message already filed.
	Record func(ctx context.Context, tenantID uuid.UUID, m Inbound) error
	// CanReply reports whether the business has the credits to answer.
	CanReply func(ctx context.Context, tenantID uuid.UUID) bool
	// HasOwnNumber reports whether the business linked a WhatsApp number of its own. It answers
	// there, not here.
	HasOwnNumber func(ctx context.Context, tenantID uuid.UUID) bool
	// OwnNumber asks Meta for that number, in digits, "" when it cannot be read.
	OwnNumber func(ctx context.Context, tenantID uuid.UUID) string
	// Ready lists the businesses on the shared number that hold credits to answer with.
	Ready func(ctx context.Context, cfg Config) ([]uuid.UUID, error)
	// Filed hands on what the person wrote, once it is in the inbox: to be answered, or, without
	// credits, to tell the business that somebody is waiting.
	Filed func(ctx context.Context, tenantID uuid.UUID, m Inbound, canReply bool)
	// Name is who the business signs as, "" when unknown.
	Name func(ctx context.Context, tenantID uuid.UUID) string
	Log  *zap.Logger
}

// Handle deals with one message. An error means it is worth trying again.
func (a *Asker) Handle(ctx context.Context, m Inbound) (err error) {
	if m.From == "" || m.MessageID == "" {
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

	current, _ := uuid.Parse(m.TenantID) // uuid.Nil: in no chat yet
	if current != uuid.Nil && m.Sure {
		return a.stay(ctx, current, m)
	}
	question := m
	if len(a.Router.Held(ctx, m.From)) > 0 {
		question.TenantID = "" // they were just asked who they want, so a name alone is an answer
	}
	ans, err := a.Lookup(ctx, question)
	if err != nil && current != uuid.Nil {
		a.Log.Warn("shared number: names not read, the chat stays where it is", zap.Error(err))
		return a.stay(ctx, current, m)
	}
	if err != nil {
		return fmt.Errorf("look up business: %w", err)
	}
	picked, _ := uuid.Parse(ans.TenantID)
	switch {
	case picked != uuid.Nil && picked != current:
		return a.handOver(ctx, picked, ans.Name, m)
	case current == uuid.Nil:
		return a.ask(ctx, cfg, ans, m)
	case picked == uuid.Nil && ans.Named && len(ans.Matches) > 0:
		return a.offer(ctx, cfg, current, ans, m)
	}
	return a.stay(ctx, current, m)
}

// stay files the message with the business the person is already in a chat with.
func (a *Asker) stay(ctx context.Context, id uuid.UUID, m Inbound) error {
	if m.tapped() && m.ReplyID != pickAnyone && len(a.Router.Held(ctx, m.From)) == 0 {
		return nil // "stay in this chat", with nothing waiting to be filed
	}
	said, err := a.file(ctx, id, m)
	if err != nil {
		return err
	}
	if a.HasOwnNumber(ctx, id) {
		a.pointToOwnNumber(ctx, id, "", m, false)
		return nil
	}
	a.Filed(ctx, id, said, a.CanReply(ctx, id))
	return nil
}

// pointToOwnNumber sends the person to the number of the business they want. Their message is in
// its inbox already, so a send that fails is only logged. In a chat already going (asked is
// false) they are told once a day.
func (a *Asker) pointToOwnNumber(ctx context.Context, id uuid.UUID, name string, m Inbound, asked bool) {
	first, err := a.Router.Allow(ctx, "moved:"+id.String()+":"+digits(m.From), 1, 1)
	if !asked && (err != nil || !first) {
		return
	}
	if name == "" {
		name = a.Name(ctx, id)
	}
	body := connected(name, false)
	if number := a.OwnNumber(ctx, id); number != "" {
		body = "Thank you. We have passed your message to " + titled(name) +
			". To chat with them directly, tap https://wa.me/" + number + changeHint
	}
	if err := a.Send(ctx, m.PhoneNumberID, m.From, body, nil); err != nil {
		a.Log.Warn("shared number: the business's own number not sent", zap.Error(err))
	}
}

// file puts the message in the business's inbox, after everything the person wrote before it was
// clear who they wanted. It returns all of that as one message, so it gets one answer; a tapped
// name counts only when there is nothing else.
func (a *Asker) file(ctx context.Context, id uuid.UUID, m Inbound) (Inbound, error) {
	var texts []string
	said := m
	for _, held := range a.Router.Held(ctx, m.From) {
		if held.MessageID == m.MessageID {
			continue
		}
		if err := a.Record(ctx, id, held); err != nil {
			return m, fmt.Errorf("record earlier message: %w", err)
		}
		if t := strings.TrimSpace(held.Text); t != "" {
			texts, said = append(texts, t), held
		}
	}
	if err := a.Record(ctx, id, m); err != nil {
		return m, fmt.Errorf("record message: %w", err)
	}
	a.Router.Forget(ctx, m.From)
	if t := strings.TrimSpace(m.Text); t != "" && (len(texts) == 0 || !m.tapped()) {
		texts, said = append(texts, t), m
	}
	said.Text = strings.Join(texts, "\n")
	return said, nil
}

// handOver moves the chat to the business the person asked for and tells them who they have.
func (a *Asker) handOver(ctx context.Context, id uuid.UUID, name string, m Inbound) error {
	said, err := a.file(ctx, id, m)
	if err != nil {
		return err
	}
	a.Router.Remember(ctx, m.From, id.String(), "")
	if a.HasOwnNumber(ctx, id) {
		a.pointToOwnNumber(ctx, id, name, m, true)
		return nil
	}
	if name == "" {
		name = a.Name(ctx, id)
	}
	canReply := a.CanReply(ctx, id)
	// The chat is already filed; a lost confirmation is not worth filing it twice.
	if err := a.Send(ctx, m.PhoneNumberID, m.From, connected(name, canReply), nil); err != nil {
		a.Log.Warn("shared number: confirmation not sent", zap.Error(err))
	} else {
		said.ConnectedAs = name
	}
	a.Filed(ctx, id, said, canReply)
	return nil
}

// connected tells the person who their chat is with now. A business that cannot answer yet is not
// said to be chatting.
func connected(name string, canReply bool) string {
	if !canReply {
		return "Thank you. We have passed your message to " + titled(name) + ". They will reply to you here as soon as they can." + changeHint
	}
	return "Thank you. You are now chatting with " + titled(name) + ". Ask anything here and they will reply to you." + changeHint
}

// changeHint says how to reach somebody else.
const changeHint = "\n\nTo talk to someone else, type Hello and their full name."

// titled is a business owner's name with their title, the title alone when the name is unknown.
func titled(name string) string {
	if name == "" {
		return occasions.FBOTitle
	}
	return "*" + name + "*, " + occasions.FBOTitle
}

// offer asks a person who is already in a chat whether they want somebody else. The message waits
// for the answer: whoever they choose gets it, and anything else they type keeps the chat as it is.
func (a *Asker) offer(ctx context.Context, cfg Config, current uuid.UUID, ans Answer, m Inbound) error {
	ok, err := a.mayAsk(ctx, cfg, m.From)
	if err != nil {
		return err
	}
	if !ok {
		return a.stay(ctx, current, m)
	}
	a.Router.Hold(ctx, m)
	name := a.Name(ctx, current)
	if name == "" {
		name = "this chat"
	}
	body := "Would you like to talk to " + ans.Matches[0].Name + "?"
	if len(ans.Matches) > 1 {
		body = "We found more than one person with that name."
	}
	body += " Please choose below, or keep typing to stay with " + name + "."
	rows := append(slices.Clone(ans.Matches), Business{TenantID: current.String(), Name: name, Detail: "Stay in this chat"})
	return a.Send(ctx, m.PhoneNumberID, m.From, body, choices(rows))
}

// mayAsk counts one question to the person. There is a daily limit, so another automated number
// cannot keep the two talking.
func (a *Asker) mayAsk(ctx context.Context, cfg Config, phone string) (bool, error) {
	limit := cfg.AskDailyLimit
	if limit <= 0 {
		limit = defaultAskDailyLimit
	}
	return a.Router.Allow(ctx, "ask:"+digits(phone), 1, limit)
}

// ask finds out who a person in no chat yet wants. One who wants nobody in particular goes to the
// next business in turn; while none can answer, they are asked for a name like everybody else.
func (a *Asker) ask(ctx context.Context, cfg Config, ans Answer, m Inbound) error {
	before := 0
	for _, held := range a.Router.Held(ctx, m.From) {
		if held.MessageID != m.MessageID {
			before++
		}
	}
	ready, err := a.Ready(ctx, cfg)
	if err != nil {
		a.Log.Warn("shared number: businesses with credits not read, asking for a name", zap.Error(err))
	}
	if len(ready) > 0 && wantsAnyone(cfg, ans, m, before) {
		id, err := a.takeTurn(ctx, ready, ans.Matches, m)
		if err != nil {
			return fmt.Errorf("take turn: %w", err)
		}
		if id != uuid.Nil {
			return a.handOver(ctx, id, "", m)
		}
		ready = nil // none of them can answer after all
	}
	a.Router.Hold(ctx, m)
	ok, err := a.mayAsk(ctx, cfg, m.From)
	if err != nil || !ok {
		return err
	}
	rows, anyone := ans.Matches, len(ready) > 0 && !ans.Named
	if anyone {
		rows = append(slices.Clone(rows), anyoneRow)
	}
	return a.Send(ctx, m.PhoneNumberID, m.From, question(cfg, ans, before > 0, anyone), choices(rows))
}

// question is what to say when the message does not settle who the person wants: the greeting once,
// then an answer to what they typed. anyone is true when anyoneRow is among the choices.
func question(cfg Config, ans Answer, askedBefore, anyone bool) string {
	const again = "or type the full name if it is not listed."
	nobody := ""
	if anyone {
		nobody = " If you have nobody in mind, tap below and we will connect you to someone who can help."
	}
	switch {
	case ans.Named && len(ans.Matches) == 1:
		return "Did you mean " + ans.Matches[0].Name + "? Tap below to confirm, " + again
	case ans.Named:
		return "We found more than one person with that name. Please choose below, " + again
	case askedBefore:
		return "Sorry, we could not match your message to a name. Please type the first and last name of the " +
			"person you want to talk to, for example Jane Wanjiku. Their FBO ID also works." + nobody
	}
	intro := strings.TrimSpace(cfg.Intro)
	if intro == "" {
		intro = defaultIntro
	}
	if len(ans.Matches) > 0 {
		return intro + "\n\nWho would you like to talk to? Please choose below, " + again
	}
	return intro + "\n\nWho would you like to talk to? Please type their full name and we will connect you." + nobody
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
		rows = append(rows, map[string]any{"id": pickPrefix + b.TenantID, "title": b.Name, "description": detail})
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
