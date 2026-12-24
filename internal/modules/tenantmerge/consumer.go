package tenantmerge

import (
	"context"
	"errors"
	"time"

	eventslib "github.com/Bengo-Hub/shared-events"
	"github.com/nats-io/nats.go"
	"go.uber.org/zap"
)

// RequestedSubject is auth-api's request to each service to run its step of a tenant merge.
const RequestedSubject = "auth.tenant.merge.requested"

// durable is both the durable and the queue name, one per service as auth's contract asks.
const durable = "notifications-tenant-merge"

// Consumer limits: a step that keeps failing is answered failed on its last delivery, so auth
// shows it within minutes instead of waiting out its step timeout.
const (
	maxDeliver    = 5
	handleTimeout = 2 * time.Minute
)

// handler is Service, as the consumer uses it.
type handler interface {
	Handle(ctx context.Context, req Request) (Result, error)
	Fail(ctx context.Context, req Request, reason string) error
}

// Consumer runs this service's merge step when auth asks.
type Consumer struct {
	log   *zap.Logger
	steps handler
}

func NewConsumer(log *zap.Logger, steps handler) *Consumer {
	return &Consumer{log: log.Named("tenant-merge.consumer"), steps: steps}
}

// Subscribe starts the durable queue subscription on auth's stream and returns at once.
func (c *Consumer) Subscribe(ctx context.Context, js nats.JetStreamContext) {
	eventslib.SubscribeQueueWithRebind(c.log, js, "auth", RequestedSubject, durable,
		func(msg *nats.Msg) {
			hctx, cancel := context.WithTimeout(ctx, handleTimeout)
			err := c.handle(hctx, msg.Data, deliveries(msg))
			cancel()
			if err != nil {
				c.log.Warn("merge step will be retried", zap.Error(err))
				_ = msg.NakWithDelay(15 * time.Second)
				return
			}
			_ = msg.Ack()
		},
		nats.Durable(durable),
		nats.AckExplicit(),
		nats.DeliverNew(),
		nats.MaxDeliver(maxDeliver),
		nats.AckWait(handleTimeout+30*time.Second),
		nats.ManualAck(),
	)
	c.log.Info("tenant merge consumer started", zap.String("subject", RequestedSubject))
}

func deliveries(msg *nats.Msg) int {
	if md, err := msg.Metadata(); err == nil && md.NumDelivered > 0 {
		return int(md.NumDelivered)
	}
	return 1
}

// handle returns an error only for a failure worth retrying. A reason the platform owner must act
// on, or a last delivery that still failed, is answered as failed.
func (c *Consumer) handle(ctx context.Context, data []byte, delivery int) error {
	req, err := ParseRequest(data)
	if err != nil {
		c.log.Warn("dropping a malformed merge request", zap.Error(err))
		return nil
	}
	res, err := c.steps.Handle(ctx, req)
	switch {
	case err == nil:
		if !res.Skipped {
			c.log.Info("merge step done", zap.String("merge_id", req.MergeID.String()),
				zap.Int("rows", res.Rows), zap.Bool("already", res.Already))
		}
		return nil
	case errors.Is(err, ErrCannotMerge) || delivery >= maxDeliver:
		if ferr := c.steps.Fail(ctx, req, err.Error()); ferr != nil {
			return ferr
		}
		c.log.Warn("merge step failed", zap.String("merge_id", req.MergeID.String()), zap.Error(err))
		return nil
	default:
		return err
	}
}
