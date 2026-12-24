package main

import (
	"context"
	"strings"

	"github.com/Bengo-Hub/httpware/pii"
	"github.com/google/uuid"

	"github.com/bengobox/notifications-api/internal/messaging"
	"github.com/bengobox/notifications-api/internal/modules/broadcasts"
	"github.com/bengobox/notifications-api/internal/modules/preferences"
	"github.com/bengobox/notifications-api/internal/modules/suppression"
)

// A single send of a marketing template (preferences.Type.Marketing, e.g. The Nook's Year in
// Review) keeps the opt-outs a marketing broadcast keeps: a recipient who unsubscribed from this
// sender's marketing, or replied STOP, on the message's channel is dropped, and a one-recipient
// email carries its own unsubscribe link (data unsubscribe_url and the List-Unsubscribe headers).

// marketingOptOut applies those rules to msg for tenantID. It returns false when nobody is left to
// send to. publicURL is this service's public base, where the unsubscribe link lands.
// dialCode is asked only for a marketing message.
func marketingOptOut(ctx context.Context, supp *suppression.Service, publicURL string, msg *messaging.Message, tenantID string, dialCode func() string) (bool, error) {
	t, ok := preferences.Lookup(msg.TemplateID)
	if !ok || !t.Marketing || supp == nil {
		return true, nil
	}
	dial := ""
	if msg.Channel != "email" && dialCode != nil {
		dial = dialCode()
	}
	var tid *uuid.UUID
	if id, err := uuid.Parse(tenantID); err == nil {
		tid = &id
	}
	hashes := make([]string, len(msg.To))
	for i, addr := range msg.To {
		hashes[i] = optOutHash(msg.Channel, addr, dial)
	}
	out, err := supp.Suppressed(ctx, tid, msg.Channel, hashes, true)
	if err != nil {
		return false, err
	}
	kept := msg.To[:0:0]
	for i, addr := range msg.To {
		if !out[hashes[i]] {
			kept = append(kept, addr)
		}
	}
	msg.To = kept
	if len(kept) == 0 {
		return false, nil
	}
	if msg.Channel == "email" && len(kept) == 1 && strings.TrimSpace(publicURL) != "" {
		sender, _ := msg.Data["brand_name"].(string)
		link := strings.TrimRight(publicURL, "/") + "/api/v1/public/unsubscribe/" + supp.TokenFor(tid, msg.Channel, kept[0], sender)
		if msg.Data == nil {
			msg.Data = map[string]any{}
		}
		if msg.Metadata == nil {
			msg.Metadata = map[string]any{}
		}
		msg.Data["unsubscribe_url"] = link
		msg.Metadata[broadcasts.MetaUnsubscribe] = link
	}
	return true, nil
}

// optOutHash is the suppression hash of a recipient: an email as written, a phone in its
// international form (a local 07... number takes the tenant's dial code), as opt-outs are stored.
func optOutHash(channel, addr, dialCode string) string {
	if channel == "email" {
		return pii.HashAddress(addr)
	}
	digits := strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, addr)
	if strings.HasPrefix(digits, "0") && dialCode != "" {
		digits = dialCode + digits[1:]
	}
	return pii.HashAddress("+" + digits)
}
