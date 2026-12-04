// Package channelhealth tells subscriptions-api when a paid channel's platform provider works or
// keeps failing, so the channel's credits switch follows the provider (owner, 2026-12-05: SMS comes
// back on by itself once its provider works, and goes off again when it keeps failing).
//
// Only a passing test send from Platform, Providers reports a channel healthy; ordinary sends never
// switch a channel on (a platform OTP that gets through says nothing about tenant SMS being ready).
// A run of failed sends in a row reports it unhealthy. subscriptions-api consumes the event
// (credits SubscribeChannelHealth) and sets its platform switch; an admin can still change it.
package channelhealth

import (
	"strings"
	"sync"

	eventslib "github.com/Bengo-Hub/shared-events"
	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"go.uber.org/zap"
)

// Subject is the event subscriptions-api listens to.
const Subject = "notifications.channel.health"

// FailureRun is how many failed sends in a row switch a channel off.
const FailureRun = 10

// switchable are the channels whose credits switch follows its provider.
var switchable = map[string]bool{"sms": true}

// Publisher sends the event; nil is a no-op so callers without NATS need no checks.
type Publisher func(channel string, healthy bool, reason string)

// NATS publishes on core NATS (best-effort: a lost event only leaves the switch as it was).
func NATS(nc *nats.Conn, log *zap.Logger) Publisher {
	if nc == nil {
		return nil
	}
	return func(channel string, healthy bool, reason string) {
		ev := eventslib.NewEvent(Subject, "notification", uuid.New(), uuid.Nil, map[string]any{
			"channel": channel, "healthy": healthy, "reason": reason,
		})
		data, err := ev.ToJSON()
		if err == nil {
			err = nc.Publish(Subject, data)
		}
		if err != nil && log != nil {
			log.Warn("channel health not published", zap.String("channel", channel), zap.Error(err))
		}
	}
}

// Tracker counts failed sends in a row per channel and reports a channel unhealthy once, when a
// run reaches FailureRun; a send that gets through starts the count again.
type Tracker struct {
	mu       sync.Mutex
	run      map[string]int
	reported map[string]bool
	publish  Publisher
}

// NewTracker reports through publish.
func NewTracker(publish Publisher) *Tracker {
	return &Tracker{run: map[string]int{}, reported: map[string]bool{}, publish: publish}
}

// Sent records a send that went through.
func (t *Tracker) Sent(channel string) {
	channel = strings.ToLower(channel)
	if t == nil || !switchable[channel] {
		return
	}
	t.mu.Lock()
	t.run[channel], t.reported[channel] = 0, false
	t.mu.Unlock()
}

// Failed records a send the provider could not deliver.
func (t *Tracker) Failed(channel, reason string) {
	channel = strings.ToLower(channel)
	if t == nil || !switchable[channel] {
		return
	}
	t.mu.Lock()
	t.run[channel]++
	fire := t.run[channel] >= FailureRun && !t.reported[channel]
	if fire {
		t.reported[channel] = true
	}
	t.mu.Unlock()
	if fire && t.publish != nil {
		t.publish(channel, false, reason)
	}
}

// TestPassed reports a channel healthy after a passing test send of its platform provider.
func TestPassed(publish Publisher, channel string) {
	channel = strings.ToLower(channel)
	if publish != nil && switchable[channel] {
		publish(channel, true, "test send passed")
	}
}
