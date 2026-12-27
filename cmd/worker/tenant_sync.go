package main

import (
	"context"
	"time"

	"go.uber.org/zap"

	"github.com/bengobox/notifications-api/internal/modules/tenant"
)

const (
	tenantSyncEvery   = 6 * time.Hour
	tenantSyncTimeout = 30 * time.Second
)

// startTenantSync fills in the businesses auth-api has and this service missed: once now, so the
// greetings planner knows every business and its type, then a few times a day. Safe on every pod.
func startTenantSync(ctx context.Context, syncer *tenant.Syncer, reach *tenant.Reach, log *zap.Logger) {
	run := func() {
		rctx, cancel := context.WithTimeout(ctx, tenantSyncTimeout)
		defer cancel()
		n, err := syncer.Complete(rctx, reach)
		if err != nil {
			log.Warn("some businesses not read from auth-api; the next run tries again", zap.Error(err))
		}
		if n > 0 {
			log.Info("businesses filled in from auth-api", zap.Int("count", n))
		}
	}
	run()
	go func() {
		t := time.NewTicker(tenantSyncEvery)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				run()
			}
		}
	}()
}
