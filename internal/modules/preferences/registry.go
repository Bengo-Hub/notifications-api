// Package preferences implements per-tenant notification gating: every notification type
// (messaging.Message.TemplateID) is classified and individually toggleable per tenant.
//
//   - LOCKED types are security/credential-critical (password reset, OTP, welcome-with-
//     credentials) — always delivered, never toggleable.
//   - ESSENTIAL types default ON when a tenant has no explicit setting (transactional
//     customer/business communications: receipts, invoices, dunning, order lifecycle).
//   - OPTIONAL types default OFF unless the tenant explicitly enables them in settings
//     (engagement, informational alerts, status pings).
//
// Effective value resolution: locked → tenant ServiceConfig override → platform
// ServiceConfig default → registry class default. Unregistered template ids are essential
// (on by default) and still configurable: Catalog adds every template on disk to the
// settings list. Register a template here only to lock it, default it off, or give it a
// better label and group.
package preferences

// Class is the gating classification of a notification type.
type Class string

const (
	// ClassLocked notifications are always delivered and cannot be disabled.
	ClassLocked Class = "locked"
	// ClassEssential notifications default ON (deliver unless tenant disabled them).
	ClassEssential Class = "essential"
	// ClassOptional notifications default OFF (deliver only when tenant enabled them).
	ClassOptional Class = "optional"
)

// Type describes one notification type (keyed by the worker Message.TemplateID).
type Type struct {
	Key   string `json:"key"`   // TemplateID, e.g. "finance/payment_success"
	Label string `json:"label"` // human label for the settings UI
	Group string `json:"group"` // settings-UI grouping
	Class Class  `json:"class"`
	// Marketing marks a promotional message sent one at a time (not as a broadcast): the worker
	// drops recipients who opted out of the sender's marketing and adds an unsubscribe link
	// (cmd/worker marketing_optout.go). Class still decides whether the tenant has it switched on.
	Marketing bool `json:"marketing,omitempty"`
}

// ConfigKey returns the ServiceConfig key storing the enabled/disabled toggle for a template id.
func ConfigKey(templateID string) string {
	return "notifications.type." + templateID + ".enabled"
}

// ChannelsConfigKey returns the ServiceConfig key storing the tenant's chosen SUBSET of a
// template's available channels (comma-separated, e.g. "email,sms") — absence means "all
// available channels enabled", the pre-existing behavior before per-channel selection existed.
func ChannelsConfigKey(templateID string) string {
	return "notifications.type." + templateID + ".channels"
}

// Registry is the authoritative classification of every notification type the worker
// dispatches. Grouped to mirror the consumers in cmd/worker.
var Registry = []Type{
	// ── Account & security (LOCKED — never gated) ────────────────────────────
	{Key: "auth/welcome", Label: "Welcome / account created", Group: "Account & Security", Class: ClassLocked},
	{Key: "auth/password_reset", Label: "Password reset", Group: "Account & Security", Class: ClassLocked},
	{Key: "auth/otp_verification", Label: "One-time passcodes (OTP)", Group: "Account & Security", Class: ClassLocked},
	{Key: "auth/otp", Label: "One-time passcodes on WhatsApp", Group: "Account & Security", Class: ClassLocked},

	// ── Hospital (LOCKED — Joint Commission National Patient Safety Goal alert; a
	//    critical lab value must always reach the ordering clinician) ────────────
	{Key: "hospital/lab_order_critical_result", Label: "Critical lab result alert", Group: "Hospital", Class: ClassLocked},

	// ── WhatsApp Inbox (push fan-out when a new customer message arrives) ────────
	{Key: "whatsapp/new_message", Label: "New WhatsApp message (push)", Group: "WhatsApp Inbox", Class: ClassEssential},

	// ── MarketFlow WhatsApp notices (sent from the platform number; marketflow-api tags each
	//    with preference_key "marketflow/<kind>_whatsapp"). The weekly summary is a report, not
	//    an action, so WhatsApp is off by default (owner 2026-11-24); email always goes out.
	{Key: "marketflow/weekly_summary_whatsapp", Label: "MarketFlow weekly summary on WhatsApp", Group: "MarketFlow", Class: ClassOptional},
	{Key: "marketflow/daily_brief_whatsapp", Label: "MarketFlow daily brief on WhatsApp", Group: "MarketFlow", Class: ClassEssential},
	{Key: "marketflow/video_ready_whatsapp", Label: "MarketFlow video ready on WhatsApp", Group: "MarketFlow", Class: ClassEssential},
	{Key: "marketflow/publish_result_whatsapp", Label: "MarketFlow post published on WhatsApp", Group: "MarketFlow", Class: ClassEssential},
	{Key: "marketflow/integration_reconnect_whatsapp", Label: "MarketFlow reconnect an account on WhatsApp", Group: "MarketFlow", Class: ClassEssential},

	// ── Billing & payments ───────────────────────────────────────────────────
	{Key: "finance/payment_success", Label: "Payment successful", Group: "Billing & Payments", Class: ClassEssential},
	{Key: "finance/payment_failed", Label: "Payment failed", Group: "Billing & Payments", Class: ClassEssential},
	{Key: "finance/payment_receipt", Label: "Payment receipt", Group: "Billing & Payments", Class: ClassEssential},
	{Key: "finance/refund_completed", Label: "Refund completed", Group: "Billing & Payments", Class: ClassEssential},
	{Key: "finance/refund_notice", Label: "Refund notice to named staff (push)", Group: "Billing & Payments", Class: ClassEssential},
	{Key: "finance/invoice_sent", Label: "Invoice issued", Group: "Billing & Payments", Class: ClassEssential},
	{Key: "finance/invoice_overdue", Label: "Invoice overdue reminder", Group: "Billing & Payments", Class: ClassEssential},
	{Key: "finance/payout_completed", Label: "Payout completed", Group: "Billing & Payments", Class: ClassOptional},
	// On by default: they only go out for a budget the tenant has made and approved.
	{Key: "finance/budget_threshold", Label: "Budget almost used up", Group: "Billing & Payments", Class: ClassEssential},
	{Key: "finance/sales_behind_target", Label: "Sales behind the target", Group: "Billing & Payments", Class: ClassEssential},

	// ── Subscription lifecycle ───────────────────────────────────────────────
	{Key: "subscription/grace_reminder", Label: "Grace-period reminder", Group: "Subscription", Class: ClassEssential},
	{Key: "subscription/credits_auto_topup_failed", Label: "Auto top-up switched off", Group: "Subscription", Class: ClassEssential},
	{Key: "subscription/email_renewal_due", Label: "Email hosting renewal due", Group: "Subscription", Class: ClassEssential},
	{Key: "platform/plan_expiry_warning", Label: "Plan expiry warning", Group: "Subscription", Class: ClassEssential},
	// Internal platform-ops alert (goes to Codevertex staff, never to a tenant), so it is
	// LOCKED — a tenant toggling their own preferences must not be able to switch off the
	// notice that tells us they exist.
	{Key: "platform/new_tenant_registered", Label: "New tenant registered (platform ops)", Group: "Account & Security", Class: ClassLocked},
	// Platform-ops alert: PayHero refuses payments until an account's service wallet is topped up.
	{Key: "platform/payhero_service_wallet_short", Label: "PayHero service wallet needs a top up (platform ops)", Group: "Account & Security", Class: ClassLocked},
	// Payment provider outage and recovery: ops alerts are locked; the tenant notes are essential
	// (they explain late confirmations, so customers are not told to pay twice).
	{Key: "platform/gateway_degraded", Label: "Payment provider delayed (platform ops)", Group: "Account & Security", Class: ClassLocked},
	{Key: "platform/gateway_recovered", Label: "Payment provider recovered (platform ops)", Group: "Account & Security", Class: ClassLocked},
	// Outage tickets to the provider's support desk (an outside address, ops in copy): never muted.
	{Key: "platform/gateway_provider_ticket", Label: "Outage ticket to the payment provider's support", Group: "Account & Security", Class: ClassLocked},
	{Key: "platform/gateway_provider_ticket_resolved", Label: "Outage ticket resolved, to the payment provider's support", Group: "Account & Security", Class: ClassLocked},
	{Key: "finance/payments_delayed", Label: "Payments are delayed by the provider", Group: "Billing & Payments", Class: ClassEssential},
	{Key: "finance/payments_restored", Label: "Payments back to normal", Group: "Billing & Payments", Class: ClassEssential},
	// Platform-ops alert: a visitor sent the codevertexafrica.com contact form.
	{Key: "platform/website_enquiry", Label: "New website enquiry (platform ops)", Group: "Account & Security", Class: ClassLocked},
	// Platform-ops alert: auth-api saved an integration request (website, Vera or tenant portal).
	{Key: "platform/etims_integration_request", Label: "New integration request (platform ops)", Group: "Account & Security", Class: ClassLocked},
	// Platform-ops reports: Hadia's daily and weekly health (hadia.ops.health_daily and _weekly).
	{Key: "platform/hadia_health_daily", Label: "Hadia daily health report (platform ops)", Group: "Account & Security", Class: ClassLocked},
	{Key: "platform/hadia_health_weekly", Label: "Hadia weekly health report (platform ops)", Group: "Account & Security", Class: ClassLocked},
	// Platform-ops alerts: treasury's escrow reconciliation found a wallet short of its pots, and its recovery.
	{Key: "platform/escrow_shortfall", Label: "Escrow wallet shortfall (platform ops)", Group: "Account & Security", Class: ClassLocked},
	{Key: "platform/escrow_recovered", Label: "Escrow wallet recovered (platform ops)", Group: "Account & Security", Class: ClassLocked},
	// Platform-ops alerts: a payout with no final answer, tax pages the source watch cannot read, and an
	// event a service gave up on.
	{Key: "finance/payout_unresolved", Label: "Payout needs checking (platform ops)", Group: "Account & Security", Class: ClassLocked},
	{Key: "finance/tax_sources_failing", Label: "Tax pages that cannot be read (platform ops)", Group: "Account & Security", Class: ClassLocked},
	{Key: "platform/outbox_parked", Label: "Event a service could not deliver (platform ops)", Group: "Account & Security", Class: ClassLocked},
	// Platform-ops alerts from projects-api QA acceptance on a Codevertex service session.
	{Key: "platform/qa_result_failed", Label: "QA blocking failure on a platform session (platform ops)", Group: "Account & Security", Class: ClassLocked},
	{Key: "platform/qa_session_update", Label: "QA platform session closed or decided (platform ops)", Group: "Account & Security", Class: ClassLocked},
	// Billing notices about the tenant's own Codevertex subscription are transactional: a renewal is
	// also the confirmation of the payment that renewed it. Optional (off by default) meant no tenant
	// ever got one (10 November 2026), so they default on like the other billing notices.
	{Key: "subscription/subscription_created", Label: "Subscription created", Group: "Subscription", Class: ClassEssential},
	{Key: "subscription/subscription_renewed", Label: "Subscription renewed", Group: "Subscription", Class: ClassEssential},
	{Key: "subscription/subscription_upgraded", Label: "Subscription upgraded", Group: "Subscription", Class: ClassEssential},
	{Key: "subscription/subscription_downgraded", Label: "Subscription downgraded", Group: "Subscription", Class: ClassEssential},
	{Key: "subscription/subscription_cancelled", Label: "Subscription cancelled", Group: "Subscription", Class: ClassEssential},
	{Key: "subscription/subscription_expired", Label: "Access blocked after grace", Group: "Subscription", Class: ClassEssential},
	{Key: "subscription/upgrade_trial_started", Label: "Upgrade trial started", Group: "Subscription", Class: ClassEssential},
	{Key: "subscription/upgrade_trial_ending", Label: "Upgrade trial ending", Group: "Subscription", Class: ClassEssential},
	{Key: "subscription/upgrade_trial_ended", Label: "Upgrade trial ended", Group: "Subscription", Class: ClassEssential},
	{Key: "subscription/plan_change_scheduled", Label: "Plan change scheduled", Group: "Subscription", Class: ClassEssential},
	{Key: "subscription/account_notice", Label: "Payment required and inactive account notices", Group: "Subscription", Class: ClassEssential},

	// ── Orders (customer-facing lifecycle) ───────────────────────────────────
	{Key: "ordering/order_placed", Label: "Order placed confirmation", Group: "Orders", Class: ClassEssential},
	{Key: "ordering/order_accepted", Label: "Order accepted by the outlet", Group: "Orders", Class: ClassEssential},
	{Key: "ordering/order_ready", Label: "Order ready", Group: "Orders", Class: ClassEssential},
	{Key: "ordering/order_for_pickup", Label: "Order ready for pickup", Group: "Orders", Class: ClassEssential},
	{Key: "ordering/order_out_for_delivery", Label: "Order out for delivery", Group: "Orders", Class: ClassEssential},
	{Key: "ordering/order_delivered", Label: "Order delivered", Group: "Orders", Class: ClassEssential},
	{Key: "ordering/order_completed", Label: "Order complete (collected or dine-in)", Group: "Orders", Class: ClassEssential},
	{Key: "ordering/order_cancelled", Label: "Order cancelled", Group: "Orders", Class: ClassEssential},
	{Key: "ordering/order_changed", Label: "Order changed by the outlet", Group: "Orders", Class: ClassEssential},
	{Key: "ordering/order_refunded", Label: "Order refund sent", Group: "Orders", Class: ClassEssential},
	{Key: "ordering/order_scheduled", Label: "Order scheduled", Group: "Orders", Class: ClassEssential},
	{Key: "ordering/new_order_tenant", Label: "New-order staff alert", Group: "Orders", Class: ClassEssential},
	{Key: "ordering/delivery_failed_tenant", Label: "Delivery failed staff alert", Group: "Orders", Class: ClassEssential},

	// ── POS ──────────────────────────────────────────────────────────────────
	// ── Maskani (property platform; SMS to owners, occupants, visitors) ─────
	{Key: "maskani/bill_issued", Label: "Estate bill issued", Group: "Property", Class: ClassEssential},
	{Key: "maskani/payment_received", Label: "Estate payment receipt", Group: "Property", Class: ClassEssential},
	{Key: "maskani/visitor_pass", Label: "Visitor gate code", Group: "Property", Class: ClassEssential},
	{Key: "maskani/visitor_arrived", Label: "Visitor arrived at the gate", Group: "Property", Class: ClassEssential},
	{Key: "maskani/walk_in_request", Label: "Walk-in visitor approval", Group: "Property", Class: ClassEssential},
	{Key: "maskani/portal_invite", Label: "Owner portal invitation", Group: "Property", Class: ClassEssential},
	{Key: "maskani/contract_activated", Label: "Sale agreement active", Group: "Property", Class: ClassEssential},
	{Key: "maskani/contract_fully_paid", Label: "Sale agreement fully paid", Group: "Property", Class: ClassEssential},
	{Key: "maskani/incident_alert", Label: "Urgent security incident", Group: "Property", Class: ClassEssential},
	{Key: "maskani/work_order_sla_breached", Label: "Work order past SLA", Group: "Property", Class: ClassOptional},
	{Key: "maskani/vendor_document_expiring", Label: "Vendor document expiring", Group: "Property", Class: ClassOptional},
	{Key: "maskani/notice", Label: "Estate notices", Group: "Property", Class: ClassEssential},

	// ── Hadia (gift registry; owners and guests) ────────────────────────────
	{Key: "hadia/registry_published", Label: "Registry is live", Group: "Gift registry", Class: ClassEssential},
	{Key: "hadia/reservation_created", Label: "Gift reservation and manage link", Group: "Gift registry", Class: ClassEssential},
	{Key: "hadia/reservation_owner_alert", Label: "A guest reserved a gift", Group: "Gift registry", Class: ClassEssential},
	{Key: "hadia/legal_updated", Label: "Changes to Hadia's terms and privacy notice", Group: "Gift registry", Class: ClassEssential},
	{Key: "hadia/staff_invited", Label: "Your invitation to the Hadia team", Group: "Gift registry", Class: ClassEssential},
	{Key: "hadia/reservation_purchased_owner", Label: "A guest bought a gift (confirm it arrived)", Group: "Gift registry", Class: ClassEssential},
	{Key: "hadia/item_link_changed", Label: "A shop changed a gift's price or removed its page", Group: "Gift registry", Class: ClassEssential},
	{Key: "hadia/reservation_reminder", Label: "Gift reservation ending soon", Group: "Gift registry", Class: ClassEssential},
	{Key: "hadia/reservation_released", Label: "Gift reservation ended", Group: "Gift registry", Class: ClassEssential},
	{Key: "hadia/reservation_released_owner", Label: "A guest let a reserved gift go", Group: "Gift registry", Class: ClassEssential},
	{Key: "hadia/reservation_assigned", Label: "The hosts reserved a gift for you", Group: "Gift registry", Class: ClassEssential},
	{Key: "hadia/reservation_moved", Label: "The hosts changed your reserved gift", Group: "Gift registry", Class: ClassEssential},
	{Key: "hadia/fund_milestone", Label: "A gift or fund reached 50, 75 or 100 per cent", Group: "Gift registry", Class: ClassOptional},
	{Key: "hadia/fund_over_target", Label: "A gift or fund passed its target", Group: "Gift registry", Class: ClassOptional},
	{Key: "hadia/funds_behind", Label: "Gifts behind their target near or after the event", Group: "Gift registry", Class: ClassOptional},
	{Key: "hadia/payout_destination_changed", Label: "Payout number changed (security alert)", Group: "Gift registry", Class: ClassEssential},
	{Key: "hadia/case_opened", Label: "New case in the exception queue (staff)", Group: "Gift registry", Class: ClassEssential},
	{Key: "hadia/case_summary", Label: "Daily exception queue summary (staff)", Group: "Gift registry", Class: ClassEssential},
	{Key: "hadia/finance_alert", Label: "Commission sweep alert (staff)", Group: "Gift registry", Class: ClassEssential},
	{Key: "hadia/registry_moderated", Label: "Staff changed a registry", Group: "Gift registry", Class: ClassEssential},
	{Key: "hadia/privacy_requested", Label: "New data request (staff)", Group: "Gift registry", Class: ClassEssential},
	{Key: "hadia/privacy_completed", Label: "Data request updated", Group: "Gift registry", Class: ClassEssential},
	{Key: "hadia/gift_receipt", Label: "Gift receipt", Group: "Gift registry", Class: ClassEssential},
	// On by default; each registry owner switches it off in Hadia (auto_thank).
	{Key: "hadia/gift_thankyou", Label: "Thank-you for a bought gift", Group: "Gift registry", Class: ClassEssential},
	// Owner gift alerts are on by default (8 November 2026): each owner already chooses one message per
	// gift or a daily summary in Hadia, and hadia-api sends only the one chosen. As optional (off unless
	// the tenant switched them on) every gift alert was dropped, whatever the owner chose.
	{Key: "hadia/gift_owner_alert", Label: "You received a gift", Group: "Gift registry", Class: ClassEssential},
	// The daily summary an owner chose instead of one message per gift (N3); same class as the alert
	// it replaces, so a tenant that switched owner alerts off gets neither.
	{Key: "hadia/owner_gift_digest", Label: "Daily gift summary", Group: "Gift registry", Class: ClassEssential},
	{Key: "hadia/payout_completed", Label: "Payout sent", Group: "Gift registry", Class: ClassEssential},
	{Key: "hadia/payout_delayed", Label: "Payout delayed", Group: "Gift registry", Class: ClassEssential},
	{Key: "hadia/payout_declined", Label: "Payout not made", Group: "Gift registry", Class: ClassEssential},
	{Key: "hadia/payout_unconfirmed", Label: "Payout being checked", Group: "Gift registry", Class: ClassEssential},
	{Key: "hadia/payout_part_paid", Label: "Part of a payout paid", Group: "Gift registry", Class: ClassEssential},
	// A registry closed at expiry with money owed and no verified payout number: nothing can be paid
	// until the owner adds one, so the notice is essential.
	{Key: "hadia/payout_number_needed", Label: "Add a payout number to receive your gifts", Group: "Gift registry", Class: ClassEssential},
	{Key: "hadia/registry_cancelled", Label: "Registry cancelled", Group: "Gift registry", Class: ClassEssential},
	{Key: "hadia/registry_closed", Label: "Registry closed", Group: "Gift registry", Class: ClassEssential},
	{Key: "hadia/refund_pending", Label: "Gift being refunded", Group: "Gift registry", Class: ClassEssential},
	{Key: "hadia/refund_unfunded", Label: "Gift that could not be refunded", Group: "Gift registry", Class: ClassEssential},
	{Key: "hadia/refund_shortfall", Label: "Gifts short on a cancelled registry", Group: "Gift registry", Class: ClassEssential},
	{Key: "hadia/refund_completed", Label: "Gift refunded", Group: "Gift registry", Class: ClassEssential},
	{Key: "hadia/premium_activated", Label: "Premium on", Group: "Gift registry", Class: ClassEssential},
	// Gift Hadia (Sprint 20). The reward notice confirms a change to what the owner pays, not a
	// promotion, so it is essential; the spike is a staff abuse alert.
	{Key: "hadia/referral_rewarded", Label: "Your commission is lower after a referral", Group: "Gift registry", Class: ClassEssential},
	{Key: "hadia/referral_spike", Label: "Gift Hadia referrer gained many rewards in a week (staff)", Group: "Gift registry", Class: ClassEssential},

	// ── The Nook (guest house site on its own domain; sends through the REST API) ─
	// The review request is on by default too: The Nook's site sends it once after check-out, and the
	// guest can stop it from the message itself (MARKETING template with "Stop promotions").
	{Key: "the_nook/booking_confirmed", Label: "Booking confirmed", Group: "Bookings", Class: ClassEssential},
	{Key: "the_nook/arrival_reminder", Label: "Arrival reminder", Group: "Bookings", Class: ClassEssential},
	{Key: "the_nook/review_request", Label: "Review request after check-out", Group: "Bookings", Class: ClassEssential},
	// Sent by the owner from the panel, only to guests who agreed to hear from us. On by default
	// because the owner sends it on purpose; a guest's unsubscribe or STOP still stops it.
	{Key: "the_nook/year_in_review", Label: "Year in Review for guests", Group: "Bookings", Class: ClassEssential, Marketing: true},

	{Key: "pos/receipt_on_sale", Label: "WhatsApp receipt after every sale", Group: "POS", Class: ClassOptional},
	{Key: "pos/pos_payment_receipt", Label: "Payment received (sent from View Payments)", Group: "POS", Class: ClassEssential},
	{Key: "pos/return_completed", Label: "Refund processed", Group: "POS", Class: ClassEssential},
	{Key: "pos/layaway_payment_due", Label: "Layaway payment due tomorrow", Group: "POS", Class: ClassEssential},
	{Key: "pos/hotel_check_in", Label: "Hotel check-in", Group: "POS", Class: ClassOptional},
	{Key: "pos/hotel_check_out", Label: "Hotel check-out", Group: "POS", Class: ClassOptional},
	{Key: "pos/loyalty_points_earned", Label: "Loyalty points earned", Group: "POS", Class: ClassOptional},
	{Key: "pos/loyalty_tier_upgraded", Label: "Loyalty tier upgraded", Group: "POS", Class: ClassOptional},
	{Key: "pos/loyalty_referral_earned", Label: "Loyalty referral bonus", Group: "POS", Class: ClassOptional},

	// ── Events / ticketing ───────────────────────────────────────────────────
	{Key: "events/ticket_issued", Label: "Event ticket issued", Group: "Events", Class: ClassEssential},

	// ── Library ──────────────────────────────────────────────────────────────
	{Key: "library/member_welcome", Label: "Member welcome", Group: "Library", Class: ClassEssential},
	{Key: "library/overdue_notice", Label: "Overdue notice", Group: "Library", Class: ClassEssential},
	{Key: "library/hold_ready", Label: "Hold ready for pickup", Group: "Library", Class: ClassEssential},
	{Key: "library/fine_assessed", Label: "Fine assessed", Group: "Library", Class: ClassEssential},
	{Key: "library/fine_paid_receipt", Label: "Fine paid receipt", Group: "Library", Class: ClassEssential},
	{Key: "library/membership_fee_due", Label: "Membership fee due", Group: "Library", Class: ClassEssential},
	{Key: "library/ebook_expired", Label: "E-book loan expired", Group: "Library", Class: ClassOptional},
	{Key: "library/hold_expired", Label: "Hold expired", Group: "Library", Class: ClassOptional},
	{Key: "library/loan_recalled", Label: "Loan recalled", Group: "Library", Class: ClassOptional},
	{Key: "library/serial_issue_late", Label: "Serial issue late", Group: "Library", Class: ClassOptional},

	// ── Logistics / riders ───────────────────────────────────────────────────
	{Key: "logistics/rider_invite", Label: "Rider invite (credentials)", Group: "Logistics", Class: ClassEssential},
	{Key: "logistics/rider_account", Label: "Internal rider account (sign-in details)", Group: "Logistics", Class: ClassEssential},
	{Key: "logistics/vehicle_insurance_expiring", Label: "Vehicle insurance expiring (rider and business)", Group: "Logistics", Class: ClassEssential},
	{Key: "logistics/vehicle_insurance_expired", Label: "Vehicle insurance expired (rider and business)", Group: "Logistics", Class: ClassEssential},
	{Key: "logistics/rider_onboarding_approved", Label: "Rider onboarding approved", Group: "Logistics", Class: ClassEssential},
	// Customer delivery emails from logistics task events (cmd/worker/delivery_consumer.go). The
	// rider's own job alert is logistics/rider_job_assigned.
	{Key: "logistics/delivery_assigned", Label: "Delivery assigned (customer)", Group: "Logistics", Class: ClassEssential},
	{Key: "logistics/delivery_failed", Label: "Delivery failed (customer)", Group: "Logistics", Class: ClassEssential},
	{Key: "logistics/delivery_en_route", Label: "Delivery on its way (customer)", Group: "Logistics", Class: ClassOptional},
	{Key: "logistics/delivery_completed", Label: "Delivery completed (customer)", Group: "Logistics", Class: ClassOptional},
	{Key: "logistics/rider_kyc_submitted", Label: "Rider KYC submitted", Group: "Logistics", Class: ClassOptional},
	{Key: "logistics/rider_suspended", Label: "Rider suspended", Group: "Logistics", Class: ClassOptional},
	{Key: "logistics/rider_rejected", Label: "Rider rejected", Group: "Logistics", Class: ClassOptional},
	{Key: "logistics/rider_expired", Label: "Rider invite expired", Group: "Logistics", Class: ClassOptional},

	// ── Inventory alerts (also source-gated by the publishing service's own toggle) ──
	{Key: "inventory/low_stock_alert", Label: "Low stock alert", Group: "Inventory", Class: ClassOptional},
	{Key: "inventory/stock_out", Label: "Stock-out alert", Group: "Inventory", Class: ClassOptional},
	// Purchase order emails are off unless a tenant asks for them (owner, 17 December 2026): a busy
	// shop receives many orders a day and its admins got an email for each.
	{Key: "inventory/po_received", Label: "Purchase order received (admins)", Group: "Inventory", Class: ClassOptional},
	{Key: "inventory/purchase_order_approved", Label: "Purchase order approved", Group: "Inventory", Class: ClassOptional},
	{Key: "inventory/po_vendor_confirmation", Label: "Purchase order received (supplier)", Group: "Inventory", Class: ClassOptional},

	// ── Support / projects / education ───────────────────────────────────────
	{Key: "ticketing/ticket_assigned", Label: "Support ticket assigned", Group: "Support & Projects", Class: ClassOptional},
	{Key: "ticketing/ticket_resolved", Label: "Support ticket resolved", Group: "Support & Projects", Class: ClassOptional},
	// To the person who raised a ticket: the receipt and an agent's reply are the conversation
	// itself, so they default on; a status change that needs them (waiting for their reply,
	// closed, cancelled, reopened) is optional like the resolved notice.
	{Key: "ticketing/ticket_created", Label: "Support request received", Group: "Support & Projects", Class: ClassEssential},
	{Key: "ticketing/ticket_reply", Label: "Reply on your support ticket", Group: "Support & Projects", Class: ClassEssential},
	{Key: "ticketing/ticket_status_changed", Label: "Support ticket status update", Group: "Support & Projects", Class: ClassOptional},
	{Key: "ticketing/ticket_sla_breached", Label: "Support ticket past its SLA", Group: "Support & Projects", Class: ClassOptional},
	// A mention is direct work for one agent, so it defaults on like projects/task_mentioned. A
	// merge tells the requester their ticket number changed and where replies now go, so it
	// defaults on like the receipt. The SLA warning and the escalation are agent alerts in the
	// same class as the breach and assignment alerts.
	{Key: "ticketing/ticket_mentioned", Label: "Mentioned on a support ticket", Group: "Support & Projects", Class: ClassEssential},
	{Key: "ticketing/ticket_merged", Label: "Support request merged into another ticket", Group: "Support & Projects", Class: ClassEssential},
	{Key: "ticketing/sla_breach_warning", Label: "Support ticket close to its SLA", Group: "Support & Projects", Class: ClassOptional},
	{Key: "ticketing/ticket_escalated", Label: "Support ticket escalated", Group: "Support & Projects", Class: ClassOptional},
	// The satisfaction survey after a resolve. On by default so a tenant gets ratings without a
	// setup step, and toggleable (essential, not locked) so a tenant can stop sending surveys.
	{Key: "ticketing/ticket_csat_survey", Label: "Support satisfaction survey", Group: "Support & Projects", Class: ClassEssential},
	{Key: "projects/project_milestone_reached", Label: "Project milestone reached", Group: "Support & Projects", Class: ClassOptional},
	// Task notices to one teammate (projects-api project.task.mentioned and project.task.assigned).
	// Essential: a mention or an assignment is direct work for that person, so it is on by default
	// (as in other work tools); a tenant or the user can still turn it off.
	{Key: "projects/task_mentioned", Label: "Mentioned in a task comment", Group: "Support & Projects", Class: ClassEssential},
	{Key: "projects/task_assigned", Label: "Task assigned to you", Group: "Support & Projects", Class: ClassEssential},
	// Client portal notices (projects-api sprint 14). The invite is the only way in for a firm's
	// client, a review request waits on the client, and a decision unblocks or redirects the team,
	// so all four default on like the task notices.
	{Key: "projects/client_invited", Label: "Client portal invitation", Group: "Support & Projects", Class: ClassEssential},
	{Key: "projects/milestone_ready_for_review", Label: "Milestone ready for your review", Group: "Support & Projects", Class: ClassEssential},
	{Key: "projects/milestone_approved", Label: "Client approved a milestone", Group: "Support & Projects", Class: ClassEssential},
	{Key: "projects/milestone_changes_requested", Label: "Client asked for milestone changes", Group: "Support & Projects", Class: ClassEssential},
	// Client thread and change request notices (projects-api, 2026-11-17). A message on the client
	// thread is the conversation itself (like a ticket reply), a change request waits on its
	// approvers, and a decision settles the requester's work, so all four default on.
	{Key: "projects/client_thread_posted", Label: "Client wrote on the client thread", Group: "Support & Projects", Class: ClassEssential},
	{Key: "projects/client_thread_replied", Label: "Reply on your project's client thread", Group: "Support & Projects", Class: ClassEssential},
	{Key: "projects/change_request_review_requested", Label: "Change request waiting for your approval", Group: "Support & Projects", Class: ClassEssential},
	{Key: "projects/change_request_decided", Label: "Your change request was approved or rejected", Group: "Support & Projects", Class: ClassEssential},
	// A status automation's notify action. Essential, not optional: the people are named by
	// whoever set up the rule, so it is a notice addressed to them like a mention or an
	// assignment; optional here means a broadcast alert that defaults off (milestone reached,
	// ticket status), and a default off would make a configured rule silently send nothing.
	{Key: "projects/task_automation_notice", Label: "Task automation notice", Group: "Support & Projects", Class: ClassEssential},
	// Status report and tender notices (projects-api sprint 7, 2026-11-17). A shared report is
	// addressed to the firm's client, and each tender notice goes to the people who must act on it
	// (the reviewer, the assignee, the committee), so all default on like the change request notices.
	{Key: "projects/status_report_shared", Label: "Status report shared with you", Group: "Support & Projects", Class: ClassEssential},
	{Key: "projects/tender_go_decision", Label: "Bid decision on a tender", Group: "Support & Projects", Class: ClassEssential},
	{Key: "projects/tender_section_review", Label: "Tender section waiting for your review", Group: "Support & Projects", Class: ClassEssential},
	{Key: "projects/tender_section_reviewed", Label: "Your tender section was reviewed", Group: "Support & Projects", Class: ClassEssential},
	{Key: "projects/tender_won", Label: "Tender won", Group: "Support & Projects", Class: ClassEssential},
	{Key: "projects/tender_lost", Label: "Tender lost", Group: "Support & Projects", Class: ClassEssential},
	{Key: "projects/tender_converted", Label: "Won tender turned into a project", Group: "Support & Projects", Class: ClassEssential},
	// The weekly digest is essential, not optional, by the registry's own rule for a notice the
	// source service already switches (hadia/owner_gift_digest, task_automation_notice): projects-api
	// sends it only to people with something to act on, and a tenant turns it off in Projects settings
	// (tenant_settings "digest"). As optional it would default off here while on in Projects, and
	// every digest would be dropped silently, the Hadia gift alert failure of 8 November 2026.
	{Key: "projects/digest_weekly", Label: "Weekly projects digest", Group: "Support & Projects", Class: ClassEssential},
	// QA acceptance (projects-api project.qa.*): the invite is the only way in, and a blocking failure
	// or a decision stops or settles the work, so all four default on.
	{Key: "qa/invite", Label: "QA session invitation", Group: "Support & Projects", Class: ClassEssential},
	{Key: "qa/result_failed", Label: "QA blocking failure recorded", Group: "Support & Projects", Class: ClassEssential},
	{Key: "qa/session_closed", Label: "QA session closed", Group: "Support & Projects", Class: ClassEssential},
	{Key: "qa/session_decided", Label: "QA session accepted or rejected", Group: "Support & Projects", Class: ClassEssential},
	{Key: "digitika/enrollment_confirmed", Label: "Enrollment confirmed", Group: "Education", Class: ClassEssential},
	{Key: "digitika/installment_receipt", Label: "Installment receipt", Group: "Education", Class: ClassEssential},
	{Key: "digitika/installment_reminder", Label: "Installment reminder and overdue notice", Group: "Education", Class: ClassEssential},
	{Key: "digitika/portal_account", Label: "Student or parent portal account", Group: "Education", Class: ClassEssential},
	{Key: "digitika/certificate_issued", Label: "Certificate issued", Group: "Education", Class: ClassEssential},
	{Key: "digitika/badge_awarded", Label: "Badge or milestone earned", Group: "Education", Class: ClassEssential},
	{Key: "digitika/project_marked", Label: "Project marked by the instructor", Group: "Education", Class: ClassEssential},
	{Key: "digitika/contact_form_reply", Label: "Contact form acknowledgement", Group: "Education", Class: ClassEssential},

	// The WhatsApp copies of the ERP's notices. An approval's e-mail is the generic one below, the
	// reminder to file is a letter.
	{Key: "hrm/approval_requested", Label: "ERP request waiting for your approval", Group: "HR & Payroll", Class: ClassEssential},
	{Key: "hrm/approval_decided", Label: "Your ERP request was approved or rejected", Group: "HR & Payroll", Class: ClassEssential},
	{Key: "hrm/tax_return_reminder", Label: "Reminder to file your tax return", Group: "HR & Payroll", Class: ClassEssential},

	// ── Generic passthrough (ERP payslips/vouchers/HR mail and other raw branded
	//    sends route through this shared template) ─────────────────────────────
	{Key: "shared/generic_notification", Label: "Business emails (raw sends)", Group: "General", Class: ClassEssential},
	{Key: "erp/letter", Label: "Payslips, vouchers and other letters from the ERP", Group: "HR & Payroll", Class: ClassEssential},
}

// registryByKey indexes Registry for lookups.
var registryByKey = func() map[string]Type {
	m := make(map[string]Type, len(Registry))
	for _, t := range Registry {
		m[t.Key] = t
	}
	return m
}()

// Lookup returns the registered type for a template id.
func Lookup(templateID string) (Type, bool) {
	t, ok := registryByKey[templateID]
	return t, ok
}

// DefaultEnabled returns the registry default for a template id. Unregistered ids
// fail OPEN (true) so new templates are never silently dropped before classification.
func DefaultEnabled(templateID string) bool {
	t, ok := registryByKey[templateID]
	if !ok {
		return true
	}
	return t.Class != ClassOptional
}

// IsLocked reports whether the template id is security-critical and never gateable.
func IsLocked(templateID string) bool {
	t, ok := registryByKey[templateID]
	return ok && t.Class == ClassLocked
}
