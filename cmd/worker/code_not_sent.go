package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"

	"github.com/bengobox/notifications-api/internal/config"
	"github.com/bengobox/notifications-api/internal/messaging"
	"github.com/bengobox/notifications-api/internal/modules/credits"
)

// A sign-in code that cannot go on WhatsApp goes by email. Without an email it is not sent, and the
// business is told when it can put that right: no credits, or no WhatsApp number (owner, 1 January
// 2027; before that day a code went out unpaid).

const (
	// metaCodeEmail is where the code may go instead. The service that made the code sets it only
	// when an email proves the same thing: never for a code that proves a phone number.
	metaCodeEmail = "code_email"
	// metaEmailCopy marks a WhatsApp message whose email copy is already on its way.
	metaEmailCopy = "email_copy"
)

// isWhatsAppCode reports a one-time code on WhatsApp.
func isWhatsAppCode(msg *messaging.Message) bool {
	return credits.ServiceForMessage(*msg) == credits.ServiceWhatsAppAuthentication
}

// codeEmail is a sign-in code by email.
func codeEmail(tenantID, to, otp, brand string, ttlMinutes any, key string) messaging.Message {
	return messaging.Message{
		TenantID:       tenantID,
		Channel:        "email",
		TemplateID:     "auth/otp_verification",
		SenderScope:    messaging.SenderScopePlatform,
		Target:         messaging.TargetCustomer,
		To:             []string{to},
		Data:           map[string]any{"name": to, "otp": otp, "ttl_minutes": ttlMinutes, "brand_name": brand},
		Metadata:       map[string]any{"subject": strings.TrimSpace(brand + " sign-in code")},
		RequestID:      uuid.New().String(),
		IdempotencyKey: key,
		QueuedAt:       time.Now(),
	}
}

// codeInstead is the same code by email, false when the message names no email for it.
func codeInstead(msg *messaging.Message) (messaging.Message, bool) {
	to, _ := msg.Metadata[metaCodeEmail].(string)
	otp, _ := msg.Data["otp"].(string)
	if !sendableEmail(to) || otp == "" {
		return messaging.Message{}, false
	}
	return codeEmail(msg.TenantID, to, otp, waParam(msg.Data["brand_name"], ""), msg.Data["ttl_minutes"], msg.IdempotencyKey+"-email"), true
}

// laterAttempt is what to send when Meta accepts a message and reports afterwards that it did not
// arrive, and how long that is worth doing: the next backup number for a day, or a sign-in code by
// email while the code still works.
func laterAttempt(sent messaging.Message) (next messaging.Message, keep time.Duration, ok bool) {
	if next, ok = messaging.NextFallback(sent); ok {
		return next, 24 * time.Hour, true
	}
	if !isWhatsAppCode(&sent) {
		return messaging.Message{}, 0, false
	}
	next, ok = codeInstead(&sent)
	return next, codeLife(sent.Data["ttl_minutes"]), ok
}

// codeLife is how long a code works: whole minutes in process, a float after JSON, else 5 minutes.
func codeLife(ttlMinutes any) time.Duration {
	switch v := ttlMinutes.(type) {
	case int:
		if v > 0 {
			return time.Duration(v) * time.Minute
		}
	case float64:
		if v >= 1 {
			return time.Duration(v) * time.Minute
		}
	}
	return 5 * time.Minute
}

// codeBlockedFix is what the business can do about a blocked code, "" when it is not theirs to fix
// (Meta refused it, or credits could not be checked).
func codeBlockedFix(err error) string {
	var se skipError
	switch {
	case !errors.As(err, &se):
		return ""
	case se.noNumber:
		return "number"
	case se.unpaid:
		return "credits"
	}
	return ""
}

// codeBlockedNotice tells the business that people are not getting their codes.
func codeBlockedNotice(ti *tenantInfo, phones []string, fix, day string) partyNotice {
	name := waParam(ti.Name, "there")
	party := noticeParty{Target: messaging.TargetTenantAdmin, Email: ti.ContactEmail}
	action := notificationsAppBase + "/settings/providers"
	if fix == "credits" {
		action = notificationsAppBase + "/" + whatsAppCreditsPath
		party.WhatsApp = &partyWhatsApp{
			Name:   "credits_balance_low_v2_btn",
			Params: []string{name, "WhatsApp login and verification codes", "has run out", "0"},
			Button: "billing",
		}
		if len(phones) > 0 {
			party.Phone = phones[0]
		}
	}
	return partyNotice{
		ServiceID:    "billing",
		TenantID:     ti.ID.String(),
		TemplateID:   "billing/codes_blocked",
		WATemplateID: "billing/balance_low",
		Subject:      "People are not getting their sign-in codes",
		Scope:        messaging.SenderScopePlatform,
		Country:      ti.Country,
		IdemBase:     "codes-blocked-" + fix + "-" + ti.ID.String() + "-" + day,
		Data: map[string]any{
			"name": name, "fix": fix, "action_link": action,
			"resource_label": "WhatsApp login and verification codes", "level": "empty", "remaining": "0",
		},
		Parties: []noticeParty{party},
	}
}

// codeNotSent handles a WhatsApp code that deliver did not send: the same code by email, else the
// notice to the business, at most once a day for each cause.
func codeNotSent(ctx context.Context, nc *nats.Conn, cfg *config.Config, tr *tenantResolver, rdb redis.UniversalClient,
	msg *messaging.Message, cause error, logg *zap.Logger) {
	logg = logg.With(zap.String("tenant_id", msg.TenantID), zap.NamedError("cause", cause))
	if mail, ok := codeInstead(msg); ok {
		if _, err := messaging.Publish(ctx, nc, cfg.Events, mail); err != nil {
			logg.Error("sign-in code not sent: WhatsApp refused and the email was not queued", zap.Error(err))
			return
		}
		logg.Info("sign-in code goes by email instead of WhatsApp")
		return
	}
	if copied, _ := msg.Metadata[metaEmailCopy].(bool); copied {
		logg.Info("sign-in code not sent on WhatsApp; its email copy goes")
		return
	}
	logg.Warn("sign-in code not sent: no WhatsApp and no email for this person")
	fix := codeBlockedFix(cause)
	if fix == "" || rdb == nil {
		return
	}
	ti, err := tr.resolve(ctx, msg.TenantID)
	if err != nil {
		logg.Warn("blocked code: business not found", zap.Error(err))
		return
	}
	day := time.Now().UTC().Format("2006-01-02")
	key := fmt.Sprintf("notifications:codes-blocked:%s:%s:%s", ti.ID, fix, day)
	if first, err := rdb.SetNX(ctx, key, "1", 25*time.Hour).Result(); err != nil || !first {
		if err != nil {
			logg.Warn("blocked code: the business is told on the next one", zap.Error(err))
		}
		return
	}
	phones, _, perr := billingPhones(ctx, cfg, ti.ID.String())
	if perr != nil {
		logg.Info("blocked code: no phone for the business", zap.Error(perr))
	}
	n := codeBlockedNotice(ti, phones, fix, day)
	if len(partyContacts(n.Parties[0])) == 0 {
		logg.Warn("blocked code: nobody to tell")
		return
	}
	if err := sendToParties(ctx, nc, cfg, n); err != nil {
		rdb.Del(context.WithoutCancel(ctx), key)
		logg.Warn("blocked code: the business is told on the next one", zap.Error(err))
	}
}
