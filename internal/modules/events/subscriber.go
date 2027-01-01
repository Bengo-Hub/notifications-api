package events

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	eventslib "github.com/Bengo-Hub/shared-events"
	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"go.uber.org/zap"

	"github.com/bengobox/notifications-api/internal/config"
	"github.com/bengobox/notifications-api/internal/contacts"
	"github.com/bengobox/notifications-api/internal/ent"
	"github.com/bengobox/notifications-api/internal/messaging"
	"github.com/bengobox/notifications-api/internal/moneyfmt"
	"github.com/bengobox/notifications-api/internal/personname"
)

const (
	ackWait    = 30 * time.Second
	maxDeliver = 5
)

// Subscriber listens to cross-service NATS events and dispatches notifications.
type Subscriber struct {
	nc        *nats.Conn
	cfg       config.EventsConfig
	log       *zap.Logger
	authAPI   string
	entClient *ent.Client
	// internalKey is the shared INTERNAL_SERVICE_KEY for auth-api's S2S routes (alert channels,
	// tenant admins).
	internalKey string
	// crmContacts finds a CRM-linked customer's name, email and phone for a sale receipt whose
	// event carries crm_contact_id instead of the customer's details. nil: receipts use the
	// event's own fields only.
	crmContacts contactLookup
	// escrow gathers shared-account escrow alerts and keeps their dedupe state
	// (escrow_shortfall_alert.go).
	escrow escrowAlerts
	// qaSeen remembers handled project.qa.* event ids when there is no Redis (project_qa.go).
	qaSeen qaSeen
	// templates tells whether a template exists before a message asks for it (erpTemplate).
	templates templateSource
}

// templateSource reads a template by its channel and id ("email/shared/generic_notification").
type templateSource interface {
	Get(ctx context.Context, id string) (string, error)
}

// WithTemplates lets notices use a template of their own when there is one.
func (s *Subscriber) WithTemplates(t templateSource) *Subscriber {
	s.templates = t
	return s
}

// WithContacts sets the CRM contact resolver used for receipts of CRM-linked customers.
func (s *Subscriber) WithContacts(res *contacts.Resolver) *Subscriber {
	if res != nil {
		s.crmContacts = res
	}
	return s
}

// WithInternalKey sets the key used for auth-api's S2S routes.
func (s *Subscriber) WithInternalKey(key string) *Subscriber {
	s.internalKey = key
	return s
}

// New creates a new cross-service event subscriber.
func New(nc *nats.Conn, cfg config.EventsConfig, log *zap.Logger) *Subscriber {
	return &Subscriber{nc: nc, cfg: cfg, log: log.Named("events.subscriber")}
}

// WithAuthAPI sets the auth-api base URL used to enrich a new-tenant alert with the
// registrant's contact details, which the auth.tenant.created event does not carry.
func (s *Subscriber) WithAuthAPI(url string) *Subscriber {
	s.authAPI = strings.TrimRight(url, "/")
	return s
}

// WithEntClient wires the Ent client used to resolve a recipient at send time — currently
// only the hospital critical-lab-result alert needs this, to look up the ordering
// clinician's phone (ent.User) and push device tokens (ent.DeviceToken) by auth-service
// user id. See handleHospitalLabOrderCriticalResult.
func (s *Subscriber) WithEntClient(client *ent.Client) *Subscriber {
	s.entClient = client
	return s
}

// Start subscribes to the cross-service events this process handles (inventory, POS, treasury,
// ERP, logistics, MarketFlow, ISP and others).
func (s *Subscriber) Start(ctx context.Context) error {
	js, err := s.nc.JetStream()
	if err != nil {
		return fmt.Errorf("events subscriber: jetstream: %w", err)
	}

	type sub struct {
		stream  string
		subject string
		durable string
		handler nats.MsgHandler
	}

	// Durables that must start at the stream head instead of replaying history. Needed for
	// any subject whose backlog is still inside the stream's retention window when the
	// consumer is first created — the auth stream holds every tenant created in the last
	// 72h, so a DeliverAll consumer would email an alert for each one on first rollout.
	deliverNewDurables := map[string]bool{
		"notif-platform-new-tenant":          true,
		"notif-payhero-service-wallet-short": true,
		// Stream hadia keeps 7 days: a first DeliverAll would send a week of old health reports.
		"notif-hadia-ops-health-daily":  true,
		"notif-hadia-ops-health-weekly": true,
		// First rollout: an incident already open in the 72 hour window was never alerted, but the
		// hourly checks keep it open and a recovery still reports it; replaying it would page ops on
		// stale shortfalls.
		"notif-escrow-reconciliation-shortfall": true,
		"notif-escrow-reconciliation-recovered": true,
	}

	streams := map[string][]string{
		"inventory":  {"inventory.>"},
		"pos":        {"pos.>"},
		"treasury":   {"treasury.>"},
		"erp":        {"erp.>"},
		"logistics":  {"logistics.>"},
		"marketflow": {"marketflow.>"},
		"isp":        {"isp.>"},
		"auth":       {"auth.>"},
		"hospital":   {"hospital.>"},
	}
	for stream, subjects := range streams {
		if _, err := js.StreamInfo(stream); err != nil {
			_, addErr := js.AddStream(&nats.StreamConfig{
				Name:      stream,
				Subjects:  subjects,
				Retention: nats.LimitsPolicy,
				MaxAge:    72 * time.Hour,
				Storage:   nats.FileStorage,
			})
			if addErr != nil && addErr != nats.ErrStreamNameAlreadyInUse {
				s.log.Warn("events subscriber: ensure stream failed", zap.String("stream", stream), zap.Error(addErr))
			}
		}
	}

	subs := []sub{
		{"inventory", "inventory.purchase_order.received", "notif-po-received", s.handlePOReceived},
		{"inventory", "inventory.ticket.issued", "notif-ticket-issued", s.handleTicketIssued},
		// logistics.task.assigned is handled by the worker's delivery consumer (notifyRiderAssigned:
		// push + email with the tenant's rider-app link), not here.
		// Customer sale receipt/invoice — auto on finalize + explicit "New Sale Notification".
		{"pos", "pos.sale.finalized", "notif-pos-sale-finalized", s.handleSaleNotification},
		{"pos", "pos.sale.notification_requested", "notif-pos-sale-notify", s.handleSaleNotification},
		// treasury.payroll.disbursed was removed on 12 November 2026 (owner decision): nothing in
		// treasury or erp publishes it and there was no SMS template. Build it with the payroll
		// disbursement through treasury. The stale durable notif-payroll-disbursed can be deleted.
		// Platform-ops alert: PayHero refuses prompts until an account's service wallet is topped up.
		{"treasury", "treasury.payhero.service_wallet_short", "notif-payhero-service-wallet-short", s.handlePayHeroServiceWalletShort},
		// Payment provider outage and recovery: ops on email, Slack and WhatsApp; affected tenants by email.
		{"treasury", "treasury.gateway.degraded", "notif-gateway-degraded", s.handleGatewayDegraded},
		{"treasury", "treasury.gateway.recovered", "notif-gateway-recovered", s.handleGatewayRecovered},
		// Escrow reconciliation shortfall (withdrawals and the commission sweep stop): ops on email,
		// Slack and WhatsApp. Its recovery: ops on email and Slack. One alert per incident.
		{"treasury", "treasury.escrow.reconciliation_shortfall", "notif-escrow-reconciliation-shortfall", s.handleEscrowShortfall},
		{"treasury", "treasury.escrow.reconciliation_recovered", "notif-escrow-reconciliation-recovered", s.handleEscrowRecovered},
		// A service gave up on an outbox event (shared-events ParkedAlert): ops email, once an hour for
		// each service.
		{"treasury", "treasury.outbox.parked", "notif-treasury-outbox-parked", s.handleOutboxParked},
		{"marketflow", "marketflow.outbox.parked", "notif-marketflow-outbox-parked", s.handleOutboxParked},
		// Hadia's platform health reports (responders platform_ops): ops email and Slack, and ops
		// WhatsApp only for a daily report that needs a person. Stream hadia belongs to hadia-api, so it
		// is not in the streams map above; the subscribe waits for it.
		{"hadia", "hadia.ops.health_daily", "notif-hadia-ops-health-daily", s.handleHadiaHealthDaily},
		{"hadia", "hadia.ops.health_weekly", "notif-hadia-ops-health-weekly", s.handleHadiaHealthWeekly},
		// projects-api QA acceptance (project.qa.*): invites to the invitee; failures to ops for a
		// platform session and to the tenant's team otherwise; close and decisions to the owner and
		// signers. Stream projects belongs to projects-api (the worker's notifications-projects
		// durable binds it too and acks qa.* as unmapped), so it is not in the streams map above.
		{"projects", "project.qa.>", "notifications-projects-qa", s.handleProjectQA},
		{"erp", "erp.email.requested", "notif-erp-email-req", s.handleERPEmailRequested},
		{"erp", "erp.notification.requested", "notif-erp-notif-req", s.handleERPNotificationRequested},
		{"isp", "isp.subscriber.created", "notif-isp-subscriber-created", s.handleISPSubscriberCreated},
		{"isp", "isp.payment.received", "notif-isp-payment-received", s.handleISPPaymentReceived},
		{"isp", "isp.subscription.renewed", "notif-isp-subscription-renewed", s.handleISPSubscriptionRenewed},
		{"isp", "isp.subscription.expiring", "notif-isp-subscription-expiring", s.handleISPSubscriptionExpiring},
		// Internal platform-ops alert: a new organisation signed up. Distinct durable from the
		// identity module's own auth.tenant.created consumer, so projection and alerting retry
		// independently.
		{"auth", "auth.tenant.created", "notif-platform-new-tenant", s.handleNewTenantRegistered},
		// Hospital: a Joint Commission National Patient Safety Goal alert — urgent SMS/push
		// straight to the ordering clinician the instant a lab result comes back flagged
		// critical, distinct from the routine "results ready" event (hospital.lab_order.resulted,
		// not consumed here — that one is a normal, non-urgent notification and has no consumer
		// yet either; add it separately if/when needed).
		{"hospital", "hospital.lab_order.critical_result", "notif-hospital-lab-critical-result", s.handleHospitalLabOrderCriticalResult},
	}

	for _, s2 := range subs {
		startAt := nats.DeliverAll()
		if deliverNewDurables[s2.durable] {
			startAt = nats.DeliverNew()
		}
		eventslib.SubscribeQueueWithRebind(
			s.log,
			js,
			s2.stream,
			s2.subject,
			s2.durable,
			s2.handler,
			nats.Durable(s2.durable),
			nats.AckExplicit(),
			nats.AckWait(ackWait),
			nats.MaxDeliver(maxDeliver),
			startAt,
		)
	}

	s.log.Info("cross-service NATS subscribers started", zap.Int("count", len(subs)))

	<-ctx.Done()
	return nil
}

func (s *Subscriber) publish(tenantID, channel, templateID, target string, to []string, data map[string]any) {
	s.publishWithMetadata(tenantID, channel, templateID, target, to, data, nil)
}

// publishWithMetadata is publish plus an explicit Metadata map — used where a send needs
// channel-specific delivery options (e.g. a WhatsApp interactive cta_url button; see
// internal/providers/whatsapp/metacloud.go's SendWhatsApp) that publish's plain signature has no
// room for. Every other caller keeps using publish unchanged.
func (s *Subscriber) publishWithMetadata(tenantID, channel, templateID, target string, to []string, data map[string]any, metadata map[string]any) {
	msg := messaging.Message{
		TenantID:   tenantID,
		Channel:    channel,
		TemplateID: templateID,
		Target:     target,
		To:         to,
		Data:       data,
		Metadata:   metadata,
		QueuedAt:   time.Now(),
		RequestID:  uuid.New().String(),
	}
	if _, err := messaging.Publish(context.Background(), s.nc, s.cfg, msg); err != nil {
		s.log.Warn("events subscriber: publish notification failed",
			zap.String("template", templateID),
			zap.Error(err),
		)
	}
}

// receiptShortLinkPrefix is the fixed domain baked into pos_receipt_share_btn's URL button.
const receiptShortLinkPrefix = "https://r.codevertexafrica.com/"

// receiptShareWhatsApp picks how a shared receipt goes out on WhatsApp: the approved button
// template when the link is a receipt short link, else an interactive button.
func receiptShareWhatsApp(name, orderNumber string, total float64, currency, link string) map[string]any {
	link = strings.TrimSpace(link)
	if code := strings.TrimPrefix(link, receiptShortLinkPrefix); code != link && code != "" && !strings.Contains(code, "/") {
		return map[string]any{
			"template_name":     "pos_receipt_share_btn",
			"template_language": "en_US",
			"template_params": []string{
				personname.Full(name),
				nonEmpty(orderNumber, "your order"),
				moneyfmt.Format(total, currency),
			},
			"template_button_param": code,
		}
	}
	return map[string]any{"cta_button_text": "View Receipt", "cta_button_url": link}
}

// receiptChannel picks email or WhatsApp for a sale receipt (never SMS). The caller has already
// dropped sales with neither contact.
func receiptChannel(requested, phone, email string) string {
	switch channel := strings.ToLower(strings.TrimSpace(requested)); {
	case channel == "whatsapp" && phone != "":
		return "whatsapp"
	case channel == "email" && email != "":
		return "email"
	case email != "":
		return "email"
	}
	return "whatsapp"
}

// nonEmpty returns v trimmed, or fallback when blank. Meta rejects a template send with an empty
// body parameter, so every WhatsApp template param needs a readable default.
func nonEmpty(v, fallback string) string {
	if v = strings.TrimSpace(v); v != "" {
		return v
	}
	return fallback
}

// platformAlertRecipients splits the configured comma-separated alert list, dropping blanks.
// An empty result switches the new-tenant alert off.
func (s *Subscriber) platformAlertRecipients() []string {
	var out []string
	for _, part := range strings.Split(s.cfg.PlatformAlertEmails, ",") {
		if addr := strings.TrimSpace(part); addr != "" {
			out = append(out, addr)
		}
	}
	return out
}

// authTenantDetail is the subset of auth-api's tenant record the alert needs. The
// auth.tenant.created event carries identity and plan fields but no contact details, so
// those are pulled from auth-api — the whole point of the alert is to be actionable
// without opening the admin console.
type authTenantDetail struct {
	Name         string         `json:"name"`
	Slug         string         `json:"slug"`
	ContactEmail string         `json:"contact_email"`
	ContactPhone string         `json:"contact_phone"`
	Website      string         `json:"website"`
	Country      string         `json:"country"`
	UseCase      string         `json:"use_case"`
	UseCases     []string       `json:"use_cases"`
	OrgSize      string         `json:"org_size"`
	Metadata     map[string]any `json:"metadata"`
}

// fetchTenantDetail best-effort loads the full tenant record. A failure is not fatal: the
// alert still goes out with whatever the event carried.
func (s *Subscriber) fetchTenantDetail(slug string) *authTenantDetail {
	if s.authAPI == "" || slug == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.authAPI+"/api/v1/tenants/by-slug/"+slug, nil)
	if err != nil {
		return nil
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		s.log.Warn("new_tenant_registered: tenant detail fetch failed", zap.String("slug", slug), zap.Error(err))
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	var d authTenantDetail
	if err := json.NewDecoder(resp.Body).Decode(&d); err != nil {
		return nil
	}
	return &d
}

// metaString pulls a string value out of the tenant metadata blob, where the signup flows
// stash channel-specific extras (ISP WhatsApp number, coverage area, org size, …).
func metaString(meta map[string]any, key string) string {
	if meta == nil {
		return ""
	}
	if v, ok := meta[key].(string); ok {
		return strings.TrimSpace(v)
	}
	return ""
}

// handleNewTenantRegistered emails the platform team whenever an organisation signs up, with
// enough contact detail to follow up directly. auth.tenant.created.
func (s *Subscriber) handleNewTenantRegistered(msg *nats.Msg) {
	to := s.platformAlertRecipients()
	if len(to) == 0 {
		_ = msg.Ack() // alert deliberately disabled
		return
	}

	var e struct {
		TenantID string `json:"tenant_id"`
		Payload  struct {
			TenantID     string `json:"tenant_id"`
			Name         string `json:"name"`
			Slug         string `json:"slug"`
			UseCase      string `json:"use_case"`
			SelectedPlan string `json:"selected_plan"`
			CreatedBy    string `json:"created_by"`
			Country      string `json:"country"`
			TaxPin       string `json:"tax_pin"`
			IsDemo       bool   `json:"is_demo"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(msg.Data, &e); err != nil {
		s.log.Warn("new_tenant_registered: unmarshal failed", zap.Error(err))
		_ = msg.Ack() // malformed payload will never parse — retrying is pointless
		return
	}

	tid := e.TenantID
	if tid == "" {
		tid = e.Payload.TenantID
	}
	slug := e.Payload.Slug
	if tid == "" && slug == "" {
		s.log.Warn("new_tenant_registered: event carries neither tenant_id nor slug")
		_ = msg.Ack()
		return
	}

	// A demo tenant is created by our own seed, not by a real signup — alerting on it would
	// page the team on every deploy.
	if e.Payload.IsDemo {
		s.log.Info("new_tenant_registered: skipping demo tenant", zap.String("slug", slug))
		_ = msg.Ack()
		return
	}

	name := e.Payload.Name
	data := map[string]any{
		"tenant_id":     tid,
		"tenant_slug":   slug,
		"tenant_name":   name,
		"use_case":      e.Payload.UseCase,
		"selected_plan": e.Payload.SelectedPlan,
		"registered_by": e.Payload.CreatedBy,
		"country":       e.Payload.Country,
		"tax_pin":       e.Payload.TaxPin,
		"registered_at": time.Now().UTC().Format("2006-01-02 15:04 MST"),
	}
	if s.cfg.AdminConsoleURL != "" && slug != "" {
		data["admin_link"] = strings.TrimRight(s.cfg.AdminConsoleURL, "/") + "/admin/tenants/" + slug
	}

	if d := s.fetchTenantDetail(slug); d != nil {
		if d.Name != "" {
			name = d.Name
			data["tenant_name"] = d.Name
		}
		data["contact_email"] = d.ContactEmail
		data["contact_phone"] = d.ContactPhone
		data["website"] = d.Website
		if d.Country != "" {
			data["country"] = d.Country
		}
		if d.UseCase != "" {
			data["use_case"] = d.UseCase
		}
		if len(d.UseCases) > 0 {
			data["use_cases"] = strings.Join(d.UseCases, ", ")
		}
		orgSize := d.OrgSize
		if orgSize == "" {
			orgSize = metaString(d.Metadata, "org_size")
		}
		data["org_size"] = orgSize
		// Channel-specific extras the signup flows stash in metadata (e.g. the ISP hotspot
		// flow records a WhatsApp number and coverage area but no contact_email/phone).
		data["whatsapp"] = metaString(d.Metadata, "isp_whatsapp")
		data["coverage_area"] = metaString(d.Metadata, "isp_coverage_area")
	}

	// Sent under the platform-owner tenant context (tid) rather than a customer tenant, so the
	// per-tenant preference gate can never suppress an internal ops alert.
	s.publish(tid, "email", "platform/new_tenant_registered", messaging.TargetPlatformAdmin, to, data)
	s.log.Info("new_tenant_registered alert dispatched",
		zap.String("tenant_id", tid), zap.String("slug", slug),
		zap.String("name", name), zap.Int("recipients", len(to)))
	_ = msg.Ack()
}

// handleSaleNotification sends the customer their POS sale receipt/invoice. Handles both
// pos.sale.finalized (automatic, on payment) and pos.sale.notification_requested (the explicit
// All-Sales "New Sale Notification" / receipt-share action). Dispatches by the requested channel
// (sms | email | whatsapp), falling back to SMS when the requested channel has no matching
// contact on file. No-ops when neither a phone nor an email was captured/supplied.
func (s *Subscriber) handleSaleNotification(msg *nats.Msg) {
	var envelope struct {
		Payload struct {
			TenantID           string  `json:"tenant_id"`
			OrderNumber        string  `json:"order_number"`
			CustomerPhone      string  `json:"customer_phone"`
			CustomerEmail      string  `json:"customer_email"`
			CustomerName       string  `json:"customer_name"`
			CrmContactID       string  `json:"crm_contact_id"`
			TotalAmount        float64 `json:"total_amount"`
			Currency           string  `json:"currency"`
			EtimsInvoiceNumber string  `json:"etims_invoice_number"`
			DownloadLink       string  `json:"download_link"`
			Channel            string  `json:"channel"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(msg.Data, &envelope); err != nil {
		s.log.Warn("sale_notification: unmarshal failed", zap.Error(err))
		_ = msg.Nak()
		return
	}
	p := envelope.Payload
	phone := strings.TrimSpace(p.CustomerPhone)
	email := strings.TrimSpace(p.CustomerEmail)
	// pos-api names a CRM-linked customer by crm_contact_id alone (plus, on a receipt request, a
	// phone or email the cashier typed for this send): the name, email and phone come from the
	// CRM. See needsCRMRecipient for when the automatic receipt asks.
	if p.TenantID != "" && needsCRMRecipient(msg.Subject, p.CrmContactID, phone, email) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		rec, lookupErr := saleRecipient(ctx, s.crmContacts, p.TenantID, p.CrmContactID,
			contacts.Recipient{Name: p.CustomerName, Email: email, Phone: phone})
		cancel()
		p.CustomerName, email, phone = rec.Name, rec.Email, rec.Phone
		if phone == "" && email == "" {
			if lookupErr != nil {
				retrySaleCRMLookup(msg, s.log, p.TenantID, p.CrmContactID)
				return
			}
			s.log.Info("sale receipt: linked contact has no email or phone in the CRM, receipt dropped",
				zap.String("tenant_id", p.TenantID), zap.String("crm_contact_id", p.CrmContactID))
			_ = msg.Ack()
			return
		}
	}
	// Nothing to send to (no customer contact captured on the sale) → ack and move on.
	if p.TenantID == "" || (phone == "" && email == "") {
		_ = msg.Ack()
		return
	}
	currency := p.Currency
	if currency == "" {
		currency = "KES"
	}

	data := map[string]any{
		"name":                 p.CustomerName,
		"customer_name":        p.CustomerName,
		"order_number":         p.OrderNumber,
		"total_amount":         p.TotalAmount,
		"total_display":        moneyfmt.Format(p.TotalAmount, currency),
		"currency":             currency,
		"etims_invoice_number": p.EtimsInvoiceNumber,
		"download_link":        strings.TrimSpace(p.DownloadLink),
	}
	// A customer at the till has usually never messaged the business on WhatsApp, so a free-form
	// send would only be delivered inside a 24h reply window. Receipt links live on the short-link
	// domain, so they go out with the approved pos_receipt_share_btn template (the short code is the
	// button suffix). A link on any other host keeps the interactive button, which only works inside
	// the window. Never a raw link in the text.
	waMeta := receiptShareWhatsApp(p.CustomerName, p.OrderNumber, p.TotalAmount, currency, p.DownloadLink)

	if msg.Subject == "pos.sale.finalized" {
		// Automatic receipt after every sale: email when the sale has an address. WhatsApp only for a
		// tenant that switched on "WhatsApp receipt after every sale" (pos/receipt_on_sale, an
		// optional type the worker's preferences gate keeps off by default), so no WhatsApp credit
		// is spent on every sale unless the business asked for it.
		if email != "" {
			s.publish(p.TenantID, "email", "pos/receipt_share", messaging.TargetCustomer, []string{email}, data)
		}
		if phone != "" {
			s.publishWithMetadata(p.TenantID, "whatsapp", "pos/receipt_on_sale", messaging.TargetCustomer, []string{phone}, data, waMeta)
		}
		_ = msg.Ack()
		return
	}

	// The cashier's "Send Notification": the channel pos-api resolved (email or WhatsApp; it refuses
	// unpaid WhatsApp before publishing). receiptChannel repeats the rule for older events.
	// A WhatsApp receipt also goes by email when the sale has an address, so a WhatsApp send that
	// fails or is skipped (no number of the tenant's own, credits) still reaches the customer.
	channel := receiptChannel(p.Channel, phone, email)
	if channel == "whatsapp" {
		s.publishWithMetadata(p.TenantID, "whatsapp", "pos/receipt_share", messaging.TargetCustomer, []string{phone}, data, waMeta)
		if email != "" {
			s.publish(p.TenantID, "email", "pos/receipt_share", messaging.TargetCustomer, []string{email}, data)
		}
	} else {
		s.publish(p.TenantID, "email", "pos/receipt_share", messaging.TargetCustomer, []string{email}, data)
	}
	s.log.Info("sale receipt notification dispatched",
		zap.String("tenant_id", p.TenantID), zap.String("order_number", p.OrderNumber), zap.String("channel", channel))
	_ = msg.Ack()
}

// inventory.stock.low is emailed by the worker's inventory consumer (cmd/worker/inventory_consumer.go),
// which reads the fields inventory-api sends and honours the tenant's alert settings. A second
// handler here sent a duplicate email with blank item details; it was removed on 12 November 2026.

func (s *Subscriber) handlePOReceived(msg *nats.Msg) {
	var envelope struct {
		Payload struct {
			TenantID      string  `json:"tenant_id"`
			PONumber      string  `json:"po_number"`
			SupplierName  string  `json:"supplier_name"`
			TotalAmount   float64 `json:"total_amount"`
			Currency      string  `json:"currency"`
			SupplierEmail string  `json:"supplier_email"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(msg.Data, &envelope); err != nil {
		s.log.Warn("po_received: unmarshal failed", zap.Error(err))
		_ = msg.Nak()
		return
	}
	p := envelope.Payload
	if p.TenantID == "" {
		_ = msg.Ack()
		return
	}
	// Notify the tenant's admins. This used to publish with no recipient at all, so every
	// po_received email was skipped as "no valid email recipients" (found 7 December 2026).
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	admins := s.tenantAdmins(ctx, p.TenantID)
	cancel()
	if len(admins) == 0 {
		s.log.Warn("po_received: tenant has no admin email", zap.String("tenant_id", p.TenantID), zap.String("po_number", p.PONumber))
	}
	s.alertTenant(p.TenantID, admins, "inventory/po_received", "Purchase order "+p.PONumber+" received", map[string]any{
		"po_number":     p.PONumber,
		"supplier_name": p.SupplierName,
		"total_amount":  p.TotalAmount,
		"currency":      p.Currency,
	})
	// Notify supplier if email available
	if p.SupplierEmail != "" {
		s.publish(p.TenantID, "email", "inventory/po_vendor_confirmation", messaging.TargetStaff, []string{p.SupplierEmail}, map[string]any{
			"po_number":     p.PONumber,
			"supplier_name": p.SupplierName,
			"total_amount":  p.TotalAmount,
			"currency":      p.Currency,
		})
	}
	s.log.Info("po_received notifications dispatched", zap.String("po_number", p.PONumber))
	_ = msg.Ack()
}

// handleTicketIssued emails the buyer their event ticket (code + branded PDF link with QR) when
// inventory issues a ticket on a paid order. tenant_id is on the envelope; ticket fields are in the
// payload (see inventory tickets.ticketPayload).
func (s *Subscriber) handleTicketIssued(msg *nats.Msg) {
	var envelope struct {
		TenantID string `json:"tenant_id"`
		Payload  struct {
			BuyerEmail string  `json:"buyer_email"`
			BuyerName  string  `json:"buyer_name"`
			Code       string  `json:"code"`
			TierName   string  `json:"tier_name"`
			Quantity   int     `json:"quantity"`
			TotalPrice float64 `json:"total_price"`
			Currency   string  `json:"currency"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(msg.Data, &envelope); err != nil {
		s.log.Warn("ticket_issued: unmarshal failed", zap.Error(err))
		_ = msg.Ack() // malformed — don't redeliver
		return
	}
	p := envelope.Payload
	if envelope.TenantID == "" || p.BuyerEmail == "" || p.Code == "" {
		// No recipient (e.g. issued before the buyer-contact propagation fix) — nothing to send.
		s.log.Info("ticket_issued: skipping (missing tenant/buyer_email/code)", zap.String("code", p.Code))
		_ = msg.Ack()
		return
	}
	invBase := os.Getenv("INVENTORY_API_URL")
	if invBase == "" {
		invBase = "https://inventoryapi.codevertexafrica.com"
	}
	ticketLink := fmt.Sprintf("%s/api/v1/%s/inventory/tickets/%s/pdf", strings.TrimRight(invBase, "/"), envelope.TenantID, p.Code)
	buyerName := personname.Full(p.BuyerName)
	s.publish(envelope.TenantID, "email", "events/ticket_issued", messaging.TargetCustomer, []string{p.BuyerEmail}, map[string]any{
		"buyer_name":  buyerName,
		"code":        p.Code,
		"tier_name":   p.TierName,
		"quantity":    p.Quantity,
		"total_price": p.TotalPrice,
		"currency":    p.Currency,
		"ticket_link": ticketLink,
	})
	s.log.Info("ticket_issued notification dispatched",
		zap.String("tenant_id", envelope.TenantID), zap.String("code", p.Code), zap.String("to", p.BuyerEmail))
	_ = msg.Ack()
}

// handleISPSubscriberCreated sends new ISP subscribers their connection credentials over SMS (and
// WhatsApp when a phone is present — the delivery-path gate skips WhatsApp if the tenant has no
// active subscription). isp.subscriber.created. tenant_id is on the envelope; subscriber fields are
// in the payload (see isp-billing subscriber.created publisher — field names listed in PR notes).
func (s *Subscriber) handleISPSubscriberCreated(msg *nats.Msg) {
	var e struct {
		TenantID string `json:"tenant_id"`
		Payload  struct {
			TenantID     string `json:"tenant_id"`
			CustomerName string `json:"customer_name"`
			Phone        string `json:"phone"`
			Username     string `json:"username"`
			Password     string `json:"password"`
			PackageName  string `json:"package_name"`
			PackageType  string `json:"package_type"`
			ExpiryAt     string `json:"expiry_at"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(msg.Data, &e); err != nil {
		s.log.Warn("isp_subscriber_created: unmarshal failed", zap.Error(err))
		_ = msg.Nak()
		return
	}
	tid := e.TenantID
	if tid == "" {
		tid = e.Payload.TenantID
	}
	if tid == "" || e.Payload.Phone == "" {
		s.log.Info("isp_subscriber_created: skipping (missing tenant/phone)", zap.String("username", e.Payload.Username))
		_ = msg.Ack()
		return
	}
	data := map[string]any{
		"customer_name": e.Payload.CustomerName,
		"username":      e.Payload.Username,
		"password":      e.Payload.Password,
		"package_name":  e.Payload.PackageName,
		"package_type":  e.Payload.PackageType,
		"expiry_at":     e.Payload.ExpiryAt,
	}
	s.publish(tid, "sms", "ispbilling/subscription_credentials", messaging.TargetCustomer, []string{e.Payload.Phone}, data)
	// Also WhatsApp (the delivery-path gate skips it if the tenant has no active WA subscription).
	// A new subscriber has never messaged the business, so this must be an approved template:
	// free-form text is only delivered inside a 24h reply window. Meta files any message that
	// carries a username or password as a login credential, so the WhatsApp text only confirms
	// the activation; the credentials stay in the SMS.
	s.publishWithMetadata(tid, "whatsapp", "ispbilling/subscription_credentials", messaging.TargetCustomer, []string{e.Payload.Phone}, data, map[string]any{
		"template_name": "ispbilling_subscription_activated_v1",
		"template_params": []string{
			personname.Full(e.Payload.CustomerName),
			nonEmpty(e.Payload.PackageName, "internet"),
			nonEmpty(e.Payload.PackageType, "package"),
			nonEmpty(e.Payload.ExpiryAt, "the end of your package period"),
		},
	})
	s.log.Info("isp_subscriber_created notifications dispatched", zap.String("tenant_id", tid), zap.String("username", e.Payload.Username))
	_ = msg.Ack()
}

// handleISPPaymentReceived notifies the customer (SMS + email) that their payment was received.
// isp.payment.received.
func (s *Subscriber) handleISPPaymentReceived(msg *nats.Msg) {
	var e struct {
		TenantID string `json:"tenant_id"`
		Payload  struct {
			TenantID     string  `json:"tenant_id"`
			CustomerName string  `json:"customer_name"`
			Phone        string  `json:"phone"`
			Email        string  `json:"email"`
			Amount       float64 `json:"amount"`
			Currency     string  `json:"currency"`
			PackageName  string  `json:"package_name"`
			ExpiryAt     string  `json:"expiry_at"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(msg.Data, &e); err != nil {
		s.log.Warn("isp_payment_received: unmarshal failed", zap.Error(err))
		_ = msg.Nak()
		return
	}
	tid := e.TenantID
	if tid == "" {
		tid = e.Payload.TenantID
	}
	if tid == "" {
		_ = msg.Ack()
		return
	}
	data := map[string]any{
		"customer_name": e.Payload.CustomerName,
		"amount":        e.Payload.Amount,
		"currency":      e.Payload.Currency,
		"package_name":  e.Payload.PackageName,
		"expiry_at":     e.Payload.ExpiryAt,
	}
	if e.Payload.Phone != "" {
		s.publish(tid, "sms", "ispbilling/payment_received", messaging.TargetCustomer, []string{e.Payload.Phone}, data)
	}
	if e.Payload.Email != "" {
		s.publish(tid, "email", "ispbilling/payment_received", messaging.TargetCustomer, []string{e.Payload.Email}, data)
	}
	if e.Payload.Phone == "" && e.Payload.Email == "" {
		s.log.Info("isp_payment_received: no phone/email to notify", zap.String("tenant_id", tid))
	}
	_ = msg.Ack()
}

// handleISPSubscriptionRenewed notifies the customer their subscription was renewed (SMS + email).
// isp.subscription.renewed.
func (s *Subscriber) handleISPSubscriptionRenewed(msg *nats.Msg) {
	var e struct {
		TenantID string `json:"tenant_id"`
		Payload  struct {
			TenantID     string `json:"tenant_id"`
			CustomerName string `json:"customer_name"`
			Phone        string `json:"phone"`
			Email        string `json:"email"`
			PackageName  string `json:"package_name"`
			PackageType  string `json:"package_type"`
			ExpiryAt     string `json:"expiry_at"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(msg.Data, &e); err != nil {
		s.log.Warn("isp_subscription_renewed: unmarshal failed", zap.Error(err))
		_ = msg.Nak()
		return
	}
	tid := e.TenantID
	if tid == "" {
		tid = e.Payload.TenantID
	}
	if tid == "" {
		_ = msg.Ack()
		return
	}
	data := map[string]any{
		"customer_name": e.Payload.CustomerName,
		"package_name":  e.Payload.PackageName,
		"package_type":  e.Payload.PackageType,
		"expiry_at":     e.Payload.ExpiryAt,
	}
	if e.Payload.Phone != "" {
		s.publish(tid, "sms", "ispbilling/subscription_renewal", messaging.TargetCustomer, []string{e.Payload.Phone}, data)
	}
	if e.Payload.Email != "" {
		s.publish(tid, "email", "ispbilling/subscription_renewal", messaging.TargetCustomer, []string{e.Payload.Email}, data)
	}
	_ = msg.Ack()
}

// handleISPSubscriptionExpiring warns the customer that their subscription is about to expire
// (SMS + email). isp.subscription.expiring.
func (s *Subscriber) handleISPSubscriptionExpiring(msg *nats.Msg) {
	var e struct {
		TenantID string `json:"tenant_id"`
		Payload  struct {
			TenantID      string `json:"tenant_id"`
			CustomerName  string `json:"customer_name"`
			Phone         string `json:"phone"`
			Email         string `json:"email"`
			PackageName   string `json:"package_name"`
			ExpiryAt      string `json:"expiry_at"`
			DaysRemaining int    `json:"days_remaining"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(msg.Data, &e); err != nil {
		s.log.Warn("isp_subscription_expiring: unmarshal failed", zap.Error(err))
		_ = msg.Nak()
		return
	}
	tid := e.TenantID
	if tid == "" {
		tid = e.Payload.TenantID
	}
	if tid == "" {
		_ = msg.Ack()
		return
	}
	data := map[string]any{
		"customer_name":  e.Payload.CustomerName,
		"package_name":   e.Payload.PackageName,
		"expiry_at":      e.Payload.ExpiryAt,
		"days_remaining": e.Payload.DaysRemaining,
	}
	if e.Payload.Phone != "" {
		s.publish(tid, "sms", "ispbilling/isp_subscription_expiring", messaging.TargetCustomer, []string{e.Payload.Phone}, data)
	}
	if e.Payload.Email != "" {
		s.publish(tid, "email", "ispbilling/isp_subscription_expiring", messaging.TargetCustomer, []string{e.Payload.Email}, data)
	}
	_ = msg.Ack()
}
