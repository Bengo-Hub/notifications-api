package events

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/bengobox/notifications-api/internal/messaging"
)

// Support tickets to the payment provider (owner, 11 December 2026). PayHero publishes no status
// API, so treasury-api detects an outage on a PayHero leg from what PayHero answers and puts a
// ticket on treasury.gateway.degraded (payments/provider_health.go): the support email and
// WhatsApp number configured on the platform PayHero settings, and what PayHero's team needs to
// trace it on their side. It goes once, when the outage starts; the recovery sends a follow-up
// email with the same reference. Since 13 December 2026 any provider with support contacts gets
// one (ticket.provider, ticket.provider_name); a ticket with no provider is PayHero's.
const (
	providerTicketTemplate         = "platform/gateway_provider_ticket"
	providerTicketResolvedTemplate = "platform/gateway_provider_ticket_resolved"
	// providerTicketWhatsApp is the UTILITY template for the ticket (templatesync manifest). Until Meta
	// approves it, the send falls back to the approved service notice with the same text.
	providerTicketWhatsApp = "gateway_downtime_report_v1"
	providerTicketFrom     = "Codevertex Treasury"
)

// providerTicket is the ticket block of a gateway event.
type providerTicket struct {
	Reference       string   `json:"reference"`
	Provider        string   `json:"provider"`
	ProviderName    string   `json:"provider_name"`
	Label           string   `json:"label"`
	ToEmail         string   `json:"to_email"`
	ToWhatsApp      string   `json:"to_whatsapp"`
	AccountID       string   `json:"account_id"`
	Leg             string   `json:"leg"`
	Upstream        string   `json:"upstream"`
	Network         string   `json:"network"`
	Endpoint        string   `json:"endpoint"`
	HTTPStatus      int      `json:"http_status"`
	ErrorCode       string   `json:"error_code"`
	Message         string   `json:"message"`
	Reason          string   `json:"reason"`
	FirstSeen       string   `json:"first_seen"`
	LastSeen        string   `json:"last_seen"`
	Failures        int      `json:"failures"`
	SampleRefs      []string `json:"sample_refs"`
	PaymentsPaused  bool     `json:"payments_paused"`
	DetectionMethod string   `json:"detection_method"`
}

// providerDisplayNames name the providers other than PayHero the way their support desks know them.
var providerDisplayNames = map[string]string{
	"paystack":      "Paystack",
	"mpesa":         "M-Pesa (Safaricom Daraja)",
	"sasapay":       "SasaPay",
	"card_terminal": "Card terminal (Paystack Terminal)",
}

// providerDisplay names a provider; "" and payhero are PayHero (events before 13 December 2026
// carried PayHero tickets only).
func providerDisplay(provider string) string {
	if provider == "" || provider == "payhero" {
		return "PayHero"
	}
	if n, ok := providerDisplayNames[provider]; ok {
		return n
	}
	return strings.ToUpper(provider[:1]) + provider[1:]
}

// name is the provider the ticket goes to.
func (t providerTicket) name() string {
	return firstNonEmpty(t.ProviderName, providerDisplay(t.Provider))
}

// payhero reports a ticket to PayHero's support.
func (t providerTicket) payhero() bool { return t.Provider == "" || t.Provider == "payhero" }

// legLabel names the service in an outage the way the provider's support knows it: a PayHero leg,
// or another provider's collections (and network).
func legLabel(provider, leg, upstream, network string) string {
	if provider != "" && provider != "payhero" {
		label := providerDisplay(provider) + " collections"
		if network != "" {
			label += " (network " + network + ")"
		} else if leg != "" && provider == "sasapay" {
			label += " (network " + leg + ")"
		}
		return label
	}
	switch {
	case leg == "sasapay" || upstream == "sasapay":
		label := "SasaPay wallet collections (M-Pesa STK into the PayHero wallet"
		if network != "" {
			label += ", network " + network
		}
		return label + ")"
	case leg == "mpesa":
		return "M-Pesa collections to payment channels"
	case upstream != "":
		return strings.ToUpper(upstream[:1]) + upstream[1:] + " collections"
	}
	return "PayHero collections"
}

// reasonText says in plain words what treasury saw.
func reasonText(reason string) string {
	switch reason {
	case "maintenance":
		return "The API answered that the service is in maintenance."
	case "refused":
		return "The API refused the account's collections as unauthorised (401/403 or permission_denied)."
	case "signal":
		return "The API refused collections for several different payers with an outage message."
	default:
		return "Collections failed repeatedly with timeouts or server errors."
	}
}

// providerTicketData is the email's data.
func providerTicketData(t providerTicket, recovered map[string]any) map[string]any {
	data := map[string]any{
		"reference":        t.Reference,
		"provider_name":    t.name(),
		"label":            firstNonEmpty(t.Label, "Automated detection from Codevertex Treasury gateway monitoring systems"),
		"account_id":       firstNonEmpty(t.AccountID, "not set"),
		"service":          legLabel(t.Provider, t.Leg, t.Upstream, t.Network),
		"leg":              t.Leg,
		"upstream":         t.Upstream,
		"network":          t.Network,
		"endpoint":         t.Endpoint,
		"http_status":      t.HTTPStatus,
		"error_code":       t.ErrorCode,
		"message":          t.Message,
		"reason_text":      reasonText(t.Reason),
		"first_seen":       readableTime(t.FirstSeen),
		"last_seen":        readableTime(t.LastSeen),
		"first_seen_utc":   t.FirstSeen,
		"failures":         t.Failures,
		"sample_refs":      t.SampleRefs,
		"payments_paused":  t.PaymentsPaused,
		"detection_method": t.DetectionMethod,
	}
	for k, v := range recovered {
		data[k] = v
	}
	return data
}

// errorSummary is the API's answer in one line.
func (t providerTicket) errorSummary() string {
	parts := []string{}
	if t.HTTPStatus > 0 {
		parts = append(parts, fmt.Sprintf("HTTP %d", t.HTTPStatus))
	}
	if t.ErrorCode != "" {
		parts = append(parts, t.ErrorCode)
	}
	if t.Message != "" {
		parts = append(parts, "\""+t.Message+"\"")
	}
	if len(parts) == 0 {
		return "timeouts or server errors"
	}
	return strings.Join(parts, " ")
}

// sendProviderTicket emails the ticket to the provider's support (ops in copy, replies to ops)
// and sends it on WhatsApp.
func (s *Subscriber) sendProviderTicket(ctx context.Context, tenantID string, t providerTicket) {
	ops := s.platformAlertRecipients()
	if t.ToEmail != "" {
		subject := fmt.Sprintf("[%s] Outage detected: %s, %s account %s", t.Reference, legLabel(t.Provider, t.Leg, t.Upstream, t.Network), t.name(), firstNonEmpty(t.AccountID, "n/a"))
		s.publishTicketEmail(tenantID, providerTicketTemplate, t.ToEmail, ops, subject, providerTicketData(t, nil))
	}
	if t.ToWhatsApp != "" {
		params := []string{t.Reference, legLabel(t.Provider, t.Leg, t.Upstream, t.Network), readableTime(t.FirstSeen),
			t.errorSummary(), fmt.Sprintf("%d", t.Failures), firstNonEmpty(t.AccountID, "not set")}
		text := fmt.Sprintf("%s. Ticket %s: failed collections on %s since %s. API answer: %s. Failed attempts: %d. %s account: %s. Full details were sent to your support email.",
			firstNonEmpty(t.Label, "Automated detection from Codevertex Treasury gateway monitoring systems"),
			params[0], params[1], params[2], params[3], t.Failures, t.name(), params[5])
		meta := map[string]any{"template_name": providerTicketWhatsApp, "template_params": params,
			"template_fallback_name":   opsWhatsAppTemplate,
			"template_fallback_params": []string{t.name() + " Support", providerTicketFrom, text}}
		if !t.payhero() {
			// gateway_downtime_report_v1 names "PayHero account"; other providers get the approved
			// service notice with the same text.
			meta = map[string]any{"template_name": opsWhatsAppTemplate,
				"template_params": []string{t.name() + " Support", providerTicketFrom, text}}
		}
		s.publishWithMetadata(tenantID, "whatsapp", "", messaging.TargetPlatformAdmin, []string{t.ToWhatsApp},
			map[string]any{"body": text}, meta)
	}
	s.log.Info("gateway provider ticket sent", zap.String("reference", t.Reference),
		zap.Bool("email", t.ToEmail != ""), zap.Bool("whatsapp", t.ToWhatsApp != ""))
}

// sendProviderTicketResolved emails the provider's support that the outage is over.
func (s *Subscriber) sendProviderTicketResolved(ctx context.Context, tenantID string, t providerTicket, recoveredAt string, minutes int, clearedBy string) {
	if t.ToEmail == "" {
		return
	}
	data := providerTicketData(t, map[string]any{
		"recovered_at": readableTime(recoveredAt),
		"minutes":      minutes,
		"cleared_by":   clearedBy,
	})
	subject := fmt.Sprintf("[%s] Resolved: %s", t.Reference, legLabel(t.Provider, t.Leg, t.Upstream, t.Network))
	s.publishTicketEmail(tenantID, providerTicketResolvedTemplate, t.ToEmail, s.platformAlertRecipients(), subject, data)
}

// publishTicketEmail sends one email to an outside support desk (to may list several addresses,
// comma separated) with ops in copy; replies go to
// the first ops address so the conversation stays with ops.
func (s *Subscriber) publishTicketEmail(tenantID, template, to string, cc []string, subject string, data map[string]any) {
	msg := messaging.Message{
		TenantID:    tenantID,
		Channel:     "email",
		TemplateID:  template,
		SenderScope: "platform",
		Target:      messaging.TargetPlatformAdmin,
		To:          splitList(to), // a provider may have more than one support address (13 December 2026)
		Cc:          cc,
		Data:        data,
		Metadata:    map[string]any{"subject": subject},
		QueuedAt:    time.Now(),
		RequestID:   uuid.New().String(),
	}
	if len(cc) > 0 {
		msg.ReplyTo = cc[0]
	}
	if _, err := messaging.Publish(context.Background(), s.nc, s.cfg, msg); err != nil {
		s.log.Warn("gateway provider ticket: publish failed", zap.String("template", template), zap.Error(err))
	}
}
