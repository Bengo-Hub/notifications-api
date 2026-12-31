package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"go.uber.org/zap"

	"github.com/bengobox/notifications-api/internal/config"
	"github.com/bengobox/notifications-api/internal/messaging"
	"github.com/bengobox/notifications-api/internal/modules/broadcasts"
	"github.com/bengobox/notifications-api/internal/providers/email"
)

// An email the mail server turns down for now, or cannot take because it is restarting, waits here
// and is sent again later. RFC 5321 section 4.5.4.1: mail that cannot be transmitted immediately
// MUST be queued and periodically retried, the sender MUST wait before it tries again, and the waits
// MUST be configurable. Until 31 December 2026 such a mail was dropped after one try, and 94 of 196
// policy notices were lost that way.
//
// A final refusal (5yz) is still never repeated: that would only deepen a provider's block.
//
// A waiting mail is a message on laterSubject in the notifications stream, with the time it is due in
// a header. It is handed back to the server until then, so a restart of the worker loses nothing.
// When it is due it goes through the normal queue again, with every check (opt-outs, preferences)
// made afresh.
const (
	laterSubject = "notifications.later.email"
	laterDurable = "notifications-email-later"
	laterDueKey  = "Due"
	// metaMailTries counts the tries a mail already had, on its metadata.
	metaMailTries = "mail_tries"
	laterPutBack  = 30 * time.Second
	// laterMaxWaiting is how many mails may wait at once without holding up the ones behind them.
	laterMaxWaiting = 20000
)

// laterPublisher is the part of JetStream a mail is put aside with.
type laterPublisher interface {
	PublishMsg(m *nats.Msg, opts ...nats.PubOpt) (*nats.PubAck, error)
}

// laterMail puts mails aside and brings them back.
type laterMail struct {
	js laterPublisher
	// waits are the pauses before the second, third ... try; when they are used up the mail has
	// failed. codeWaits are for mails with a sign-in code, which is worthless after a few minutes.
	waits, codeWaits []time.Duration
	publish          func(ctx context.Context, msg messaging.Message) error
	log              *zap.Logger
	now              func() time.Time
}

func newLaterMail(js laterPublisher, nc *nats.Conn, events config.EventsConfig, waits, codeWaits []time.Duration, log *zap.Logger) *laterMail {
	return &laterMail{
		js: js, waits: waits, codeWaits: codeWaits, log: log, now: time.Now,
		publish: func(ctx context.Context, msg messaging.Message) error {
			_, err := messaging.Publish(ctx, nc, events, msg)
			return err
		},
	}
}

// subscribe brings waiting mails back on every worker pod; each mail goes to one of them.
func (l *laterMail) subscribe(ctx context.Context, js nats.JetStreamContext) (*nats.Subscription, error) {
	return js.QueueSubscribe(laterSubject, laterDurable, func(m *nats.Msg) {
		l.bringBack(ctx, m, m.Header.Get(laterDueKey), m.Data)
	}, nats.Durable(laterDurable), nats.ManualAck(), nats.AckWait(30*time.Second), nats.MaxAckPending(laterMaxWaiting))
}

// start prepares the stream and the subscription, trying again while NATS settles.
func (l *laterMail) start(ctx context.Context, js nats.JetStreamContext, stream string) {
	subscribeWithRetry(ctx, js, l.log, "waiting emails", true, func() (*nats.Subscription, error) {
		if err := ensureLaterSubject(js, stream); err != nil {
			return nil, err
		}
		return l.subscribe(ctx, js)
	})
}

// hold puts a mail aside for its next try and reports how long it waits. ok is false when the mail
// must not be tried again: a final refusal, no tries left, another channel, or a broadcast, which
// keeps its own list of tries (broadcasts.RecordOutcome).
func (l *laterMail) hold(ctx context.Context, msg messaging.Message, reason error) (wait time.Duration, ok bool) {
	if l == nil || !strings.EqualFold(msg.Channel, "email") || !email.TryLater(reason) {
		return 0, false
	}
	if id, _ := msg.Metadata[broadcasts.MetaRecipientID].(string); id != "" {
		return 0, false
	}
	tries := mailTries(msg)
	waits := l.waits
	if carriesCode(msg.TemplateID) {
		waits = l.codeWaits
	}
	if tries >= len(waits) {
		return 0, false
	}
	wait = waits[tries]
	// Up to a quarter more, so mails refused together do not come back together.
	wait += time.Duration(rand.Int64N(int64(wait/4) + 1))

	meta := make(map[string]any, len(msg.Metadata)+1)
	maps.Copy(meta, msg.Metadata)
	meta[metaMailTries] = tries + 1
	msg.Metadata = meta
	if err := l.putAside(ctx, msg, wait); err != nil {
		l.log.Error("email could not be put aside", zap.String("request_id", msg.RequestID), zap.Error(err))
		return 0, false
	}
	return wait, true
}

// spread queues one of many emails that go out together (a legal notice to every user) at a moment of
// its own within the given time. The worker sends emails one after another, so 196 notices at once
// held up every sign-in code behind them for a quarter of an hour (31 December 2026).
func (l *laterMail) spread(ctx context.Context, msg messaging.Message, within time.Duration) error {
	if within < time.Second {
		return l.publish(ctx, msg)
	}
	return l.putAside(ctx, msg, time.Duration(rand.Int64N(int64(within))))
}

func (l *laterMail) putAside(ctx context.Context, msg messaging.Message, wait time.Duration) error {
	data, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	header := nats.Header{laterDueKey: []string{l.now().Add(wait).UTC().Format(time.RFC3339)}}
	if id := messaging.MsgID(msg); id != "" {
		header.Set(nats.MsgIdHdr, "later-"+id) // the stream drops a repeat, as in the normal queue
	}
	_, err = l.js.PublishMsg(&nats.Msg{Subject: laterSubject, Header: header, Data: data}, nats.Context(ctx))
	return err
}

// laterMessage is the part of *nats.Msg that settles a waiting mail.
type laterMessage interface {
	NakWithDelay(delay time.Duration, opts ...nats.AckOpt) error
	Ack(opts ...nats.AckOpt) error
}

// bringBack sends a waiting mail through the normal queue once it is due, and hands it back to the
// server until then.
func (l *laterMail) bringBack(ctx context.Context, m laterMessage, due string, data []byte) {
	if at, err := time.Parse(time.RFC3339, due); err == nil {
		if left := at.Sub(l.now()); left > 0 {
			_ = m.NakWithDelay(left)
			return
		}
	}
	var msg messaging.Message
	if err := json.Unmarshal(data, &msg); err != nil {
		l.log.Error("waiting email is not readable, dropping", zap.Error(err))
		_ = m.Ack()
		return
	}
	// A key of its own: the stream would take the same key for a repeat of the first try. The same
	// waiting mail brought back twice keeps one key, so it is still sent once.
	if msg.IdempotencyKey == "" {
		msg.IdempotencyKey = msg.RequestID
	}
	if msg.IdempotencyKey != "" {
		msg.IdempotencyKey = fmt.Sprintf("%s-try%d", msg.IdempotencyKey, mailTries(msg)+1)
	}
	if err := l.publish(ctx, msg); err != nil {
		l.log.Warn("waiting email could not be queued again, trying later", zap.String("request_id", msg.RequestID), zap.Error(err))
		_ = m.NakWithDelay(laterPutBack)
		return
	}
	_ = m.Ack()
}

// mailTries is how many tries a mail already had. A number read back from JSON is a float64.
func mailTries(msg messaging.Message) int {
	switch n := msg.Metadata[metaMailTries].(type) {
	case float64:
		return int(n)
	case int:
		return n
	}
	return 0
}

// carriesCode reports a mail whose code or link runs out within minutes.
func carriesCode(templateID string) bool {
	t := strings.ToLower(templateID)
	return strings.Contains(t, "otp") || strings.Contains(t, "password_reset") || strings.Contains(t, "verif")
}

// ensureLaterSubject makes the stream keep laterSubject. In production the stream already takes every
// notifications subject; a new one is created with the queue's own subject only.
func ensureLaterSubject(js nats.JetStreamManager, stream string) error {
	info, err := js.StreamInfo(stream)
	if err != nil {
		return err
	}
	for _, s := range info.Config.Subjects {
		if s == laterSubject || s == ">" {
			return nil
		}
		if head, wide := strings.CutSuffix(s, ">"); wide && strings.HasPrefix(laterSubject, head) {
			return nil
		}
	}
	next := info.Config
	next.Subjects = append(append([]string(nil), next.Subjects...), laterSubject)
	_, err = js.UpdateStream(&next)
	return err
}
