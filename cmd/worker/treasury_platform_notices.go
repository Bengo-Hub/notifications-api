package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"go.uber.org/zap"

	"github.com/bengobox/notifications-api/internal/config"
	"github.com/bengobox/notifications-api/internal/messaging"
)

// Treasury events for the platform's own people. Each is emailed to PLATFORM_ALERT_EMAILS.
const (
	// taxProposalsPendingEvent: the tax source watch found statutory rate or guidance changes for the
	// platform owner to approve (payload: count, codes, review_path).
	taxProposalsPendingEvent = "tax.advisor_proposals_pending"
	// taxSourcesFailingEvent: tax pages the watch could not read three times in a row (payload: count,
	// pages of url, title, failures and error).
	taxSourcesFailingEvent = "tax.advisor_sources_failing"
	// payoutUnresolvedEvent and escrowPayoutUnresolvedEvent: a payout with no final answer, or one paid
	// after it was recorded as failed (payload: reference, reason, and pot_code for escrow).
	payoutUnresolvedEvent       = "payout.unresolved"
	escrowPayoutUnresolvedEvent = "escrow.payout_unresolved"
)

// treasuryPlatformNotices are the events sendPlatformNotice delivers.
var treasuryPlatformNotices = map[string]bool{
	taxProposalsPendingEvent: true, taxSourcesFailingEvent: true,
	payoutUnresolvedEvent: true, escrowPayoutUnresolvedEvent: true,
}

// treasuryAppBase is treasury-ui (Books).
const treasuryAppBase = "https://books.codevertexafrica.com"

func platformTreasuryLink(path string) string {
	return serviceURLWithSlug("NOTIFICATIONS_TREASURY_APP_URL", platformOwnerSlug, treasuryAppBase) + path
}

// payoutUnresolvedData says what happened to the payout and what to check before paying again.
func payoutUnresolvedData(payload map[string]any) map[string]any {
	reason, _ := payload["reason"].(string)
	return map[string]any{
		"reference":         payload["reference"],
		"pot_code":          payload["pot_code"],
		"paid_after_failed": reason == "paid_after_failed",
		"review_link":       platformTreasuryLink("/platform/payouts"),
	}
}

// taxSourcesFailingData lists up to 10 pages by name.
func taxSourcesFailingData(payload map[string]any) map[string]any {
	const most = 10
	raw, _ := payload["pages"].([]any)
	var pages []map[string]any
	for _, p := range raw {
		page, _ := p.(map[string]any)
		url, _ := page["url"].(string)
		if url == "" {
			continue
		}
		title, _ := page["title"].(string)
		if title == "" {
			title = url
		}
		pages = append(pages, map[string]any{"title": title, "url": url})
	}
	count := len(pages)
	return map[string]any{
		"count": count, "pages": pages[:min(count, most)], "more": max(0, count-most),
		"review_link": platformTreasuryLink("/tax/advisor?section=updates"),
	}
}

// taxProposalsData builds the template data: how many proposals, which rate codes, and a link to
// the Updates tab of the platform owner's Tax advisor page.
func taxProposalsData(payload map[string]any) map[string]any {
	count := 0
	switch v := payload["count"].(type) {
	case float64:
		count = int(v)
	case int:
		count = v
	}
	var codes []string
	if raw, ok := payload["codes"].([]any); ok {
		for _, c := range raw {
			if s, ok := c.(string); ok && strings.TrimSpace(s) != "" {
				codes = append(codes, strings.TrimSpace(s))
			}
		}
	}
	if len(codes) > 10 {
		codes = append(codes[:10], fmt.Sprintf("and %d more", len(codes)-10))
	}
	return map[string]any{
		"count":       count,
		"codes":       strings.Join(codes, ", "),
		"review_link": platformTreasuryLink("/tax/advisor?section=updates"),
	}
}

// platformAlertRecipients is the PLATFORM_ALERT_EMAILS list, cleaned and de-duplicated.
func platformAlertRecipients(list string) []string {
	seen := map[string]bool{}
	var out []string
	for _, addr := range strings.Split(list, ",") {
		addr = strings.TrimSpace(addr)
		key := strings.ToLower(addr)
		if !sendableEmail(addr) || seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, addr)
	}
	return out
}

// sendPlatformNotice emails the platform alert list. It never falls back to a tenant contact: these are
// platform business. An empty list (alerts switched off) sends nothing. eventID keeps a redelivered
// event to one email, while a payout still unresolved the next day is a new event and a new email.
func sendPlatformNotice(ctx context.Context, nc *nats.Conn, cfg *config.Config, eventType string, mapping treasuryNotificationMapping, payload map[string]any, tenantID, eventID string, logg *zap.Logger) error {
	logg = logg.With(zap.String("type", eventType))
	to := platformAlertRecipients(cfg.Events.PlatformAlertEmails)
	if len(to) == 0 {
		logg.Warn("platform notice: PLATFORM_ALERT_EMAILS is empty, nothing sent")
		return nil
	}
	if eventID == "" {
		eventID = uuid.NewString()
	}
	msg := messaging.Message{
		TenantID:       tenantID, // treasury's platform tenant, or the pot's tenant for escrow
		Channel:        "email",
		TemplateID:     mapping.TemplateID,
		SenderScope:    messaging.SenderScopePlatform,
		Target:         messaging.TargetPlatformAdmin,
		To:             to,
		Data:           mapping.DataBuilder(payload, ""),
		Metadata:       map[string]any{"subject": mapping.EmailSubject},
		RequestID:      uuid.NewString(),
		IdempotencyKey: "treasury-platform-notice-" + eventID,
		QueuedAt:       time.Now(),
	}
	if _, err := messaging.Publish(ctx, nc, cfg.Events, msg); err != nil {
		return err
	}
	logg.Info("platform notice dispatched", zap.Int("recipients", len(to)))
	return nil
}
