package credits

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"

	events "github.com/Bengo-Hub/shared-events"
	"github.com/Bengo-Hub/shared-events/balancealert"

	"github.com/bengobox/notifications-api/internal/messaging"
)

// A message to a customer that stops for lack of SMS or WhatsApp credits is told to the business,
// with the link to buy them (owner, 1 January 2027: greetings to 429 customers of three businesses
// were not sent that night and nobody was told). It is the central billing.balance.low alert at
// level empty with PayloadRefused set, so the one balance alert consumer sends the email.
//
// Codes have their own notice (cmd/worker/code_not_sent.go), and a person who writes to a business
// without credits has theirs (customer_waiting).

// PayloadRefused is the payload field that carries the refusal reason.
const PayloadRefused = "refused"

const (
	// refusedEvery is how often a business that used up its credits is reminded while messages stop.
	refusedEvery = 7 * 24 * time.Hour
	// refusedNeverBought is for a business that never bought any: it may not want the channel.
	refusedNeverBought = 90 * 24 * time.Hour
)

// RefusedNotice raises the alert, once per business, channel and period across all replicas.
type RefusedNotice struct {
	rdb     redis.UniversalClient
	publish func(ctx context.Context, evt *events.Event) error
	log     *zap.Logger
	now     func() time.Time
}

// NewRefusedNotice builds the notice. Without Redis or NATS it stays silent, since it could not
// keep to one notice.
func NewRefusedNotice(nc *nats.Conn, rdb redis.UniversalClient, log *zap.Logger) *RefusedNotice {
	n := &RefusedNotice{rdb: rdb, log: log, now: time.Now}
	if nc != nil {
		n.publish = func(ctx context.Context, evt *events.Event) error {
			data, err := evt.ToJSON()
			if err != nil {
				return err
			}
			js, err := nc.JetStream()
			if err != nil {
				return err
			}
			msg := nats.NewMsg(balancealert.Subject)
			msg.Data = data
			msg.Header.Set("event-id", evt.ID.String())
			_, err = js.PublishMsg(msg, nats.Context(ctx))
			return err
		}
	}
	return n
}

// TellWith makes the client raise n for every customer message it is told was refused.
func (c *Client) TellWith(n *RefusedNotice) { c.refused = n }

// Refused reports a message that is not sent because its sender may not pay for it. It never
// fails the caller.
func (c *Client) Refused(ctx context.Context, tenantID uuid.UUID, service, reason string, msg messaging.Message) {
	if c == nil || c.refused == nil || !toldToBusiness(service, reason, msg.Target) {
		return
	}
	c.refused.tell(ctx, tenantID, service, reason)
}

// QuietRefused holds the notice back after the business has just been told its balance is empty.
func (c *Client) QuietRefused(ctx context.Context, tenantID uuid.UUID, service string) {
	if c == nil || c.refused == nil || c.refused.rdb == nil || refusedChannel(service) == "" {
		return
	}
	_ = c.refused.rdb.Set(ctx, refusedKey(tenantID, service), "1", refusedEvery).Err()
}

// toldToBusiness is whether a refusal is worth a notice: a message for a customer, stopped by
// something the business fixes by buying credits.
func toldToBusiness(service, reason, target string) bool {
	if refusedChannel(service) == "" || service == ServiceWhatsAppAuthentication {
		return false
	}
	if target != "" && target != messaging.TargetCustomer {
		return false
	}
	return reason == ReasonInsufficient || reason == ReasonServiceNotActivated
}

// refusedChannel names the channel in plain words. The WhatsApp kinds fill each other, so they
// count as one.
func refusedChannel(service string) string {
	if service == ServiceSMS {
		return "SMS"
	}
	if _, ok := whatsAppCategoryByService(service); ok || service == ServiceWhatsApp {
		return "WhatsApp"
	}
	return ""
}

func refusedKey(tenantID uuid.UUID, service string) string {
	return "notifications:refused-no-credits:" + tenantID.String() + ":" + refusedChannel(service)
}

func (n *RefusedNotice) tell(ctx context.Context, tenantID uuid.UUID, service, reason string) {
	if n.rdb == nil || n.publish == nil {
		return
	}
	// The message is refused whatever happens here, so a cancelled request must not lose the notice.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()

	every := refusedEvery
	if reason == ReasonServiceNotActivated {
		every = refusedNeverBought
	}
	key := refusedKey(tenantID, service)
	log := n.log.With(zap.String("tenant_id", tenantID.String()), zap.String("service", service), zap.String("reason", reason))
	first, err := n.rdb.SetNX(ctx, key, "1", every).Result()
	if err != nil {
		log.Warn("no credits notice: the business is told at the next refusal", zap.Error(err))
		return
	}
	if !first {
		return
	}
	resource := ServiceWhatsApp
	if service == ServiceSMS {
		resource = ServiceSMS
	}
	evt, err := balancealert.Alert{
		Scope: balancealert.ScopeTenant, TenantID: tenantID.String(),
		Resource: resource, ResourceLabel: refusedChannel(service) + " credits",
		Level: balancealert.LevelEmpty, Period: n.now().UTC().Format("2006-01-02"),
	}.Event()
	if err == nil {
		evt.Payload[PayloadRefused] = reason
		err = n.publish(ctx, evt)
	}
	if err != nil {
		n.rdb.Del(ctx, key)
		log.Warn("no credits notice not raised: the business is told at the next refusal", zap.Error(err))
		return
	}
	log.Info("no credits notice raised")
}
