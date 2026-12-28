// Package wapool is the WhatsApp number that several businesses share (Forever business owners,
// owner decision of 26 December 2026). Each business pays for its own sends; a reply goes back to
// the business whose message was replied to, else the last one that wrote to that person.
package wapool

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

// ConfigKey is the platform ServiceConfig row holding the shared number as JSON.
const ConfigKey = "whatsapp.shared_pool"

// routeTTL is how long a sent message still routes its reply.
const routeTTL = 90 * 24 * time.Hour

// Config names the shared number and which businesses may use it.
type Config struct {
	PhoneNumberID string   `json:"phone_number_id"`
	WABAID        string   `json:"waba_id"`
	UseCases      []string `json:"use_cases"`
	// DailyCap is the most messages one business may send from the number in a day; 0 is no cap.
	DailyCap int64 `json:"daily_cap"`
	// Intro is the general text an unknown sender gets; "" uses the default.
	Intro string `json:"intro,omitempty"`
	// AskDailyLimit is how often one unknown person is asked in a day; 0 uses the default.
	AskDailyLimit int64 `json:"ask_daily_limit,omitempty"`
	// TurnAfter is how many messages without a name are answered with a question before the person
	// goes to the next business in turn; 0 uses the default.
	TurnAfter int `json:"turn_after,omitempty"`
	// NoticeDailyLimit is how many waiting people a business without WhatsApp credits is told
	// about in a day; 0 uses the default.
	NoticeDailyLimit int64 `json:"notice_daily_limit,omitempty"`
}

// OptOutTenant is the sender a STOP on the shared number is recorded under, so it holds for every
// business on the number.
var OptOutTenant = uuid.NewSHA1(uuid.NameSpaceURL, []byte(ConfigKey))

// ParseConfig reads the stored JSON; ok is false when it names no number or no members.
func ParseConfig(raw string) (Config, bool) {
	var c Config
	if json.Unmarshal([]byte(raw), &c) != nil || c.PhoneNumberID == "" || len(c.UseCases) == 0 {
		return Config{}, false
	}
	return c, true
}

// Member reports whether a business of this use case shares the number.
func (c Config) Member(useCase string) bool {
	for _, u := range c.UseCases {
		if useCase != "" && strings.EqualFold(u, useCase) {
			return true
		}
	}
	return false
}

// Router remembers who wrote to whom from the shared number.
type Router struct{ rdb redis.UniversalClient }

// NewRouter returns a router; a nil client remembers nothing.
func NewRouter(rdb redis.UniversalClient) *Router { return &Router{rdb: rdb} }

// Remember records that tenantID sent messageID to phone. messageID may be empty, for a business
// the person picked in the chat.
func (r *Router) Remember(ctx context.Context, phone, tenantID, messageID string) {
	p := digits(phone)
	if r == nil || r.rdb == nil || p == "" || tenantID == "" {
		return
	}
	pipe := r.rdb.Pipeline()
	pipe.Set(ctx, lastKey(p), tenantID, routeTTL)
	if messageID != "" {
		pipe.Set(ctx, messageKey(p, messageID), tenantID, routeTTL)
	}
	_, _ = pipe.Exec(ctx) // a lost route only means the person is asked which business they mean
}

// Resolve is the business an incoming message from phone belongs to, "" when unknown. replyTo is
// the id of the message they replied to, when they did; sure is true when that message was the
// business's own, false when this is only the business they were last in a chat with.
func (r *Router) Resolve(ctx context.Context, phone, replyTo string) (tenantID string, sure bool) {
	p := digits(phone)
	if r == nil || r.rdb == nil || p == "" {
		return "", false
	}
	if replyTo != "" {
		if id, err := r.rdb.Get(ctx, messageKey(p, replyTo)).Result(); err == nil {
			return id, true
		}
	}
	id, _ := r.rdb.Get(ctx, lastKey(p)).Result()
	return id, false
}

// AllowNotice reports whether a business may be told now that phone is waiting for an answer: once
// a day for each person, and about at most limit people a day.
func (r *Router) AllowNotice(ctx context.Context, tenantID, phone string, limit int64) (bool, error) {
	if r == nil || r.rdb == nil {
		return false, errors.New("shared number notices: no store")
	}
	if limit <= 0 {
		limit = defaultNoticeDailyLimit
	}
	key := noticeKey(tenantID)
	pipe := r.rdb.Pipeline()
	added := pipe.SAdd(ctx, key, digits(phone))
	people := pipe.SCard(ctx, key)
	pipe.Expire(ctx, key, 48*time.Hour)
	if _, err := pipe.Exec(ctx); err != nil {
		return false, err
	}
	return added.Val() == 1 && people.Val() <= limit, nil
}

// ForgetNotice undoes AllowNotice for a notice that could not be sent.
func (r *Router) ForgetNotice(ctx context.Context, tenantID, phone string) {
	if r != nil && r.rdb != nil {
		_ = r.rdb.SRem(ctx, noticeKey(tenantID), digits(phone)).Err()
	}
}

func noticeKey(tenantID string) string {
	return "wa:pool:notice:" + tenantID + ":" + time.Now().UTC().Format("20060102")
}

// Allow counts units against the business's daily cap and reports whether they fit. A counter
// that cannot be reached holds the send, so a fault never lifts the cap.
func (r *Router) Allow(ctx context.Context, tenantID string, units, limit int64) (bool, error) {
	if limit <= 0 {
		return true, nil
	}
	if r == nil || r.rdb == nil {
		return false, errors.New("shared number cap: no counter store")
	}
	key := "wa:pool:day:" + tenantID + ":" + time.Now().UTC().Format("20060102")
	pipe := r.rdb.Pipeline()
	n := pipe.IncrBy(ctx, key, units)
	pipe.Expire(ctx, key, 48*time.Hour)
	if _, err := pipe.Exec(ctx); err != nil {
		return false, err
	}
	return n.Val() <= limit, nil
}

// Keys carry the phone, so one person's message id never routes another person's chat.
func lastKey(phone string) string        { return "wa:pool:last:" + phone }
func messageKey(phone, id string) string { return "wa:pool:msg:" + phone + ":" + id }

func digits(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsDigit(r) {
			return r
		}
		return -1
	}, s)
}
