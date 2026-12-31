package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/textproto"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"go.uber.org/zap"

	"github.com/bengobox/notifications-api/internal/config"
	"github.com/bengobox/notifications-api/internal/messaging"
	"github.com/bengobox/notifications-api/internal/modules/broadcasts"
)

type putAside struct {
	msgs []*nats.Msg
	err  error
}

func (p *putAside) PublishMsg(m *nats.Msg, _ ...nats.PubOpt) (*nats.PubAck, error) {
	if p.err != nil {
		return nil, p.err
	}
	p.msgs = append(p.msgs, m)
	return &nats.PubAck{}, nil
}

type settled struct {
	acked  int
	delays []time.Duration
}

func (s *settled) Ack(...nats.AckOpt) error { s.acked++; return nil }
func (s *settled) NakWithDelay(d time.Duration, _ ...nats.AckOpt) error {
	s.delays = append(s.delays, d)
	return nil
}

var (
	refusedForNow  = fmt.Errorf("smtp rcpt to: %w", &textproto.Error{Code: 452, Msg: "4.4.5 Rate limit exceeded, try again later."})
	refusedForGood = fmt.Errorf("smtp rcpt to: %w", &textproto.Error{Code: 550, Msg: "5.1.1 no such user"})
)

func testLater(js laterPublisher, sent *[]messaging.Message, at time.Time) *laterMail {
	return &laterMail{
		js: js, waits: []time.Duration{10 * time.Minute, 30 * time.Minute}, codeWaits: []time.Duration{time.Minute},
		publish: func(_ context.Context, m messaging.Message) error { *sent = append(*sent, m); return nil },
		log:     zap.NewNop(), now: func() time.Time { return at },
	}
}

func notice() messaging.Message {
	return messaging.Message{Channel: "email", TemplateID: "auth/legal_updated", To: []string{"a@b.test"},
		RequestID: "r1", IdempotencyKey: "k1", Metadata: map[string]any{"subject": "Hello"}}
}

func TestAMailRefusedForNowIsTriedAgainUntilItsTriesAreUsed(t *testing.T) {
	at := time.Date(2027, 1, 4, 9, 0, 0, 0, time.UTC)
	js := &putAside{}
	var sent []messaging.Message
	l := testLater(js, &sent, at)

	msg := notice()
	for try, least := range []time.Duration{10 * time.Minute, 30 * time.Minute} {
		wait, ok := l.hold(context.Background(), msg, refusedForNow)
		if !ok || wait < least || wait > least+least/4 {
			t.Fatalf("try %d: wait %s, held %v", try+1, wait, ok)
		}
		held := js.msgs[len(js.msgs)-1]
		if held.Subject != laterSubject {
			t.Fatalf("subject %s", held.Subject)
		}

		// Before it is due it goes back to the server for the time that is left.
		var early settled
		l.now = func() time.Time { return at.Add(wait - 2*time.Minute) }
		l.bringBack(context.Background(), &early, held.Header.Get(laterDueKey), held.Data)
		if early.acked != 0 || len(early.delays) != 1 || early.delays[0] <= time.Minute || early.delays[0] > 2*time.Minute || len(sent) != try {
			t.Fatalf("try %d brought back too early: %+v, sent %d", try+1, early, len(sent))
		}

		var due settled
		l.now = func() time.Time { return at.Add(wait) }
		l.bringBack(context.Background(), &due, held.Header.Get(laterDueKey), held.Data)
		if due.acked != 1 || len(sent) != try+1 {
			t.Fatalf("try %d not queued again: %+v, sent %d", try+1, due, len(sent))
		}
		msg = sent[try]
		l.now = func() time.Time { return at }
	}
	if sent[0].IdempotencyKey == "k1" || sent[0].IdempotencyKey == sent[1].IdempotencyKey {
		t.Errorf("the stream would drop a repeat: %q, %q", sent[0].IdempotencyKey, sent[1].IdempotencyKey)
	}
	if sent[1].Metadata["subject"] != "Hello" || sent[1].To[0] != "a@b.test" || sent[1].RequestID != "r1" {
		t.Errorf("mail changed on the way: %+v", sent[1])
	}
	if _, ok := l.hold(context.Background(), msg, refusedForNow); ok {
		t.Error("a mail with no tries left must fail for good")
	}
}

func TestMailsThatMustNotWait(t *testing.T) {
	js := &putAside{}
	var sent []messaging.Message
	l := testLater(js, &sent, time.Now())

	if _, ok := l.hold(context.Background(), notice(), refusedForGood); ok {
		t.Error("a final refusal was put aside")
	}
	if _, ok := l.hold(context.Background(), notice(), errors.New("template broken")); ok {
		t.Error("an error of our own was put aside")
	}
	sms := notice()
	sms.Channel = "sms"
	if _, ok := l.hold(context.Background(), sms, refusedForNow); ok {
		t.Error("an SMS was put aside")
	}
	cast := notice()
	cast.Metadata[broadcasts.MetaRecipientID] = uuid.NewString()
	if _, ok := l.hold(context.Background(), cast, refusedForNow); ok {
		t.Error("a broadcast keeps its own tries")
	}
	if len(js.msgs) != 0 {
		t.Errorf("%d mails put aside", len(js.msgs))
	}

	js.err = errors.New("no stream")
	if _, ok := l.hold(context.Background(), notice(), refusedForNow); ok {
		t.Error("a mail that could not be put aside must count as failed")
	}
	var none *laterMail
	if _, ok := none.hold(context.Background(), notice(), refusedForNow); ok {
		t.Error("without the queue nothing can wait")
	}
}

func TestACodeIsNotSentLate(t *testing.T) {
	js := &putAside{}
	var sent []messaging.Message
	l := testLater(js, &sent, time.Now())
	code := notice()
	code.TemplateID = "auth/otp_verification"
	wait, ok := l.hold(context.Background(), code, refusedForNow)
	if !ok || wait > 2*time.Minute {
		t.Fatalf("wait %s, held %v", wait, ok)
	}
	code.Metadata[metaMailTries] = 1
	if _, ok := l.hold(context.Background(), code, refusedForNow); ok {
		t.Error("a code was put aside after its minutes")
	}
}

func TestANoticeToEveryoneIsSpread(t *testing.T) {
	at := time.Date(2027, 1, 4, 9, 0, 0, 0, time.UTC)
	js := &putAside{}
	var sent []messaging.Message
	l := testLater(js, &sent, at)
	late := 0
	for range 200 {
		if err := l.spread(context.Background(), notice(), time.Hour); err != nil {
			t.Fatal(err)
		}
		m := js.msgs[len(js.msgs)-1]
		due, err := time.Parse(time.RFC3339, m.Header.Get(laterDueKey))
		if err != nil || due.Before(at) || due.After(at.Add(time.Hour)) {
			t.Fatalf("due %v, %v", due, err)
		}
		if due.After(at.Add(30 * time.Minute)) {
			late++
		}
		if m.Header.Get(nats.MsgIdHdr) == "" {
			t.Fatal("a repeated fan-out would mail twice")
		}
	}
	if len(sent) != 0 || late < 50 || late > 150 {
		t.Errorf("%d sent at once, %d of 200 in the second half hour", len(sent), late)
	}
	// None of its tries is used up by the wait.
	var due settled
	l.now = func() time.Time { return at.Add(time.Hour) }
	l.bringBack(context.Background(), &due, js.msgs[0].Header.Get(laterDueKey), js.msgs[0].Data)
	if len(sent) != 1 || mailTries(sent[0]) != 0 {
		t.Fatalf("sent %d, tries used %v", len(sent), sent)
	}
	if err := l.spread(context.Background(), notice(), 0); err != nil || len(sent) != 2 {
		t.Errorf("without a spread it goes out at once: %v, sent %d", err, len(sent))
	}
}

// Against a real NATS server (MF_TEST_NATS_URL): a mail put aside comes back once, when it is due.
func TestWaitingMailThroughNATS(t *testing.T) {
	url := os.Getenv("MF_TEST_NATS_URL")
	if url == "" {
		t.Skip("MF_TEST_NATS_URL not set")
	}
	nc, err := nats.Connect(url)
	if err != nil {
		t.Fatal(err)
	}
	defer nc.Close()
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	events := config.EventsConfig{StreamName: "later_test", Subject: "later_test.events"}
	_ = js.DeleteStream(events.StreamName)
	if _, err := js.AddStream(&nats.StreamConfig{Name: events.StreamName, Subjects: []string{events.Subject}}); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = js.DeleteStream(events.StreamName) }()

	l := newLaterMail(js, nc, events, []time.Duration{2 * time.Second}, nil, zap.NewNop())
	if err := ensureLaterSubject(js, events.StreamName); err != nil {
		t.Fatal(err)
	}
	if err := ensureLaterSubject(js, events.StreamName); err != nil {
		t.Fatalf("second start: %v", err)
	}
	if _, err := l.subscribe(context.Background(), js); err != nil {
		t.Fatal(err)
	}
	var back atomic.Int32
	var tries atomic.Int32
	if _, err := js.Subscribe(events.Subject, func(m *nats.Msg) {
		var msg messaging.Message
		_ = json.Unmarshal(m.Data, &msg)
		tries.Store(int32(mailTries(msg)))
		back.Add(1)
	}); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if _, ok := l.hold(context.Background(), notice(), refusedForNow); !ok {
		t.Fatal("not put aside")
	}
	time.Sleep(time.Second)
	if back.Load() != 0 {
		t.Fatal("came back before it was due")
	}
	for back.Load() == 0 && time.Since(start) < 10*time.Second {
		time.Sleep(50 * time.Millisecond)
	}
	time.Sleep(time.Second)
	if back.Load() != 1 || tries.Load() != 1 {
		t.Fatalf("came back %d times with %d tries counted", back.Load(), tries.Load())
	}
	info, err := js.ConsumerInfo(events.StreamName, laterDurable)
	if err != nil || info.NumAckPending != 0 || info.NumPending != 0 {
		t.Fatalf("left over: %+v %v", info, err)
	}
}
