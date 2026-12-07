package main

import (
	"math/rand/v2"
	"time"

	"go.uber.org/zap"
)

// Hadia events are retried with spaced, growing delays (never an immediate redelivery loop). The
// hadia and hadia_secret durables stop at MaxDeliver(3), so the third failure is the last: it is
// logged as given up and left to the server to drop.
const (
	hadiaRetryBase  = 5 * time.Second
	hadiaRetryCap   = 60 * time.Second
	hadiaMaxDeliver = 3
)

// hadiaRetryDelay is base * 2^(delivered-1) plus up to a second of jitter, capped.
func hadiaRetryDelay(delivered uint64) time.Duration {
	if delivered < 1 {
		delivered = 1
	}
	d := hadiaRetryBase << (delivered - 1)
	if d > hadiaRetryCap || d <= 0 {
		d = hadiaRetryCap
	}
	return d + time.Duration(rand.Int64N(int64(time.Second)))
}

// nakHadia asks for a delayed redelivery, or logs the give-up on the last delivery.
func nakHadia(m retryMsg, logg *zap.Logger, eventType string) {
	var delivered uint64 = 1
	if md, err := m.Metadata(); err == nil {
		delivered = md.NumDelivered
	}
	if delivered >= hadiaMaxDeliver {
		logg.Error("hadia event: gave up after max deliveries, message not sent",
			zap.String("type", eventType), zap.Uint64("deliveries", delivered))
	}
	_ = m.NakWithDelay(hadiaRetryDelay(delivered))
}
