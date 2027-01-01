package credits

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	events "github.com/Bengo-Hub/shared-events"
	"github.com/alicebob/miniredis/v2"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"

	"github.com/bengobox/notifications-api/internal/messaging"
)

// refusedFixture is a client whose notices land in told; fail makes the next publish fail.
func refusedFixture(t *testing.T, c *Client) (told *[]*events.Event, mr *miniredis.Miniredis, fail *bool) {
	t.Helper()
	mr = miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	told, fail = &[]*events.Event{}, new(bool)
	n := NewRefusedNotice(nil, rdb, zap.NewNop())
	n.publish = func(_ context.Context, e *events.Event) error {
		if *fail {
			return errors.New("bus down")
		}
		*told = append(*told, e)
		return nil
	}
	c.TellWith(n)
	return told, mr, fail
}

func TestRefusedMessagesAreToldToTheBusinessOnce(t *testing.T) {
	c := New(nil, "k")
	told, mr, fail := refusedFixture(t, c)
	ctx, shop := context.Background(), uuid.New()
	customer := messaging.Message{Channel: "whatsapp", Target: messaging.TargetCustomer}

	*fail = true
	c.Refused(ctx, shop, ServiceWhatsAppMarketing, ReasonInsufficient, customer)
	*fail = false
	c.Refused(ctx, shop, ServiceWhatsAppMarketing, ReasonInsufficient, customer)
	c.Refused(ctx, shop, ServiceWhatsAppUtility, ReasonInsufficient, messaging.Message{Channel: "whatsapp"})
	if len(*told) != 1 {
		t.Fatalf("one notice for all WhatsApp kinds, kept after a failed publish: %d", len(*told))
	}
	e := (*told)[0]
	raw, _ := json.Marshal(e.Payload)
	if e.Subject() != "billing.balance.low" || e.TenantID != shop || e.Payload["resource"] != "whatsapp" ||
		e.Payload["level"] != "empty" || e.Payload[PayloadRefused] != ReasonInsufficient {
		t.Fatalf("event %s %s", e.Subject(), raw)
	}
	c.Refused(ctx, shop, ServiceSMS, ReasonServiceNotActivated, messaging.Message{Channel: "sms"})
	if len(*told) != 2 || (*told)[1].Payload["resource"] != "sms" {
		t.Fatalf("SMS is told on its own: %d", len(*told))
	}

	mr.FastForward(8 * 24 * time.Hour)
	c.Refused(ctx, shop, ServiceWhatsAppUtility, ReasonInsufficient, customer)
	c.Refused(ctx, shop, ServiceSMS, ReasonServiceNotActivated, customer)
	if len(*told) != 3 || (*told)[2].Payload["resource"] != "whatsapp" {
		t.Fatalf("weekly when used up, not when never bought: %d", len(*told))
	}
}

func TestRefusedMessagesThatAreNotTold(t *testing.T) {
	c := New(nil, "k")
	told, _, _ := refusedFixture(t, c)
	ctx, shop := context.Background(), uuid.New()
	for name, m := range map[string]struct{ service, reason, target string }{
		"a code has its own notice":      {ServiceWhatsAppAuthentication, ReasonInsufficient, messaging.TargetCustomer},
		"the owner's own copy":           {ServiceWhatsAppUtility, ReasonInsufficient, messaging.TargetTenantAdmin},
		"a staff copy":                   {ServiceSMS, ReasonInsufficient, messaging.TargetStaff},
		"no subscription is not credits": {ServiceWhatsAppUtility, ReasonNoSubscription, messaging.TargetCustomer},
		"an unpaid invoice":              {ServiceSMS, ReasonOverageCap, messaging.TargetCustomer},
		"email is free":                  {"", ReasonInsufficient, messaging.TargetCustomer},
	} {
		c.Refused(ctx, shop, m.service, m.reason, messaging.Message{Target: m.target})
		if len(*told) != 0 {
			t.Fatalf("%s: told", name)
		}
	}
	// The balance alert has just said the credits are used up.
	c.QuietRefused(ctx, shop, ServiceWhatsAppService)
	c.Refused(ctx, shop, ServiceWhatsAppUtility, ReasonInsufficient, messaging.Message{})
	if len(*told) != 0 {
		t.Fatal("told twice in a row")
	}
	// A client without the notice, and no client at all, stay silent.
	New(nil, "k").Refused(ctx, shop, ServiceSMS, ReasonInsufficient, messaging.Message{})
	(*Client)(nil).QuietRefused(ctx, shop, ServiceSMS)
}

// The gate tells on a cached answer too: a staff copy may have been the first to ask.
func TestSendGateTellsTheBusinessFromTheCachedAnswer(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"allowed":false,"reason":"insufficient_credits"}`))
	})
	told, _, _ := refusedFixture(t, c)
	shop := uuid.New()
	g := NewSendGate(c, func(context.Context, string) (uuid.UUID, bool) { return shop, true }, time.Minute, zap.NewNop())
	ctx := context.Background()
	if g.Blocked(ctx, messaging.Message{Channel: "sms", Target: messaging.TargetStaff}) == "" || len(*told) != 0 {
		t.Fatal("a staff copy is blocked without a notice")
	}
	if g.Blocked(ctx, messaging.Message{Channel: "sms", Target: messaging.TargetCustomer}) == "" || len(*told) != 1 {
		t.Fatalf("the customer's message is told: %d", len(*told))
	}
}
