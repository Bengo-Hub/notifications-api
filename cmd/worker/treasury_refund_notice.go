package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/nats-io/nats.go"
	"go.uber.org/zap"

	"github.com/bengobox/notifications-api/internal/config"
	"github.com/bengobox/notifications-api/internal/messaging"
	"github.com/bengobox/notifications-api/internal/modules/preferences"
)

// refundNoticeEvent is treasury's request to tell named people about a customer refund paid from
// a branch account (cash control refunds setting). The tenant chooses the recipients and the
// channels in treasury; this side only delivers, on the generic template.
const refundNoticeEvent = "refund.notice_requested"

const refundNoticeTemplate = "shared/generic_notification"

// maxRefundNoticeRecipients bounds one event's fan-out.
const maxRefundNoticeRecipients = 20

// refundNoticeRecipient is one person from the payload's recipients list, with the contact for
// each channel the tenant allowed.
type refundNoticeRecipient struct {
	Key     string
	Name    string
	Targets map[string]string
}

// refundNoticeRecipients reads recipients[] (name, email, phone) and channels[] from the payload.
// An empty channels list means email and SMS. Phones serve SMS and WhatsApp.
func refundNoticeRecipients(payload map[string]any) []refundNoticeRecipient {
	allowed := map[string]bool{}
	if chans, _ := payload["channels"].([]any); len(chans) > 0 {
		for _, c := range chans {
			if s, _ := c.(string); s != "" {
				allowed[strings.ToLower(strings.TrimSpace(s))] = true
			}
		}
	} else {
		allowed["email"], allowed["sms"] = true, true
	}
	list, _ := payload["recipients"].([]any)
	out := make([]refundNoticeRecipient, 0, len(list))
	for i, raw := range list {
		if len(out) == maxRefundNoticeRecipients {
			break
		}
		r, _ := raw.(map[string]any)
		if r == nil {
			continue
		}
		name, _ := r["name"].(string)
		email, _ := r["email"].(string)
		phone, _ := r["phone"].(string)
		email, phone = strings.TrimSpace(email), strings.TrimSpace(phone)
		targets := map[string]string{}
		if allowed["email"] && email != "" {
			targets["email"] = email
		}
		if phone != "" {
			if allowed["sms"] {
				targets["sms"] = phone
			}
			if allowed["whatsapp"] {
				targets["whatsapp"] = phone
			}
		}
		if len(targets) == 0 {
			continue
		}
		key := email
		if key == "" {
			key = phone
		}
		if key == "" {
			key = fmt.Sprint(i)
		}
		out = append(out, refundNoticeRecipient{Key: key, Name: strings.TrimSpace(name), Targets: targets})
	}
	return out
}

// sendRefundNotice delivers the notice to every recipient on its allowed channels and returns
// how many recipients got at least one channel. Each recipient and channel is keyed on the refund,
// so a redelivered event never sends twice.
func sendRefundNotice(ctx context.Context, nc *nats.Conn, cfg *config.Config, gate *preferences.Gate,
	templateChannels map[string][]string, tenantID, aggregateID string, payload map[string]any, logg *zap.Logger) int {
	refundID, _ := payload["refund_id"].(string)
	if refundID == "" {
		refundID = aggregateID
	}
	title, _ := payload["title"].(string)
	message, _ := payload["message"].(string)
	if strings.TrimSpace(message) == "" {
		logg.Warn("refund notice: empty message, dropping", zap.String("tenant_id", tenantID))
		return 0
	}
	sent := 0
	for _, r := range refundNoticeRecipients(payload) {
		name := r.Name
		if name == "" {
			name = "there"
		}
		base := messaging.Message{
			TenantID:    tenantID,
			TemplateID:  refundNoticeTemplate,
			SenderScope: messaging.SenderScopeTenant,
			Target:      messaging.TargetTenantAdmin,
			Data: map[string]any{
				"name":    name,
				"title":   title,
				"message": message,
				"details": payload["details"],
			},
			Metadata:       messaging.EventOutlet(map[string]any{"subject": firstNonEmpty(title, "Customer refund")}, payload),
			IdempotencyKey: fmt.Sprintf("treasury-refund-notice-%s-%s", refundID, r.Key),
		}
		targets := fanOutTargets(ctx, gate, templateChannels, tenantID, refundNoticeTemplate, r.Targets)
		if len(publishFanOut(ctx, nc, cfg, base, targets, logg)) > 0 {
			sent++
		}
	}
	return sent
}
