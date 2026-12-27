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
	"github.com/bengobox/notifications-api/internal/ent"
	"github.com/bengobox/notifications-api/internal/messaging"
	"github.com/bengobox/notifications-api/internal/modules/devices"
	"github.com/bengobox/notifications-api/internal/modules/preferences"
)

// refundNoticeEvent is treasury's request to tell named people about a customer refund paid from
// a branch account (cash control refunds setting). The tenant chooses the recipients and the
// channels in treasury; this side only delivers, on the generic template.
const refundNoticeEvent = "refund.notice_requested"

const refundNoticeTemplate = "shared/generic_notification"

// refundNoticePushTemplate is the short text shown on a phone or browser.
const refundNoticePushTemplate = "finance/refund_notice"

// maxRefundNoticeRecipients bounds one event's fan-out.
const maxRefundNoticeRecipients = 20

// refundNoticeRecipient is one person from the payload's recipients list, with the contact for
// each channel the tenant allowed.
type refundNoticeRecipient struct {
	Key     string
	Name    string
	Targets map[string]string
	// PushEmail finds the person's account, and so their devices, when push was chosen.
	PushEmail string
}

// refundNoticeRecipients reads recipients[] (name, email, phone) and channels[] from the payload.
// An empty channels list means email and SMS. Phones serve SMS and WhatsApp; push goes to the
// devices of the person's own account, found by email.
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
		pushEmail := ""
		if allowed["push"] {
			pushEmail = email
		}
		if len(targets) == 0 && pushEmail == "" {
			continue
		}
		key := email
		if key == "" {
			key = phone
		}
		if key == "" {
			key = fmt.Sprint(i)
		}
		out = append(out, refundNoticeRecipient{Key: key, Name: strings.TrimSpace(name), Targets: targets, PushEmail: pushEmail})
	}
	return out
}

// sendRefundNotice delivers the notice to every recipient on its allowed channels and returns
// how many recipients got at least one channel. Each recipient and channel is keyed on the refund,
// so a redelivered event never sends twice.
func sendRefundNotice(ctx context.Context, nc *nats.Conn, cfg *config.Config, client *ent.Client, gate *preferences.Gate,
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
		reached := len(publishFanOut(ctx, nc, cfg, base, targets, logg)) > 0
		if push := refundNoticePush(ctx, client, base, r.PushEmail, logg); push != nil {
			if _, err := messaging.Publish(ctx, nc, cfg.Events, *push); err != nil {
				logg.Warn("refund notice: push publish failed", zap.String("tenant_id", tenantID), zap.Error(err))
			} else {
				reached = true
			}
		}
		if reached {
			sent++
		}
	}
	return sent
}

// refundNoticePush is the notice as one push to every device of the person with this email, or nil
// when push was not chosen or they have no device.
func refundNoticePush(ctx context.Context, client *ent.Client, base messaging.Message, email string, logg *zap.Logger) *messaging.Message {
	tenantID, err := uuid.Parse(base.TenantID)
	if email == "" || err != nil {
		return nil
	}
	toks, err := devices.TokensByEmail(ctx, client, tenantID, email)
	if err != nil {
		logg.Warn("refund notice: device lookup failed", zap.String("tenant_id", base.TenantID), zap.Error(err))
		return nil
	}
	if len(toks) == 0 {
		return nil
	}
	msg := base
	msg.Channel = "push"
	msg.TemplateID = refundNoticePushTemplate
	msg.To = toks
	msg.Metadata = make(map[string]any, len(base.Metadata)+1)
	for k, v := range base.Metadata {
		msg.Metadata[k] = v
	}
	msg.Metadata["push_title"] = base.Metadata["subject"]
	msg.RequestID = uuid.New().String()
	msg.IdempotencyKey = base.IdempotencyKey + "-push"
	msg.QueuedAt = time.Now()
	return &msg
}
