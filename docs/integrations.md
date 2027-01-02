# Notifications Service - Integration Guide

## Overview

The Notifications Service is a centralized communications platform for all Codevertex services. This document details all integration points, protocols, data flows, and implementation guidelines.

---

## Table of Contents

1. [Integration Patterns](#integration-patterns)
2. [Internal Codevertex Service Integrations](#internal-codevertex-service-integrations)
3. [External Provider Integrations](#external-provider-integrations)
4. [Event-Driven Architecture](#event-driven-architecture)
5. [Two-Tier Configuration Management](#two-tier-configuration-management)
6. [Integration Security](#integration-security)
7. [Error Handling & Resilience](#error-handling--resilience)

---

## Integration Patterns

### 1. REST API Pattern (Synchronous)

**Use Case**: Immediate notification delivery

**Endpoint**: `POST https://notificationsapi.codevertexafrica.com/api/v1/notifications/messages`

**Headers**: `Authorization: Bearer <JWT>` or `X-API-Key`; optional `Idempotency-Key`

The body `tenant` counts only for a platform owner or a platform App key; every other caller sends as its
own tenant, and a key bound to one outlet sends as that outlet (api-contracts.md, "A key bound to one
outlet").

**Request**:
```json
{
  "channel": "email",
  "tenant": "<tenant-id-or-slug>",
  "template": "order_confirmation",
  "to": ["customer@example.com"],
  "cc": [],
  "data": {
    "order_id": "ORD-123",
    "customer_name": "John Doe"
  },
  "metadata": {
    "subject": "Your order ORD-123",
    "source_service": "ordering",
    "reference_type": "order",
    "reference_id": "ORD-123"
  },
  "attachments": []
}
```

**Response** (`202 Accepted`):
```json
{
  "status": "queued",
  "requestId": "uuid"
}
```

A repeat with the same idempotency key returns `"status": "duplicate"` and the original `requestId`. Plan limits return `429`; an exhausted SMS credit balance or WhatsApp quota returns `402`.

### 2. Event-Driven Pattern (Asynchronous)

**Use Case**: Event-triggered notifications

**Transport**: NATS JetStream

**Flow**:
1. Service publishes event (e.g., `treasury.invoice.due`)
2. Notifications service consumes event
3. Maps event to template and channel
4. Sends notification
5. Publishes `notifications.delivery.status` when the message carries correlation metadata

### 3. Webhook Pattern (Provider Callbacks)

**Use Case**: Provider delivery reports and inbound messages

**Endpoints** (public, under `/api/v1/webhooks`):
- `POST /africastalking/dlr`: SMS delivery reports
- `POST /africastalking/inbound`: inbound SMS
- `GET /whatsapp/meta`: Meta webhook verification
- `POST /whatsapp/meta`: WhatsApp message status and inbound messages
- `POST /stalwart/delivery`: signed bounce events from the platform mail server (Stalwart v1.2: `delivery.dsn-perm-fail`, `delivery.rcpt-to-rejected`; v0.16: `delivery.failed`), which mark the delivery log row bounced and suppress dead addresses

---

## Internal Codevertex Service Integrations

### Auth Service

**Integration Type**: REST API + Events

**Use Cases**:
- User lookup for notification delivery
- Tenant context for notification routing
- OTP delivery for MFA

**REST API Usage**:
- `GET /api/v1/users/{id}` - Get user email/phone for delivery
- `GET /api/v1/tenants/{id}` - Get tenant branding/preferences

**Events Consumed**: None (auth-service publishes user events, but notifications handles OTP via direct API)

**Events Published**: None

**Configuration**:
- Auth-service base URL: `AUTH_SERVICE_BASE_URL` (environment variable)
- JWT validation via `shared/auth-client` library

**RBAC sync (2026-12-03)**:
- `RequirePermissions` checks the token's permissions before the local ones: once a token carries
  any permission, only its codes count. auth-api's seed therefore issues the `notifications.*`
  codes (item 23): `notifications_admin` gets all of them, `operator` its operator set, `viewer` the
  read-only set and `manager` the legacy manager tier. `admin` and `superuser` get every code and
  also pass on role. `notifications.platform.providers` stays superuser only.
- The roles and their permissions are defined once in `internal/modules/rbac` (`SystemRoles`).
  `cmd/seed` writes them, and at every start `internal/rolesync` pushes `notifications_admin` and
  `operator` (scope `notifications`, with their permission codes) to
  `POST {SERVICES_AUTH_API_URL}/api/v1/s2s/roles/sync` with `X-API-Key: INTERNAL_SERVICE_KEY` as one
  complete catalogue (`rbac.SSOCatalogue`). `viewer` is auth's core role and is not pushed.
- The push runs in the background: 6 attempts, 15 s per call, exponential backoff with jitter from
  2 s capped at 2 minutes. 408, 429, 5xx and network errors retry, other 4xx do not; after the last
  attempt it logs an error and waits for the next start. Startup never waits.
- auth records the pushed permissions only; the codes in tokens come from auth's seed. Keep
  `SystemRoles` and auth-api `cmd/seed/seed_permissions.go` in step.

**Outlet view (2026-12-26)**: a signed-in request naming an outlet (`X-Outlet-ID` or `outlet_id`)
reads that outlet's conversations, delivery log, broadcasts and WhatsApp connection
(`internal/platform/outletview`). An outlet with its own WhatsApp number sees that number's records
only; one without also sees what names no outlet. `GET /billing/whatsapp/registration` answers
`shared_number: true` for a business that sends from the shared Codevertex number.

**One WhatsApp number per outlet (2026-12-26)**: a business and each of its outlets can hold a
number of their own (`provider_settings.outlet_id`, empty for the business's).
- With an outlet picked, linking, status, verification and disconnect (`/billing/whatsapp`), the
  business profile and the templates (`/settings/whatsapp`), and `/providers/settings` for WhatsApp
  read and write that outlet's number only (`handlers.OutletConnection`). An outlet without a number
  gets "no WhatsApp number is linked to this outlet yet"; the business's is never shown or edited in
  its place.
- Sending follows the outlet's sender mode. Its own number always wins. Without one, a branch
  (`inherit`) sends from the business's number and an outlet that sends as itself (`own`) sends
  nothing. `POST /providers/test` uses the same rule, names the number it went out from and is logged
  as `whatsapp/test_message` under the outlet. Until this date it always used the business's number,
  so The Nook's test came from Urban Loft.
- A number has one owner: Embedded Signup and the managed link answer 409 when another business, the
  business itself or another outlet holds it, or when the outlet is not one of the business's.
- `GET /billing/whatsapp/registration` for an outlet without a number adds `outlet_sends_as_itself`,
  and `business_phone_number_id` when it sends from the business's.
- Filling a profile from branding uses the outlet's own brand. For an outlet that sends as itself the
  business's logo, email and website are left out (`profile.brandingForOutlet`).
- The tenant `/providers` routes need `notifications.providers.view` to read and
  `notifications.providers.manage` to select, save or test. Before, any signed-in user of the business
  could change them. `GET /branding` stays open to every signed-in user.

**Email and SMS accounts per outlet (2026-12-26)**: an outlet can save its own SMTP, Brevo or
Africa's Talking account; without one it uses the business's, then the platform's.
- With an outlet picked, `/providers`, `/providers/select` and `/providers/settings` read and write that
  outlet's rows for email and SMS too. Push stays the business's. Someone limited to one outlet cannot
  change the whole business's settings (403), and an outlet that is not the business's answers 409.
- `GET /providers/settings` for an outlet without an account answers `inherited_from` `business` or
  `platform` (see "Inherited settings" below).
- `DELETE /providers/settings?provider_type=&provider_name=` removes the email or SMS account saved for
  the business or the picked outlet, which then uses the one above it. It needs
  `notifications.providers.manage`. The platform's account cannot be removed there, and a WhatsApp number
  is disconnected with its own route.
- Which email provider is used follows the choice in Settings > Providers: the outlet's, then the
  business's, then SMTP before Brevo (`providers.providerOrder`). A message naming a provider in its
  metadata still wins. Until 27 December 2026 the choice was ignored and SMTP always went first.
- An email is tried on the outlet's own account, then the business's, then the platform's
  (`cmd/worker/email_routes.go`). Each account has its own failed login pause, so an outlet's wrong
  password never stops the business's mail.
- `POST /providers/test` sends as the picked outlet and its answer names whose account was used. An SMS
  test with a recipient spends SMS credits like any other SMS, takes one number, and is refunded when the
  send fails (`handlers.billProviderTest`); before, it went out free on the platform's paid account.

**Outlet brand (2026-12-24)**:
- A message naming an outlet (`metadata.outlet_id` or `metadata.outlet_code`) reads that outlet's
  `effective_brand` and sender mode from `GET {SERVICES_AUTH_API_URL}/api/v1/tenants/{slug}/outlets`
  (public) through the shared cache's `GetOutletBranding`, cached for `OUTLET_BRAND_TTL` (default `10m`).
  The worker and the render endpoint both use it. The rules are in
  [api-contracts.md](api-contracts.md), "A message for one outlet".

### Treasury App

**Integration Type**: Events (NATS) + REST API

**Use Cases**:
- Invoice due reminders
- Payment receipt delivery
- Payment link notifications
- Dunning sequence automation

**Events Consumed**:
- `treasury.invoice.created` - Send invoice notification
- `treasury.invoice.due` - Send due reminder
- `treasury.payment.success` - Send payment receipt
- `treasury.payment.failed` - Send payment failure notification
- `treasury.payment_link.generated` - Send payment link
- `treasury.budget.threshold_crossed` and `treasury.budget.sales_behind_target` - a budget line that is
  almost used up, or sales behind their target (`cmd/worker/budget_alerts.go`, templates
  `finance/budget_threshold` and `finance/sales_behind_target`). Email to the tenant's contact, on by
  default, one message per line and level or month. Until 28 December 2026 the first one was
  published but reached nobody
- `treasury.escrow.reconciliation_shortfall` and `treasury.escrow.reconciliation_recovered` - escrow
  wallet shortfall and recovery, platform ops alerts (see below)

**Escrow reconciliation alerts (added 13 November 2026)**: treasury's hourly escrow reconciliation
(`internal/modules/escrow/reconcile.go`, `ReconcileAll`) publishes
`treasury.escrow.reconciliation_shortfall` once when a tenant's PayHero wallet first holds less than
its pots and releases in flight owe, and `treasury.escrow.reconciliation_recovered` once when it
covers them again. While the incident is open treasury refuses Team wallet withdrawals and skips the
daily commission sweep. Consumer `internal/modules/events/escrow_shortfall_alert.go` on stream
`treasury`, durables `notif-escrow-reconciliation-shortfall` and
`notif-escrow-reconciliation-recovered`, both new messages only so a first rollout does not replay
the 72 hours the stream keeps. Both take the ops alert path (`sendOpsAlert` in
`gateway_health_alert.go`): the shortfall goes by email to `PLATFORM_ALERT_EMAILS`
(`platform/escrow_shortfall`), the Slack webhook and the ops WhatsApp numbers in auth-api's
`platform_alert_channels`; the recovery (`platform/escrow_recovered`) by email and Slack only. Both
templates are locked. The email names the tenant(s) by name or slug from the local tenant table
(filled from auth-api by id), never personal data, with the scope (own account, or the shared
account and its PayHero vendor id), the amount short, what is blocked and what to do (top up or
investigate the wallet; the reconciliation recovers by itself).

Tenants on one PayHero root wallet (`scope: shared_account`, with `vendor_id` and `shared_owed`)
each get their own incident and event; the consumer gathers a vendor's events for 10 seconds and
sends one alert listing every tenant with its pots. Dedupe keeps one alert per incident, not one per
hourly check or redelivery: the key is the `incident_id` (tenant plus day when it is missing) or,
for a shared account, the vendor id, and it holds the last state alerted (short or recovered) for 14
days in Redis (in the process when Redis is down), so only a change of state sends.

**Events Published**:
- `notifications.delivery.completed` - Invoice email opened
- `notifications.engagement.tracked` - Payment link clicked

**REST API Usage**:
- `GET /api/v1/invoices/{id}` - Fetch invoice details for attachment
- `GET /api/v1/tenants/{id}/branding` - Get tenant branding for email templates

**Template Mapping**:
- `invoice_created` → `invoice_created_email` template
- `invoice_due` → `invoice_due_reminder` template
- `payment_success` → `payment_receipt` template
- `payment_failed` → `payment_failed_notification` template

### Ordering-Backend

**Integration Type**: Events (NATS) + REST API

**Use Cases**:
- Order confirmation notifications
- Order status updates
- Delivery ETA notifications
- Loyalty point notifications

**Events Consumed** (`ordering.order.>`, mapping `orderMappings` in `cmd/worker/order_consumer.go`): `created`, `confirmed`, `ready`, `for_pickup`, `out_for_delivery`, `delivered`, `completed`, `cancelled`, `scheduled`, `items_changed` and `refund_paid` reach the customer. `awaiting_acceptance` and `confirmed` alert the business, `delivery_failed` alerts its staff.

**Changed orders and refunds (28 December 2026)**, `cmd/worker/order_money_messages.go`:
- `ordering.order.items_changed` sends `ordering/order_changed`: what was taken off and added, the new total, and what that means for the money (refund, store credit, still to pay, nothing). Once per change (`revision`); the event that follows when the balance is paid is not a second message.
- `ordering.order.refund_paid` sends `ordering/order_refunded` when the money has gone out, with the amount of that refund, once per refund (`transaction_id`). `ordering.order.refunded` sends nothing: staff may still have to send the money.
- `treasury.refund.completed` of an online order (`reference_type` `order`) sends nothing here, because ordering tells that customer. Other refunds are sent once per refund and carry no link; the link used to open treasury's staff page.

**Events Published**: None

**REST API Usage**:
- `GET /api/v1/orders/{id}` - Fetch order details for template

**Delivery details in the order placed email (2026-10-18)**: `ordering.order.created` carries flat `delivery_*` keys for delivered orders (`delivery_address`, `delivery_fee`, `delivery_free`, `delivery_area`, `delivery_method` zone or per_km, `delivery_distance_km`, `delivery_distance_type`, `delivery_eta_minutes`, `delivery_needs_confirmation`). `cmd/worker/order_delivery_details.go` turns them into template values and `templates/email/ordering/order_placed.html` prints a "Delivery details" block; when `delivery_needs_confirmation` is set (a distance-priced fee outside the named areas, tenant policy in logistics) it asks the customer to check the address and fee and to reply before dispatch. Pickup and dine-in orders show no block. WhatsApp is unchanged: the approved `ordering_order_received_v1_btn` template has fixed parameters, so a WhatsApp delivery block needs a new Meta template first.

### POS Service

**Integration Type**: Events (NATS, `pos.>`). Customer notices go by email and WhatsApp only, through
`sendToParties` (`cmd/worker/pos_consumer.go`, table `posNotices`). Each has an email template and an approved
WhatsApp UTILITY template; a customer with neither contact gets nothing.

| Event | Template | WhatsApp template | Contacts (payload) |
|---|---|---|---|
| `pos.payment.received_notification` | `pos/pos_payment_receipt` | `pos_payment_received_v1` | `customer_email`, `customer_phone` |
| `pos.loyalty.points.earned` | `pos/loyalty_points_earned` | `pos_loyalty_points_v1` | `customer_email`, `customer_phone` |
| `pos.loyalty.tier_upgraded` | `pos/loyalty_tier_upgraded` | `pos_loyalty_tier_v1` | `customer_email`, `customer_phone` |
| `pos.loyalty.referral_earned` | `pos/loyalty_referral_earned` | `pos_loyalty_referral_v1` | `referrer_email`, `referrer_phone` |
| `pos.return.completed` | `pos/return_completed` | `pos_refund_processed_v1` | `customer_email`, `customer_phone` |
| `pos.layaway.payment_due` | `pos/layaway_payment_due` | `pos_layaway_due_v1` | `customer_email`, `customer_phone` |
| `pos.hotel.check_in` | `pos/hotel_check_in` | `pos_hotel_check_in_v1` | `guest_email`, `guest_phone` |
| `pos.hotel.check_out` | `pos/hotel_check_out` | `pos_hotel_check_out_v1` | `guest_email`, `guest_phone` |

**Recipient from the CRM.** The CRM owns customer identity, so pos-api and library-api send only `crm_contact_id` (plus
record ids) for a person linked to the CRM, and no name, email or phone. The POS and library consumers fetch the
contact's name, email and phone from the CRM at send time (`internal/contacts`, shared CRM client `BatchGet`, answers
cached for 5 minutes per tenant and contact). `crm_contact_id` always names the person the notice goes to; for
`pos.loyalty.referral_earned` that is the referrer, and the CRM details fill the `referrer_*` fields. For hotel check-in
and check-out the CRM details are used for the notice only; the guest register in pos-api is unchanged. A person with no
CRM link still arrives with the payload fields in the table above (and `email`/`name` for library events), and those are
used as they are. When both are present the CRM wins field by field.

**Order notices and the CRM (14 Dec 2026).** Ordering's order events carry `crm_contact_id` next to
`customer_email`, `customer_phone` and `customer_name`. For orders the event's own fields come first (they are what the
customer gave for this order) and the CRM contact only fills what is missing (`orderRecipient`, `cmd/worker/order_consumer.go`).
This is what gives a signed-in customer a WhatsApp copy: their account often has no phone, but the CRM holds the number
they paid with. Before this, those orders only ever got email. When the event has no email or phone and the CRM cannot be
reached, the event is retried (`retryCRMLookup`: 30 s then 60 s plus up to a quarter of random jitter, at most 3
deliveries, then one "gave up" log line with ids only). Order notices are transactional (`ClassEssential`): nothing on
this path reads marketing consent or `subscribed_email` / `subscribed_sms`. A tenant can still switch an order notice off
under Settings > Notifications, and that override is silent: Urban Loft had `ordering/order_placed` and
`ordering/order_ready` switched off, so its customers got no "order received" or "order ready" message at all.

When an event names a CRM contact and has no email or phone of its own:
- If the CRM cannot be reached, the message is redelivered after 30 seconds, up to 3 deliveries in all
  (`cmd/worker/crm_retry.go`). On the last delivery it is acknowledged and dropped with one "gave up after max
  deliveries" log line.
- If the CRM answers but has no email or phone for the contact, the CRM client is switched off (no URL or key), or the
  CRM does not know the contact (erased, or held under another tenant id), the notice is dropped with one log line.
- A linked library member's notice never goes to the librarian instead. The librarian copy is only for members with no
  CRM link and no email, as before.

The 3-delivery bound is the durable's `MaxDeliver` (`crmRetryMaxDeliver`). nats.go will not bind to an existing durable
whose `MaxDeliver` differs, so a change to that value also needs `notifications-pos-orders` (pos stream) and
`notifications-library` (library stream) edited or deleted once on the server. A contact deleted or erased in the CRM
can still be served from the cache for up to 5 minutes. Logs carry tenant and contact ids only.

Sale receipts are handled by `internal/modules/events` (`handleSaleNotification`):
- `pos.sale.notification_requested` (the cashier's Send Notification): email or WhatsApp as pos-api resolved it. For a
  customer linked to the CRM the event carries `crm_contact_id` and no name; the API process looks the contact up in the
  CRM (`sale_recipient.go`, the same `internal/contacts` resolver, wired in `internal/app`). A `customer_phone` or
  `customer_email` on a linked event is what the cashier typed for this send and wins over the CRM; the name always
  comes from the CRM. With no email or phone left: the CRM unreachable means a redelivery after 30 seconds until the
  durable's last delivery (`notif-pos-sale-notify`, `MaxDeliver` 5), then one "gave up" log line and a drop; a CRM
  answer with no email or phone, an unknown contact or a switched off CRM client means a drop with one log line. Logs
  carry tenant and contact ids only. An unlinked customer's fields are used as they are.
- `pos.sale.finalized` (automatic, every finished sale): email when the sale has an address; WhatsApp only when the
  tenant switched on "WhatsApp receipt after every sale" (`pos/receipt_on_sale`, optional, off by default). This one
  still reads the sale's own `customer_phone` and never asks the CRM, so the automatic receipt costs no CRM call per
  sale; if pos-api ever drops the phone from `sale.finalized`, add the same lookup here.

Removed on 2026-10-31 because they could never deliver: order status changed and payment recorded (no customer
contact, they fell back to emailing the business), waiter called (no phone; the kitchen screen handles it live),
appointment created and reminder (nothing publishes them), POS low stock (duplicate of the inventory low stock email to
the tenant admin). The duplicate loyalty and waiter handlers in `internal/modules/events` were removed too.

### Logistics Service

**Integration Type**: Events (NATS) + REST API

**Use Cases**:
- Delivery ETA updates
- Delivery completion notifications
- Driver assignment notifications

**Events Consumed** (`cmd/worker/delivery_consumer.go`, customer emails):

| Event | Email template |
|-------|----------------|
| `logistics.task.assigned` | `logistics/delivery_assigned` (the rider also gets `logistics/rider_job_assigned`) |
| `logistics.task.en_route_dropoff`, `logistics.task.en_route` | `logistics/delivery_en_route` |
| `logistics.task.completed`, `logistics.task.delivered` | `logistics/delivery_completed` |
| `logistics.task.failed` | `logistics/delivery_failed` |

The customer is the CRM contact when the event carries `crm_contact_id` (looked up through
`internal/contacts`, retried while the CRM is down, dropped when the CRM has no email), else the
event's `customer_email` and `customer_name`. An event with neither sends nothing. Tasks with
`source_service` `ordering` send none of these: ordering-backend owns the customer conversation
for its own orders. The emails read `order_number` (else `tracking_code`), `rider_name`,
`rider_phone`, `estimated_arrival`, `delivered_at`, `delivered_via`, `recipient_name`,
`proof_photo` and `failure_reason`; the Track button opens the logistics public tracker
(`/track/{tracking_code}`) and the failed email links the tenant's contact email, else shows its contact phone.

**Events Published**: None

**Vehicle insurance (events)**: `logistics.fleet.vehicle_insurance_expiring` and
`logistics.fleet.vehicle_insurance_expired` (logistics-api's hourly insurance monitor; payload: plate,
type, policy, insurer, `expires_on` YYYY-MM-DD, `days_left`, `blocked`, rider name, email and phone).
`cmd/worker/vehicle_insurance.go` sends each through `sendToParties` to two parties: the rider on
the vehicle (button to `<slug>/profile` on the rider app) and the business contact (button to
`<slug>/vehicles` on the logistics app), by email (`logistics/vehicle_insurance_expiring|expired`,
worded per `audience`) and WhatsApp (`logistics_insurance_{expiring,expired}_{rider,business}_v1_btn`).
The WhatsApp templates need the template sync and Meta approval before they send.

**Direct send (REST)**: `logistics/rider_account` (email). logistics-api posts it to
`POST /api/v1/{tenant}/notifications/messages` with `Idempotency-Key rider-account:<member id>` when an
admin onboards an internal rider. Data: `name`, `email`, `temp_password` (empty for a rider who
already had a platform account, which hides the password row), `login_url` (rider app). It is sent
directly, not through the logistics outbox, so the temporary password never lands in an event table;
it rides only in this service's NATS queue until retention drops it, the same as
`digitika/portal_account`. Email only, like the portal-account precedent: a password in a WhatsApp
template would also need Meta approval and is not sent there. Rider lifecycle mails for freelance
riders still come from `logistics.fleet.*` events (`cmd/worker/fleet_consumer.go`).

### Projects Service

**Integration Type**: Events (NATS) + REST API

**Use Cases**:
- Task assignment notifications
- Deadline reminders
- Comment mentions
- Meeting reminders

**Events Consumed**:
- `project.milestone.reached` - `projects/project_milestone_reached` to the tenant's contact email
- `project.task.mentioned`, `project.task.assigned` - task notices to one teammate (see below)
- `projects.task.due` - Send deadline reminder
- `projects.meeting.scheduled` - Send meeting invitation
- `project.qa.invite.created`, `project.qa.result.failed`, `project.qa.session.closed`,
  `project.qa.session.accepted`, `project.qa.session.rejected` - QA acceptance (see below)

**QA acceptance (added 13 November 2026)**: projects-api's QA module (`internal/services/qa`,
`PublishQAEvent`) publishes `project.qa.<type>` through its outbox with aggregate `project`, so
the events ride the existing `projects` stream (`project.>`). The worker's `notifications-projects`
durable sees them and acks them as unmapped; they are sent by the events subscriber
(`internal/modules/events/project_qa.go`), durable `notifications-projects-qa` on `project.qa.>`,
because the ops alert path (`sendOpsAlert`) lives there. Every payload carries `scope`: `platform`
for a Codevertex service session and `tenant` otherwise. A tenant event (or one with no scope)
never reaches ops.

| Event | Platform scope | Tenant scope |
|---|---|---|
| `invite.created` | `qa/invite` to the invited address, sent from Codevertex | `qa/invite` to the invited address, tenant sender and branding |
| `result.failed` | Ops: `platform/qa_result_failed` email, Slack; WhatsApp for severity 1 only | `qa/result_failed` to the session owner and the tenant's contact (auth-api), admins as fallback |
| `session.closed` | `qa/session_closed` to owner and signers (Codevertex); ops email and Slack (`platform/qa_session_update`) | `qa/session_closed` to owner and signers; tenant contact when neither is reachable |
| `session.accepted`, `session.rejected` | `qa/session_decided` to owner and signers; ops email and Slack | `qa/session_decided` to owner and signers; tenant contact as fallback |

The owner is read from the local user table by `owner_id` (auth user id). Signers come from an
optional `signers` list (`[{email, name}]`) that projects-api does not send yet (it keeps only
address hashes), so until then the owner gets the close and decision notices. The invite carries
the address in the event because projects-api does not store it; this service puts it only in the
email, never in a log. `qa/invite`, `qa/result_failed`, `qa/session_closed` and
`qa/session_decided` are essential; the two `platform/qa_*` alerts are locked. Each event id is
claimed once in Redis (7 days; in the process without Redis) before anything is sent, and every
email carries the idempotency key `project-qa-<event id>`.

**Task mentions and assignments (sprint 12)**: projects-api publishes `project.task.mentioned` and
`project.task.assigned` through its shared-events outbox on the `projects` stream, one event per
recipient and never to the author. The worker's `notifications-projects` durable
(`cmd/worker/projects_consumer.go`) sends each through `sendToParties`:

| Event | Email | WhatsApp |
|---|---|---|
| `task.mentioned` | `projects/task_mentioned` with the comment excerpt | `projects_task_mentioned_v1_btn`, or `projects_task_mentioned_short_v1_btn` when there is no excerpt |
| `task.assigned` | `projects/task_assigned` | `projects_task_assigned_v1_btn` |

Payload: `project_id`, `project_name`, `task_id`, `task_title`, `actor_name`, `recipient_user_id`,
`recipient_email`, `recipient_name`, `comment_excerpt` (mentions only, plain text up to 200
characters) and `action_path` (for example `/{orgSlug}/projects/{id}/tasks?task={taskId}`). The
email goes to `recipient_email`, else the email of the local user for `recipient_user_id`. The
phone comes from the local user table (synced from auth-api) by `recipient_user_id`; with no
phone only the email goes. Links open `action_path` on the projects app: the tenant's `projects`
service URL from auth-api, else `NOTIFICATIONS_PROJECTS_APP_URL`, else
`https://projects.codevertexafrica.com`. The WhatsApp button is fixed to
`https://projects.codevertexafrica.com/{{1}}` with the path as its suffix. Both types are essential
in the preferences registry (group Support & Projects): they are on by default, and a tenant can
mute either one or its WhatsApp channel in settings. Idempotency keys are
`projects-<event type>-<event id>-<channel>`, so a redelivered event is not sent twice.

**Client portal (sprint 14, 2026-11-17)**: the same durable sends the four portal notices through
`sendToParties` (`cmd/worker/projects_portal.go`), one recipient per event:

| Event | To | Email | WhatsApp |
|---|---|---|---|
| `client.invited` | the firm's client (target customer), by the payload's `recipient_email` and `recipient_phone` (read from the CRM by projects-api; the person has no account yet) | `projects/client_invited` | `projects_client_invited_v2_btn` (name, organisation, project) |
| `milestone.ready_for_review` | one client (customer): a signed-in one by `recipient_user_id`, or one still at the invite stage by the payload's `recipient_email` and `recipient_phone` (read from the CRM by projects-api at send time, `recipient_user_id` empty) | `projects/milestone_ready_for_review` | `projects_milestone_review_v1_btn` (name, milestone, project) |
| `milestone.approved` | the project owner or an owner or manager member (staff) | `projects/milestone_approved` | `projects_milestone_approved_v1_btn` with the comment, `projects_milestone_approved_short_v1_btn` without |
| `milestone.changes_requested` | as for approved | `projects/milestone_changes_requested` | `projects_milestone_changes_v1_btn` (with the comment) |

The organisation is the tenant's name from auth-api. Email and phone fall back to the local user
table by `recipient_user_id` as for the task notices. Buttons open `action_path` on the projects
app: `/{org}/portal/projects/{id}` (invite), `?milestone={id}` added for a review, and
`/{org}/projects/{id}/milestones?milestone={id}` for the team. All four are essential (Support &
Projects). The five new WhatsApp templates wait for the Meta sync (Platform WhatsApp templates in
notifications-ui, `POST /platform/whatsapp/templates/sync`); until Meta approves them only the
emails go. The `projects_` prefix in `tenanttemplates/selection.json` already covers them.

**Client thread, change requests and automations (2026-11-17)**: the same durable sends five more
notices by email and WhatsApp (`cmd/worker/projects_notices.go`). They started email only; the
WhatsApp templates came on 2026-11-17 and wait for the Meta sync like the portal ones. Until Meta
approves a template on the sending WABA its send fails and only the email lands.

| Event | To | Email | WhatsApp (UTILITY, button on the projects app) |
|---|---|---|---|
| `client_thread.posted` | the project owner or an owner or manager member (staff), never a client | `projects/client_thread_posted` with the post as `comment_excerpt` | `projects_client_thread_posted_v1_btn` (name, client, project), "Open Thread" |
| `client_thread.replied` | one signed-in client (customer) | `projects/client_thread_replied`, button the portal project's Messages tab | `projects_client_thread_replied_v1_btn` (name, organisation, project), "Read Reply" |
| `change_request.review_requested` | an approver candidate holding change approvals (staff), never the requester | `projects/change_request_review_requested` with the title, kind and description excerpt | `projects_change_request_review_v1_btn` (name, requester, title, project), "Review Request" |
| `change_request.decided` | the requester (staff) | `projects/change_request_decided` with the decision and the decider's comment | `projects_change_request_decided_v1_btn` (name, title, project, `approved` or `rejected`), "Open Request" |
| `task.automation_notice` | every id in `recipient_ids` found in the local user table with a sendable email or a phone; unknown ids are skipped | `projects/task_automation_notice` with the rule, the new status and the rule's message | `projects_task_automation_v1_btn` (name, task, project, new status), "Open Task" |

The WhatsApp bodies carry facts only. The post, the reply, the comment and the rule's message stay
in the email, because a body that is mostly free text is billed as marketing.

The first four have one recipient per event and read it as the task notices do: the email at
`recipient_email`, else the local user's, and the phone at `recipient_phone`, else the local
user's; with no phone only the email goes. The automation notice is one event per rule run: the
ids are looked up in one query (the row of the event's tenant first) and each recipient is its own
party, so the idempotency keys are `projects-task.automation_notice-<event id>-email-<user id>`
and `...-whatsapp-<user id>`, per event, channel and recipient. All five are essential (Support &
Projects); see the registry for why the automation notice is not optional.

**Status reports, tenders and the weekly digest (projects-api sprint 7, 2026-11-17)**: the same
durable sends eight more notices by email and WhatsApp (`cmd/worker/projects_reports.go`). The
WhatsApp templates wait for the Meta sync; until Meta approves one only the email goes.

| Event | To | Email | WhatsApp (UTILITY, button on the projects app) |
|---|---|---|---|
| `status_report.shared` | one client of the project (customer): signed in, or invited with the CRM address and phone | `projects/status_report_shared` with the title, period and overall rating | `projects_status_report_shared_v1_btn` (name, organisation, report title, project), "View Report" into the portal |
| `tender.notice.go_decision` | a committee member or the tender's owner (staff) | `projects/tender_go_decision` with the decision and the recommendation | `projects_tender_decision_v1_btn` (name, tender, go or no go, recorded by), "View Tender" |
| `tender.notice.section_review` | the section's reviewer, else the owner | `projects/tender_section_review` | `projects_tender_section_review_v1_btn` (name, sender, section, tender), "Open Section" |
| `tender.notice.section_reviewed` | the section's assignee | `projects/tender_section_reviewed` with the reviewer's comment | `projects_tender_section_reviewed_v1_btn` (name, section, tender, verdict), "Open Section" |
| `tender.notice.won`, `tender.notice.lost` | committee and owner | `projects/tender_won`, `projects/tender_lost` (with the loss reason) | `projects_tender_won_v1_btn`, `projects_tender_lost_v1_btn` (name, tender, client), "View Tender" |
| `tender.notice.converted` | committee and owner | `projects/tender_converted` | `projects_tender_converted_v1_btn` (name, tender, project), "Open Project" |
| `digest.weekly` | one staff member, at most once per ISO week, only with something in it | `projects/digest_weekly` with the five counts and up to five lines of each list | `projects_digest_weekly_v1_btn` (name, organisation, five counts), "Open My Work" (`/{slug}/my-work`) |

All eight are essential (Support & Projects). The digest is essential rather than optional because
projects-api already sends it only to people with something to act on and holds the tenant's own
switch; optional here would default it off and drop every digest silently.

**Events Published**: None

**Template Mapping**:
- `task.mentioned` → `projects/task_mentioned` (email, WhatsApp)
- `task.assigned` → `projects/task_assigned` (email, WhatsApp)
- `client.invited` → `projects/client_invited` (email, WhatsApp)
- `milestone.ready_for_review` → `projects/milestone_ready_for_review` (email, WhatsApp)
- `milestone.approved` → `projects/milestone_approved` (email, WhatsApp)
- `milestone.changes_requested` → `projects/milestone_changes_requested` (email, WhatsApp)
- `client_thread.posted` → `projects/client_thread_posted` (email, WhatsApp)
- `client_thread.replied` → `projects/client_thread_replied` (email, WhatsApp)
- `change_request.review_requested` → `projects/change_request_review_requested` (email, WhatsApp)
- `change_request.decided` → `projects/change_request_decided` (email, WhatsApp)
- `task.automation_notice` → `projects/task_automation_notice` (email, WhatsApp, one party per recipient id)
- `status_report.shared` → `projects/status_report_shared` (email, WhatsApp)
- `tender.notice.go_decision` → `projects/tender_go_decision` (email, WhatsApp)
- `tender.notice.section_review` → `projects/tender_section_review` (email, WhatsApp)
- `tender.notice.section_reviewed` → `projects/tender_section_reviewed` (email, WhatsApp)
- `tender.notice.won` → `projects/tender_won` (email, WhatsApp)
- `tender.notice.lost` → `projects/tender_lost` (email, WhatsApp)
- `tender.notice.converted` → `projects/tender_converted` (email, WhatsApp)
- `digest.weekly` → `projects/digest_weekly` (email, WhatsApp)
- `task_due` → `deadline_reminder_push` template

### ERP Service

**Integration Type**: Events (NATS) + REST API

**Use Cases**:
- Payroll notifications (payslips, runs, disbursement, consultant vouchers)
- HRM notifications (leave decisions, appraisals)
- Recruitment notifications (application, interview, offer, welcome)
- Onboarding notifications (task assignment, completion)
- Expense approval notifications

**Events Consumed**:
- `erp.payroll.generated` - Send payslip notification
- `erp.leave.approved` - Send leave approval
- `erp.expense.approved` - Send expense approval
- `erp.email.requested` - A letter from a company to its people: payslips, vouchers, contracts
  (31 December 2026, `internal/modules/events/erp_letter.go`, template `erp/letter`). `message` is the
  text, an empty line starts a new paragraph; markup in it or in `html_message` is turned into text, so
  no tag is ever shown. `data` is optional: `heading`, `greeting`, `facts` (`[{label, value}]`), `files`,
  `closing`, `sign_name`, `sign_role`, `note`, and `action` (`{label, url}`, 2 January 2027): one button under
  the text, for an `https` address only, with the address below it to copy. Nothing is added to what the sender
  wrote.
  `reference` (`{type, id}`) brings the outcome back on `notifications.delivery.status` with
  `source_service` `erp`. The inbox shows the company as the sender. A letter is never copied to the
  platform's oversight inbox, and it goes to the address HR keeps even when the person has not confirmed
  it on their login. Keep attachments small: a message on the bus holds about 1 MB.
- `erp.notification.requested` - A notice to one person: approvals, exits, grievances, leave
  decisions. It goes out with the template the ERP names, else the one called after
  `notification_type`, else `shared/generic_notification` (title, message, button). Only a template
  that exists is picked (`erpTemplate` in `internal/modules/events/erp_handlers.go`). Until 31 December
  2026 a notice without a template of its own was dropped by the worker with "template render failed"
  and nobody got it. When `channels` has `whatsapp` and the payload a `phone`, these notices also
  go by WhatsApp (`erp_whatsapp.go`): `approval.requested` and `approval.step_approved` with
  `hrm_approval_requested_v1_btn`, `approval.approved` and `approval.rejected` with
  `hrm_approval_decided_v1_btn`, and `hrm.tax_return_reminder` (`data` has `year` and `deadline`) with
  `hrm_tax_return_reminder_v1_btn`. The company needs a WhatsApp plan or credits, and Meta has to have
  approved the template on the number it sends from. Without either, only the e-mail goes.

**Events Published**: None

**Template Mapping** (email `template_id` referenced by `erp.email.requested`):

Payroll:
- `payroll/payslip_email` - Employee payslip (PDF payslip attached)
- `payroll/payroll_processed` - Manager notice that a payroll run was processed
- `payroll/payroll_disbursed` - Notice that a payroll run was disbursed
- `payroll/consultant_voucher_email` - Consultant payment voucher (PDF voucher attached)

HRM:
- `hrm/leave_approved` - Leave request approved
- `hrm/leave_rejected` - Leave request declined
- `hrm/leave_pending` - Leave request submitted / pending approval
- `hrm/appraisal_due` - Performance appraisal due

Recruitment:
- `recruitment/application_received` - Application acknowledged
- `recruitment/interview_scheduled` - Interview invitation
- `recruitment/offer_extended` - Job offer (offer details/PDF attached)
- `recruitment/employee_welcome` - New-hire welcome

Onboarding:
- `onboarding/onboarding_task_assigned` - Onboarding task assigned
- `onboarding/onboarding_completed` - Onboarding completed

### TruLoad Backend

**Integration Type**: Events (NATS) + REST API

**Use Cases**:
- Officer notifications
- Station alerts
- System notifications

**Events Consumed**:
- `truload.weighing.completed` - Send weighing summary
- `truload.case.created` - Notify case manager
- `truload.system.alert` - Send system alerts

**Events Published**: None

**Note**: TruLoad integrates only with auth-service and notifications-service. No treasury integration.

### Hadia (gift registry)

**Integration Type**: Events (NATS), stream `hadia` (subjects `hadia.>`) owned by hadia-api, and
`hadia_secret` for one-time codes.

**Consumers**:
- `cmd/worker/hadia_consumer.go`, durable `notifications-hadia`: every guest, owner and Hadia staff
  message (`hadiaMappings`), templates under `templates/email/hadia/` and `templates/whatsapp/hadia/`.
  Owner messages carry the owner's own contact details; staff messages go to the tenant's contact.
- `internal/modules/events/hadia_ops_health.go`, durables `notif-hadia-ops-health-daily` and
  `notif-hadia-ops-health-weekly`: the platform health reports. The worker consumer acks those two
  as unmapped.

**Vera support notices (marketflow-ai, added 28 November 2026).** When a visitor asks Vera on
hadiafrica.com (or any business with the routing switched on) a question for the business's team
and the business's plan has no ticketing, marketflow-ai (`internal/support/router.go`,
`NotifyTenantStaff`) sends it to the team through the REST send, not through an event:

- `POST /api/v1/{platform tenant id}/notifications/messages` with `X-API-Key`
  (`INTERNAL_SERVICE_KEY`), `X-Tenant-ID` the platform tenant and an `Idempotency-Key`
  (`vera-support:<request id>:email` or `...:wa:<phone>`), so its bounded retries never send twice.
- The sending tenant is the platform tenant on purpose. That is the route I have for a Codevertex
  notice to a tenant's admins: the platform number and address send it, the platform pays, and the
  tenant's own WhatsApp number and credits are never needed (Hadia's number was off when this was
  built). The REST body has no `senderScope` or `target`, so sending as the platform tenant is what
  gives the platform number (`whatsAppNumberTenant`).
- Email: `channel` `email`, `template` `broadcast/message`, `data.body` and `data.paragraphs` (the
  visitor's name, email, phone, page and question), `metadata.subject`, `to` the tenant's support
  email (auth-api metadata `support`, else the contact email).
- WhatsApp: `channel` `whatsapp`, `template` `broadcast/message`, `data.body`, and
  `metadata.template_name` `broadcast_service_notice_v1` (approved on the platform WABA, billed as
  MARKETING) with `template_params` `[first name, "Vera on the <tenant> website", one line notice]`
  and `default_dial_code`. `to` is one admin per message: owner and admin phones from auth-api's
  `GET /api/v1/s2s/tenants/reach`, or numbers set in MarketFlow's `vera_support` setting.
- Nothing changed in notifications-api for this. The template name is a MarketFlow setting, so a
  dedicated UTILITY template can replace it later without a code change here.

**Chats with Vera, sent to the business (marketflow-worker, redesigned 31 December 2026).** The
summary of a finished chat and the alert for a visitor who waits for an answer both use the email
template `leads/chat_summary`. The data is `title`, `intro`, `footer` and `chats`: per chat the name,
the status label (`status_kind` `lead`, `known` or `none` picks its colour), phone, WhatsApp link and
email, `todo` (the box "Do this first"), `note`, and `messages` with the hour and lines of text and
links. `cmd/worker/testdata/chat_mail.json` is an example. It is a copy of the file marketflow-api
holds to its own code, so a renamed field fails a test on one side. I use table cells for the boxes
because Outlook on Windows ignores rounded corners and line-break styles (caniemail.com, data of
16 September 2026), and the worker keeps one mail under Gmail's limit of about 102 KB.

**Added 12 November 2026** (hadia-api 41ae1d7):
- `hadia.payout.number_needed`: a registry closed at expiry with money still owed and no verified
  payout number. The owner gets `hadia/payout_number_needed` (email, essential) and
  `hadia_payout_number_needed_v1_btn` (WhatsApp, params name, registry, amount; button the payouts
  page from `owner_url`). The amount is formatted in the payload's `currency`. The same close opens a
  high priority support and finance case; `hadia.case.opened` already tells Hadia's staff (email, and
  WhatsApp for high and urgent), so this event sends nothing to staff.
- `hadia.ops.health_daily` and `hadia.ops.health_weekly`: responders `platform_ops`, so they take the
  existing ops alert path (`sendOpsAlert` in `gateway_health_alert.go`, shared with the payment
  provider outage alert): email to `PLATFORM_ALERT_EMAILS` (`platform/hadia_health_daily` and
  `platform/hadia_health_weekly`, locked), a one-line summary to the Slack webhook in auth-api's
  `platform_alert_channels`, and the ops WhatsApp numbers there (`broadcast_service_notice_v1`) only
  for a daily report that needs a person: registries whose gift log differs from treasury, failed
  payouts in 24 hours, urgent or overdue cases, failed outbox events, or an outbox event unsent for
  ten minutes. The weekly report never goes by WhatsApp. The failed payout count is shown as
  approximate when the payload says so (`failed_payouts_24h_approximate`), consumer lag only when
  hadia-api read it, and the weekly money in KES with the payload's `currency_scope` note. Both
  durables start at new messages, so a first rollout does not replay the week the stream keeps.

**Added 15 November 2026** (Gift Hadia, hadia-api a4fad1b8, Sprint 20):
- `hadia.referral.rewarded`: an owner referrer (`reward_kind` `owner_step`) gets
  `hadia/referral_rewarded` by email at `owner_email` (essential): Hadia's commission on their
  registries is lower by `step_points`, never below `floor_rate`, what it applies to for guest-pays
  and owner-pays registries, and until when (`reward_expires_at`, or no end date); button the Gift
  Hadia page (`owner_url`). hadia-api sends no resulting rate, so the email does not state one. A
  guest referrer's reward carries no contact and sends nothing.
- `hadia.referral.spike`: 3 or more rewards for one referrer in 7 days. `hadia/referral_spike` by
  email to the tenant's contact (Hadia staff, essential), with the referrals report as its link.
- `hadia.referral.qualified` is acked as unmapped: the rewarded event follows it in the same
  transaction.
- WhatsApp for both waits for Hadia's own number. Then the rewarded mapping takes `PhoneKey`
  `owner_phone`, a `templates/whatsapp/hadia/referral_rewarded.txt` and a template declared in
  `templatesync/templates.json`; the spike takes a WATemplate with a `WhatsAppIf` as `case.opened` does.

---

## External Provider Integrations

### Email Providers

#### SMTP

**Configuration** (Tier 1): host, port, username and password, stored encrypted.

**Use Case**: Default email delivery through the platform or a tenant's own mail server.

**Hidden copy**: every email to a customer or business carries a hidden copy to the platform inbox
(`notifications.platform_cc_email`). Our mail server accepts 25 emails an hour from one sending domain to one
address, its stock rule against floods, and that rule counts signed-in senders too
(https://stalw.art/docs/mta/inbound/rate-limit/). A hidden copy the server turns down is left out and logged as
"hidden copy turned down by the mail server"; the email itself goes out. Until 31 December 2026 the refused copy
cancelled the whole email.

**Refused for now**: an email the server turns down with a temporary code (4yz), or that finds no connection, is put
aside and tried again. It waits on the subject `notifications.later.email` of the notifications stream (durable
`notifications-email-later`), so a restart loses nothing, and passes every check again (opt-outs, preferences) when it
is due. RFC 5321 section 4.5.4.1 asks for this queue, for a pause before each try and for configurable pauses:

| Setting | Default | For |
|---|---|---|
| `PROVIDERS_EMAIL_RETRY_WAITS` | `10m,30m,2h,3h,3h,3h` | every email |
| `PROVIDERS_EMAIL_CODE_RETRY_WAITS` | `1m,3m` | sign-in codes, password resets and address checks, which run out quickly |
| `PROVIDERS_EMAIL_NOTICE_SPREAD` | `1h` | the time over which a notice to every user goes out, so codes and receipts are not held up behind it |

When the pauses are used up the email counts as failed. A final refusal (5yz) is never repeated. A broadcast keeps its
own list of tries. The delivery log gets its row at the final outcome; emails of the platform itself, which name no
business, are logged under the platform's tenant.

#### Brevo

**Configuration** (Tier 1): API key, stored encrypted; sender name and address per tenant (Tier 2).

**Integration**: Brevo transactional email REST API.

### SMS Providers

#### Africa's Talking

**Configuration** (Tier 1):
- API Key: Stored encrypted at rest
- Username: Stored encrypted
- Sender ID or short code: Configured per tenant (Tier 2)

**Integration**:
- REST API: `https://api.africastalking.com/version1/messaging`
- Authentication: API key header
- Delivery reports and inbound SMS: `/api/v1/webhooks/africastalking/dlr` and `/inbound`

### Push Notification Providers

#### Firebase Cloud Messaging (FCM)

**Configuration** (Tier 1): service account credentials and project ID, stored encrypted.

**Integration**:
- REST API: `https://fcm.googleapis.com/v1/projects/{project_id}/messages:send`
- Authentication: OAuth 2.0 access token

**Use Case**: Android and iOS app push (iOS through FCM).

#### Web Push

**Configuration**: VAPID keys managed by the service; browsers register device tokens through the device token routes.

**Use Case**: Browser push for the web apps.

**Who gets a push**: `internal/modules/devices` turns people into device tokens (`Tokens` by auth user id, `TokensByEmail`, `TokensWhere` for a group such as inbox staff). Devices are kept under the auth-service user id, which can differ from the id of the local `users` row, so do not query `device_tokens` directly.

### WhatsApp

#### Meta Cloud API

**Configuration** (Tier 1): WhatsApp Business Account ID, phone number ID and access token, stored encrypted. Tenants connect their own number through Embedded Signup.

**Integration**: Meta Graph API for template and session messages; message status and inbound messages arrive on `/api/v1/webhooks/whatsapp/meta`.

**Templates**: Approved templates are synced from `internal/whatsapp/templatesync/templates.json`; see [whatsapp-template-policy.md](whatsapp-template-policy.md).

#### Shared number (Forever business owners)

A platform `service_configs` row with key `whatsapp.shared_pool` names a number several businesses send from: `{"phone_number_id": "...", "waba_id": "...", "use_cases": ["fbo"], "daily_cap": 100}`. A business of a listed type with no number of its own sends from it, pays from its own credits and is held to the daily cap. A reply goes to the business whose message was replied to, else the last one that wrote to that person (kept 90 days in Redis). A STOP holds for every business on the number.

A message that belongs to no business is published on `notifications.whatsapp.pool_inbound` and answered as a conversation (`internal/modules/wapool/asker.go`):

1. MarketFlow (`POST /api/v1/internal/whatsapp/pool-ask`) looks for the name the person typed among the businesses of the listed types: the business name in MarketFlow and in Accounts, and the full names of its owner and admins (Accounts `GET /api/v1/s2s/tenants/reach`, field `people`, kept 10 minutes). Capitals, spaces and accents do not matter.
2. One full match, or a tap on a choice: the chat goes to that business's inbox with everything the person wrote before (up to 10 messages, held 24 hours), and the person is told who they are now chatting with.
3. A near match (one wrong letter, a name inside a longer sentence, or several people with that name) is offered as a choice to tap. It is never assumed.
4. No name yet: the greeting asks who they would like to talk to. A name nobody has: a short apology that asks for the full name again. The person is never told that the number is shared.
5. Nobody in mind (`turns.go`; owner, 28 December 2026): the person goes to the next business in turn that holds WhatsApp credits, because only those can answer. This happens when they ask for anyone ("any distributor", "mtu yeyote"; MarketFlow's `anyone`), tap **Anyone available** under a question, or write a third message without a name (`turn_after`, default 2 questions first). A business that already has the person as a contact or lead comes first, then the one whose last turn is longest ago, so one that has just bought credits is next. Who holds credits comes from subscriptions-api (`GET /api/v1/s2s/credits/whatsapp_service/holders`), and the one picked is checked again. While nobody holds any, the row is not shown and people are asked for a name.

`intro` in the same row replaces the first greeting. The person is asked at most `ask_daily_limit` times a day (default 8), so two automatic numbers cannot answer each other for ever. The greeting names Forever Living Products East Africa and the connection message Forever Living Products EA, never Forever alone (owner, 28 December 2026).

**Moving to another business.** Every text message goes through the asker, so a person in a chat can ask for somebody else (owner, 28 December 2026):

- A call by name ("Hello Jane", "I want to talk to Jane Aloe, how much is the gel?") moves the chat. That message goes to the new business only, and the person is told who they are now chatting with.
- A name on its own, an FBO ID, or a name that fits several people is asked about first, with "Stay in this chat" as one of the choices. Typing on keeps the chat where it is.
- A name inside an ordinary sentence, the person's own name ("my name is Jane Otieno") and a reply to one of the business's own messages never move the chat.
- When MarketFlow cannot be reached, a chat already going stays where it is.

**Who answers.** The filed message is published on `notifications.whatsapp.tenant_inbound` with `answer_all: true`, `can_reply` (are there credits) and `staff_answering`, and MarketFlow's assistant answers it for the business within the usual reply cap (MarketFlow `internal/worker/whatsapp_open_chat.go`). It stays quiet for 12 hours after somebody at the business replies by hand from the inbox. Each answer is paid from the business's WhatsApp credits and shows in its inbox as an automatic reply (`whatsappinbox.RecordSent`).

**A business with its own number** (owner, 28 December 2026). A business of a listed type can link its own number under Settings > Providers > WhatsApp, and that number always comes first:

- It takes over as soon as it can send, which means a number ID with a token or the managed link (`Manager.HasOwnNumber`). A number that was typed in but never linked changes nothing, and neither does a link Meta refused.
- A person who writes to the shared number for that business, or taps or names it there, still has the message filed in its inbox and is sent to the business's own number with a `wa.me` link: each time they ask for it by name, and once a day in a chat already going. The assistant does not answer for it on the shared number, and the business gets nobody "in turn".
- On its own number the assistant answers everybody, as on the shared one (owner, 28 December 2026): the same reply cap, the same credits, quiet while staff answer, the same notice without credits (`Manager.AssistantNumber`). For every other tenant's own number she answers only leads in an active follow-up.
- Staff can still answer a chat that is on the shared number from the inbox. That reply goes out from the shared number (`providers.WithChatNumber`), because WhatsApp takes a free reply only from the number the person wrote to.
- Disconnecting the own number puts the business back on the shared one.

**No WhatsApp credits.** The message is still filed, and the person is told it was passed on, not that they are chatting. The business is told by email and by WhatsApp from the platform's number (`billing/customer_waiting`, template `customer_waiting_v1_btn`) who wrote, what they said and where to add WhatsApp credits (`/billing/whatsapp`). The platform pays for this notice. It goes once a day for each person who writes, and for at most `notice_daily_limit` people a day for each business (default 5). When the business buys credits (`billing.credits.added` from subscriptions-api, any WhatsApp kind, since each can pay for a reply), the chats still unanswered from the last 24 hours are handed to the assistant (`internal/app/shared_pool_credits.go`), up to 50 of them; WhatsApp does not allow a free reply after 24 hours.

Messages from such a business carry the person's name, because customers know the owner and not the account name: free text is headed `*Name*`, and templates take the name from `tenant.Signer` (the owner's name for type `fbo`, the business name for every other type). Occasion greetings and updates use the business type's own wording: `fbo` in `internal/modules/occasions/profiles.json` and the `occasion_fbo_*_v2` and `broadcast_fbo_update_v2` templates. Until Meta approves one, its approved v1 goes out in its place (`superseded.go`).

The person is introduced as "your authorised Forever Living Products distributor and wellness coach" (owner, 28 December 2026), in greetings, templates and the shared number's "You are now chatting with" line. The words are in one place, `occasions.FBOTitle`, with a shorter form for SMS so a greeting stays one SMS. Templates carry the title as fixed text, so changing it needs new template names as well. "Certified" is not used: it would claim a certificate that nobody has shown us.

The worker compares its tenants with Accounts at start and every 6 hours (`cmd/worker/tenant_sync.go`) and fills in any that are missing or have no business type, so a new Forever business is recognised without anyone linking it.

Naming the number in that row does not put it on WhatsApp: it belongs to no tenant, so no link registers it. A platform owner calls `POST /api/v1/billing/whatsapp/shared-number/activate`, which subscribes our webhook to the account and registers the number on Cloud API (safe to call again). `GET /api/v1/billing/whatsapp/shared-number` shows the number as Meta sees it; people can find it only while `registered` is true.

#### Which notices Meta sends us

The webhook fields (`messages`, `message_template_status_update`, `template_category_update`) are a setting of the Meta app, one list for every WhatsApp account. A field that is off there never arrives. `GET /api/v1/billing/whatsapp/webhook-fields` (platform owners) shows the fields that are on and the ones our webhook reads but Meta does not send; `POST` to the same path switches the missing ones on. It uses the app's own token and keeps the callback address. Meta adds fields to those already on; the call reads the list again afterwards and puts back anything that was dropped, since losing `messages` would stop every incoming message.

#### Which number a WhatsApp message goes from

A tenant's own WhatsApp never goes from the Codevertex number (owner, 9 and 20 November 2026). A tenant sends WhatsApp only with a number it has connected and credits of the message's kind, and SMS only with SMS credits; email is free (owner, 1 January 2027). The demo tenant could borrow the Codevertex number and send without credits until that day: 121 messages went out that way between 17 September and 2 November 2026. `PROVIDERS_WHATSAPP_SHARED_NUMBER_TENANTS` is gone, and subscriptions-api lets only the platform's own tenant send without credits. Sender scope and number are separate decisions:

- Sender scope decides who pays. Sign-in codes (auth, Hadia, Maskani, Digitika) are platform scope: their email is free, and on WhatsApp they use the tenant's number and credits.
- The number is the tenant's own for anything the tenant sends to its customers or staff, sign-in codes included (`cmd/worker/whatsapp_sender_number.go`). Only Codevertex's own notices to a tenant's admins (billing, plan expiry, credits) and to platform admins use the platform number.
- Who pays (since 3 December 2026, `whatsAppTenantBilled`): a platform-scope message that goes from the tenant's own number is a conversation Meta bills on the tenant's line, so it is charged to the tenant's credits of its kind (sign-in codes: "Login and verification codes"). Only the platform's notices from its own number stay free.
- A code that cannot go on WhatsApp goes by email (owner, 1 January 2027, `cmd/worker/code_not_sent.go`; until then it went out unpaid). That covers no credits, no connected number, a credit check that failed and a refusal by Meta at the send. The producer names the email in `code_email` (auth-api) or sends the email copy itself (Hadia, Maskani, Digitika). With no email the code is not sent, and the tenant's admin gets `billing/codes_blocked` when credits or a number would fix it, at most once a day for each cause. `code_email` is never set for a code that proves a phone. When Meta accepts the code and reports later that it did not arrive, the email goes then, as long as the code still works (`laterAttempt`, parked in Redis for the life of the code).
- A tenant with no number of its own gets no WhatsApp; the email copy still goes. On 20 November 2026 Hadia's codes had been leaving from the platform number although Hadia's number and `auth_otp` were approved on its own account.
- The Nook (`the-nook`, 19 December 2026) sends its guest messages from its own site through the REST API with its tenant key. Its WhatsApp goes from The Nook's own number once one is linked, by Embedded Signup or the managed link below. Its number (+1 555-918-0525) was linked by the managed link on 26 December 2026. Templates and request shape: [whatsapp-template-policy.md](whatsapp-template-policy.md) section 5c. Since 20 December 2026 every Nook email and SMS is a `the_nook/*` template here too; when The Nook sends from its own mailbox or Africa's Talking it asks `POST /api/v1/notifications/messages/render` for the words first ([api-contracts.md](api-contracts.md), "The Nook messages").

#### Notification settings cover every template

`GET /api/v1/notification-preferences` lists every template on disk (`preferences.Catalog`), not only the ones classified in `preferences.Registry`; an unclassified template is essential (on by default). The three purchase order emails (`inventory/po_received`, `inventory/purchase_order_approved`, `inventory/po_vendor_confirmation`) are off by default since 17 December 2026; a tenant can switch them on in Settings > Notifications. The registry is only for locking a type, defaulting it off, or giving it a better label. A type or channel switched off is dropped by the worker until it is switched back on; switching every channel off is stored as `none`. A WhatsApp wording sent under its own template id (`WATemplateID`) also stops when its notice is switched off (`messaging.MetaPreferenceKey`). Platform owners edit the defaults every tenant inherits with `?scope=platform` on the same routes (the "Platform defaults" switch in Settings > Notifications).

#### Managed link (number in the Codevertex portfolio)

A tenant's number can be connected two ways. Embedded Signup stays the normal path: the tenant connects its own number in its own business portfolio, and I store that business's token. The managed link is the second path, for a tenant whose WhatsApp account lives inside the verified Codevertex Africa Limited portfolio (owner decision 2026-11-13). Meta's Embedded Signup never offers the portfolio of the business that owns the app, by design, so such an account can only be set up by hand in WhatsApp Manager and then linked here. Hadia is the first.

Use Embedded Signup when the tenant has, or can create, its own business portfolio; its own name shows in chats once it verifies that business with Meta, and its sending limits grow with its own verification. Use the managed link when we run the account for the tenant inside our verified portfolio, so it starts with our verification and our payment method.

Linking makes several calls to Meta and can take more than 20 seconds. The server's `HTTP_WRITE_TIMEOUT` (default 90s) must stay longer than the ingress 60s, or a link that succeeded answers 502 in the browser.

Steps in WhatsApp Manager (Business Settings of the Codevertex Africa Limited portfolio):

1. Create a new WhatsApp account inside the verified portfolio, named after the tenant.
2. Add the tenant's phone number to that account and verify it by SMS or call.
3. Attach the payment method under the account's payment settings (paid templates fail with #131042 without one).
4. Under System users, assign the platform system user to the new WhatsApp account with full control. Without this every Meta call answers "missing permissions".
5. Copy the Phone Number ID and the WhatsApp account ID from the account's API setup page.

Then, signed in as a platform owner and acting for the tenant, open Settings > Providers > WhatsApp and use "Link a number from our portfolio" with those two IDs. The UI calls `POST /api/v1/billing/whatsapp/managed-link` with `{"phone_number_id": "...", "waba_id": "..."}` and the tenant in `X-Tenant-ID`. With All Tenants selected (or the codevertex tenant picked) the link goes to the platform tenant itself, which is how the platform's own number is linked again after a Disconnect. Anyone who is not a platform owner gets 403.

With the platform access token (`LoadPlatformMetaCredentials`), the handler:

- refuses the platform's own phone number for any tenant but the platform (409). The platform's own WhatsApp account is our portfolio and holds other tenants' numbers too, so the account alone is never a reason to refuse;
- refuses a number already saved on another tenant, and an account saved on another tenant that connected it itself (Embedded Signup). An account held only by managed links (`token_source=platform`) is the portfolio and is no conflict; the platform tier rows are not a tenant link;
- reads the number (`display_phone_number`, `verified_name`, `platform_type`, `status`, `code_verification_status`) and the account's `phone_numbers`, and refuses a number that is not in that account (400);
- subscribes our app to the account's webhooks, and registers the number for Cloud API unless Meta reports it `CLOUD_API` and `CONNECTED` right now. `platform_type` alone is not enough: it stays `CLOUD_API` after a deregister, and on 15 November 2026 a relink that skipped register left Urban Loft and the platform number failing every send with 133010 "Account does not exist in Cloud API";
- registers with the PIN saved for the tenant (`registration_pin`, encrypted) when there is one, else a new one, and saves the PIN used. Two step verification keeps the first PIN on Meta, so a second PIN would be refused;
- saves `phone_number_id`, `waba_id` and `token_source=platform` on the tenant, removes any old tenant `access_token` (except on the platform tenant, whose row can hold the platform token itself), clears the settings cache and starts the template and profile auto-syncs, then answers like Embedded Signup (including `payment_method_missing`).

When Meta refuses a call, the API answers 422 with Meta's own words: `error` (what failed, Meta's `error_user_title` and `error_user_msg`, and what to do), plus `meta_title`, `meta_message`, `meta_code`, `meta_subcode` and `hint`. The token is never echoed. Known hints: subcode 2593005 (number not verified) says to verify the number with its SMS or voice code in WhatsApp Manager and link again; code 133005 (PIN mismatch) says to reset two step verification for the number in WhatsApp Manager and link again. 502 is kept for Meta not answering at all. Embedded Signup uses the same register rules and answers.

**Registering again, disconnecting and linking again.** A number can be disconnected and connected again any number of times:

- `POST /api/v1/billing/whatsapp/reregister` (platform owners, for the tenant in `X-Tenant-ID` or the platform tenant) registers the linked number again with its saved PIN, without disconnecting it. The panel shows it as "Re-register number". A send refused with 133010 carries a hint pointing to it.
- `GET /api/v1/billing/whatsapp/registration` reports the number's live state on Meta (`registered`, `status`, `platform_type`), so the panel shows a number linked here but not registered on Cloud API as "Number not registered on Meta".
- `DELETE /api/v1/billing/whatsapp/connection` removes the tenant's number, account, token and marker rows; the registration PIN stays for the next registration. What it releases on Meta: never the platform tenant's own number, never a number another tenant or the platform tier also holds, and never unsubscribes an account another tenant or the platform also uses. `release=true` (the panel's "also release the number from Cloud API" box, off by default) deregisters a number that is not shared; `release=false` keeps it registered so it can be linked again at once; with no parameter a tenant's own Embedded Signup account is released as before.
- Sends for the platform tenant fall back to the platform tier credentials (Platform > Providers > WhatsApp) when its own rows are missing, so a Disconnect on the platform tenant no longer stops platform messages. No other tenant ever gets this fallback; the shared number allowlist rule is unchanged. Platform template management reads the same merged credentials.

**Verifying a number again in the app (added 2026-11-15).** A number deregistered for a while can need re-verification before Meta registers it again: register answers 133006 "Phone number re-verification needed". The owner verifies it from the panel instead of WhatsApp Manager:

- Link and Re-register answer 422 with `needs_verification: true` on 133006 (Link still saves the number, so it can be verified in place). `GET /billing/whatsapp/registration` also reports `code_verification_status` and `needs_verification`.
- `POST /api/v1/billing/whatsapp/verification/request` with `{"code_method": "SMS" | "VOICE", "language": "en_US"}` asks Meta (`{phone_number_id}/request_code`) to send a code. At most one request a minute and five an hour per tenant (429 with `retry_after_seconds`).
- `POST /api/v1/billing/whatsapp/verification/verify` with `{"code": "123456"}` checks it with Meta (`{phone_number_id}/verify_code`), then registers the number with its stored PIN as Re-register does, and answers with the live state (`registered`, `status`, `code_verification_status`). At most ten checks per 15 minutes per tenant. The code is never logged or echoed.
- Both are platform owners only, for the tenant in `X-Tenant-ID` or the platform tenant. Meta refusals answer 422 like the others, with hints for 136024 (Meta could not check the code) and 136025 (wrong or expired code).

`token_source=platform` is what makes sends, the template sync, the profile editor and Disconnect use the platform system user's token with the tenant's own number and account IDs (`Manager.tenantWhatsAppSettings`). Without that marker the platform token is never used for a tenant number. Only a platform owner can set the marker through the settings form, and a tenant cannot change the number or account of a managed link there. Disconnect removes the marker with the other connection rows, and a later Embedded Signup removes it too, so the tenant's own token takes over.

**A number ID saved on its own (fixed 2026-11-14).** Hadia's number (phone number ID 1471029032759769) was created in WhatsApp Manager and its ID pasted into the old "Manual Setup: Phone Number ID" field. That form saved only `phone_number_id`: no `waba_id`, no token and no `token_source`. The settings page then said "connected" while every send was skipped ("no WhatsApp number registered for this tenant"), and the template and profile pages answered 400 asking for an Embedded Signup reconnect. I closed that path:

- The UI no longer has the manual field. A platform owner uses "Link a number from our portfolio" with both IDs; a tenant connects with Embedded Signup. A saved number ID without its account now shows as "Number saved but not linked yet", and the profile and templates cards stay hidden until it is linked.
- `POST /api/v1/providers/settings` refuses (422) a whatsapp/meta_cloud save that would leave a tenant with a `phone_number_id` and no `waba_id`, no token and no `token_source=platform`. A platform owner is told to use the portfolio link with the two IDs; anyone else is told to connect with Embedded Signup or ask Codevertex support. The platform's own row is not affected.
- A tenant already in that state gets `ErrTenantNumberUnlinked`: the template and profile routes answer 409 saying the number has to be linked from our portfolio, and a send still counts as `ErrNoWhatsAppNumber` (the worker skips it) with the same explanation in its error.

Running the managed link for that tenant overwrites the half-saved rows, so nothing else needs cleaning up first.

#### Tenant template sync (own WhatsApp Business Account)

Meta approves message templates per WhatsApp Business Account (WABA). A tenant that connects its own number through Embedded Signup gets a new WABA with none of our templates, so every template send from its number fails until they exist there. Hadia hit exactly this (WABA 1625290866305102), while Urban Loft worked because its WABA already had them.

I sync only the templates a tenant can actually send (owner decision "Only what the tenant uses"), and I do it automatically after a successful Embedded Signup plus on demand from a button (owner decision "Auto-sync on connect + button").

- Code: `internal/whatsapp/tenanttemplates` (selection, usage sources, sync and status), reusing `internal/whatsapp/templatesync` against the tenant's WABA and token from `Manager.LoadTenantWhatsAppTemplateCredentials`. That loader reads only the tenant's own whatsapp/meta_cloud row (`waba_id`, encrypted `access_token`) and never falls back to the platform WABA.
- Routes (tenant admins, the billing-manage permission that connects the number; the tenant comes from the token, X-Tenant-ID only for a platform owner):
  - `GET /api/v1/settings/whatsapp/templates`: each selected template with its Meta status (APPROVED, PENDING, REJECTED with Meta's reason, or MISSING).
  - `POST /api/v1/settings/whatsapp/templates/sync` with `{"dry_run": false}`: submits up to 10 missing templates per call and returns `remaining`; the UI calls again until it is 0.
- Auto-sync: Embedded Signup starts `Service.AutoSync` in the background once the number is saved. It runs batch after batch on a detached context (10 minute limit), logs the outcome and never changes the signup response.

**Which templates a tenant gets.** The map lives in `internal/whatsapp/tenanttemplates/selection.json`. Setting `WHATSAPP_TENANT_TEMPLATE_MAP_FILE` to a JSON file of the same shape replaces it without a release.

| Service or product | Manifest prefixes |
|---|---|
| always (shared) | `auth_`, `subscription_`, `credits_`, `broadcast_`, `occasion_`, `notifications_test_` (the provider Test button's template) |
| ordering | `ordering_` |
| pos | `pos_` |
| logistics | `logistics_` |
| inventory | `inventory_` |
| treasury, finance | `finance_` |
| erp | `finance_`, `hrm_`, `payroll_` |
| hrm / payroll | `hrm_` / `payroll_` |
| isp, ispbilling | `ispbilling_` |
| library | `library_` |
| maskani | `maskani_` |
| digitika | `digitika_` |
| hadia | `hadia_` |
| projects / ticketing | `projects_` / `ticketing_` |
| marketflow | `mf_lead_` |
| the_nook, the-nook, `tenant:the-nook` | `the_nook_` (The Nook's own templates, no other tenant gets them) |

A tenant uses a service when any source names it:

1. The caller's token: `active_service_tags` and `active_products`, read only when the token belongs to that tenant (a platform owner acting for a tenant carries the platform's own entitlements).
2. The tenant's delivery logs from the last 180 days, any channel and outcome: the first segment of the template id, so `ordering/order_placed` means ordering and `hadia/gift_receipt` means hadia. A WhatsApp send skipped for want of a template still counts. A send refused for credits before queuing writes no log row.
3. The tenant itself, as `tenant:<slug>` from the tenants table. A `tenant:` entry carries templates written for that one tenant, so they reach its WABA on the first sync after its number is linked, before it has sent anything. The Nook (`tenant:the-nook`) is the first.

Names in neither list are ignored (`whatsapp/inbox_reply` is a free reply inside the 24 hour window and needs no template). Platform-only templates (`codevertex_` enquiries, `provider_balance_low`) appear in no list, so they never reach a tenant's WABA.

#### Business profile and display name (tenant numbers)

On 2026-11-12 Hadia's newly connected number (phone number ID 1446431481882844, WABA 1625290866305102) showed customers a bare number: no name, no photo. Two separate things in Meta decide how a Cloud API number looks, and I manage both per tenant.

**1. The display name (`verified_name`).** This is the name given at signup, and Meta reviews it. What Meta's documentation says, checked on 2026-11-12:

- The display name always appears in the number's WhatsApp profile. It appears at the top of individual chats and in the chat list only once the name is approved through display name verification ([Display names](https://developers.facebook.com/documentation/business-messaging/whatsapp/display-names)).
- That verification is not something I can request: it runs on its own when the business reaches a higher messaging limit ([Display names](https://developers.facebook.com/documentation/business-messaging/whatsapp/display-names)). A new business portfolio starts at a messaging limit of 250; it reaches 2,000 by completing Meta Business Verification, through partner verification, or by sending 2,000 delivered messages outside customer service windows to unique numbers within 30 days with high quality templates ([Messaging limits](https://developers.facebook.com/docs/whatsapp/messaging-limits)).
- Until then, for a business that has not completed Business Verification, the name shows only in small text next to the phone number in the contacts view, not in the chat list or the chat itself; after verification it shows in both ([AWS End User Messaging, WhatsApp business account types](https://docs.aws.amazon.com/social-messaging/latest/userguide/whatsapp-business-account.html), which restates Meta's rule; Meta's own page above gives the same condition in shorter form).
- A customer who saved the number under their own name sees that name instead ([Display names](https://developers.facebook.com/documentation/business-messaging/whatsapp/display-names)).
- An Official Business Account adds a checkmark in the profile and chat header. It needs a verified business portfolio, two step verification on the number and a notable, often searched brand; Meta decides at its discretion ([Official Business Accounts](https://developers.facebook.com/documentation/business-messaging/whatsapp/official-business-accounts/)).
- `name_status` values: `APPROVED`, `AVAILABLE_WITHOUT_REVIEW`, `PENDING_REVIEW`, `DECLINED`, `EXPIRED`, `NONE` ([Phone numbers](https://developers.facebook.com/docs/whatsapp/cloud-api/phone-numbers)). A requested change shows as `new_display_name` and `new_name_status`. A name can be changed 10 times in 30 days; once a new name is approved the number must be registered again (`POST /{phone-number-id}/register`) within 14 days, and registering before approval does nothing ([Display names](https://developers.facebook.com/documentation/business-messaging/whatsapp/display-names)).

The phone number endpoint gives no reason for a declined name; Meta sends it only in the `phone_number_name_update` webhook, which I do not store yet, so the settings page explains the usual cause (the name must match the registered business or brand) instead.

So for Hadia the name will only show in chats once Hadia's business portfolio is verified and its limit rises. The photo and profile below show right away.

**2. The business profile.** `GET` and `POST /{phone-number-id}/whatsapp_business_profile` ([Business profiles](https://developers.facebook.com/docs/whatsapp/cloud-api/reference/business-profiles)). Fields and Meta's limits, all enforced before calling Meta:

| Field | Limit |
|---|---|
| `about` | 1 to 139 characters, cannot be empty |
| `address` | 256 characters |
| `description` | 512 characters |
| `email` | 128 characters, valid email |
| `websites` | at most 2, each at most 256 characters, with `http://` or `https://` (I add `https://` when missing) |
| `vertical` | one of Meta's 21 categories (`RESTAURANT`, `RETAIL`, `BEAUTY` ...) or empty |
| `profile_picture_handle` | a handle from the Resumable Upload API |

POST needs `"messaging_product": "whatsapp"`. The GET answer is wrapped in `data[0]` and carries `profile_picture_url` once a photo is set.

**The photo.** Meta's [Resumable Upload API](https://developers.facebook.com/docs/graph-api/guides/upload): `POST /{app-id}/uploads?file_name&file_length&file_type` opens a session (`{"id":"upload:..."}`, sometimes with its own `?sig=` query, which I keep as given), then `POST /upload:{session}` with the raw bytes, header `file_offset: 0` and `Authorization: OAuth <token>` (OAuth, not Bearer) returns `{"h": "<handle>"}`, which I set as `profile_picture_handle`. The app ID is the platform's `app_id` on Platform > Providers > WhatsApp (`WHATSAPP_APP_ID` as fallback); the token is the tenant's own business token from Embedded Signup. Upload file types are PDF, JPEG, PNG and MP4; I accept JPEG and PNG only, sniffed from the bytes. The current Cloud API reference names no size or dimension limits, so I apply Meta's published profile photo rules: at most 5 MB, at least 192x192 (640x640 is best; WhatsApp crops to a circle, so the logo should sit in the middle).

**Code and routes.**

- Service: `internal/whatsapp/profile` (`Get`, `Update`, `SetPhotoBytes`, `SetPhotoFromURL`, `SyncFromBranding`, `AutoSync`). Credentials come from `Manager.LoadTenantWhatsAppProfileCredentials`: the tenant's own whatsapp/meta_cloud row only (`phone_number_id`, encrypted `access_token`, optional `api_version`), never the platform's number. The Graph version is `whatsapp.GraphVersion`.
- Branding comes from auth-api the same way the worker's email templates get it (`profile.AuthAPIBranding`): the local tenant row gives the slug, then the shared cache library's `GetTenantDetails` gives name, `logo_url`, `contact_email`, `website`, and metadata `tagline` (used as `about`), `description` and `address` when present.
- Routes, tenant admins only (billing-manage, the same guard as the template routes; the tenant comes from the token, X-Tenant-ID only for a platform owner). Meta calls run on a detached context with a 2 minute limit:
  - `GET /api/v1/settings/whatsapp/profile`: display name, its status and any pending new name, quality rating, the profile fields and photo URL.
  - `PUT /api/v1/settings/whatsapp/profile`: any of `about`, `address`, `description`, `email`, `websites`, `vertical`; answers with the profile as Meta now has it.
  - `POST /api/v1/settings/whatsapp/profile/photo`: multipart field `file`, or `{"url": "..."}` (http, https or a `data:` URI). A URL is only fetched from a public address: loopback, private, link local and carrier grade NAT ranges are refused, redirects included.
  - `POST /api/v1/settings/whatsapp/profile/sync-branding`: fills only the empty fields, and the photo when none is set, from the branding. Returns `filled`, `warnings` (an SVG logo, an invalid email) and the profile.
- Errors: no connected number or a value Meta would refuse is a 400 with a plain reason; Meta's own refusal is a 502 carrying Meta's message, code and `fbtrace_id`.
- After Embedded Signup: `WithProfileAutoSync(Service.AutoSync)` runs `SyncFromBranding` in the background next to the template auto-sync, after a successful save only, with a 3 minute limit. It only logs; it never changes the signup answer.

To fix Hadia's number now: open Settings > Providers > WhatsApp as a Hadia admin and press "Use our logo and details", or call `POST /api/v1/settings/whatsapp/profile/sync-branding` as a platform owner with `X-Tenant-ID` set to Hadia's tenant ID.

#### WhatsApp costs report (platform owners)

I decided on 2026-11-12 to build a platform cost report: for every WhatsApp Business Account (WABA) we send from, and every number on it, what Meta charged next to what the tenant paid us in WhatsApp credits, so I can see the margin per tenant. It lives at Platform > WhatsApp costs in notifications-ui.

- Route: `GET /api/v1/platform/whatsapp/costs?from=YYYY-MM-DD&to=YYYY-MM-DD` under the `/platform` group (super admin role), and the handler also requires the signed `is_platform_owner` claim because the report shows every tenant's money. The UI tab gates on that claim too (`isPlatformOwnerClaim`), not on the codevertex slug. Both dates are whole UTC days and inclusive; without them the report covers this month so far. At most 366 days.
- Accounts: the platform tenant's own whatsapp/meta_cloud row (its `waba_id`, read with the platform Meta token from `LoadPlatformMetaCredentials`) and every tenant row holding a `waba_id` (`Manager.WhatsAppCostAccounts`). Rows are grouped by WABA. Tokens follow the same managed link rule as sending (`tenantWhatsAppSettings`): a tenant row with `token_source=platform` uses the platform token, any other row only its own, and a row with none shows "no token" on its block. That is how a tenant number inside the platform WABA (Urban Loft's today) is covered.
- Meta's side, per WABA: `GET /{version}/{waba_id}?fields=currency,pricing_analytics.start(S).end(E).granularity(DAILY).dimensions(PHONE,PRICING_CATEGORY)` with the token as a bearer header, then `GET /{version}/{waba_id}/phone_numbers?fields=id,display_phone_number,verified_name` to name the numbers. `start` and `end` are UNIX timestamps (end is the day after `to`). Each data point carries `phone_number`, `pricing_category`, `volume` and `cost`, so the shared platform WABA splits per number by matching the digits of `phone_number` to `display_phone_number`. The number's owner is the provider row naming its `phone_number_id`; any other number on the platform WABA is the platform's.
- Meta facts I relied on (checked 2026-11-13): granularity is `HALF_HOUR`, `DAILY` or `MONTHLY`; dimensions are `COUNTRY`, `PHONE`, `PRICING_CATEGORY`, `PRICING_TYPE` and `TIER`; categories include `MARKETING`, `MARKETING_LITE`, `UTILITY`, `AUTHENTICATION`, `AUTHENTICATION_INTERNATIONAL`, `SERVICE` and `REFERRAL_CONVERSION` (the report folds the lite and international ones into their parents and anything else into "other"); cost is approximate and "in your Messaging account's currency", which the WABA's `currency` field names; the lookback is one year since 2025-12-01; `COST` is not returned for accounts on a Solution Partner's credit line. Meta states no data delay, only that the figures are approximate and can differ from the invoice, so the page says the latest day may still be filling in and that the invoice is the final word. Sources: [WhatsApp analytics](https://developers.facebook.com/docs/whatsapp/business-management-api/analytics), [WhatsApp Business Account reference](https://developers.facebook.com/docs/graph-api/reference/whats-app-business-account/), [pricing](https://developers.facebook.com/documentation/business-messaging/whatsapp/pricing).
- Our side: subscriptions-api `GET /api/v1/s2s/credits/whatsapp-usage?from=&to=` (service key). Per tenant and wallet (`whatsapp_marketing`, `whatsapp_utility`, `whatsapp_authentication`, `whatsapp_service`, and `whatsapp_quota` for the retired tiers' shared allowance): credits bought and the KES paid for them, credits used net of refunds, overage KES, and a credits value (credits used at today's unit price plus overage). The admin overview and tenant list there only cover the current month without per tenant KES, so this endpoint is new.
- Money: Meta's cost is shown in the WABA's currency and in KES, converted with treasury's rate the same way marketflow-ai does it (`internal/fxrate`: `GET {TREASURY_API_URL}/api/v1/s2s/{FX_PLATFORM_TENANT_SLUG}/exchange-rates/convert?from=USD&to=KES&amount=1` with the internal service key, cached in Redis for an hour with a last good fallback; defaults `https://booksapi.codevertexafrica.com` and `codevertex`). The margin is credits value less Meta's cost in KES. When no rate can be read the row says "rate unavailable" and the margin is left out; the totals in KES need every WABA read and converted.
- A WABA whose pricing data points carry no `phone_number` (Meta did not split by number) gets one "whole account" row with its total, logged once per WABA, and the report still renders.
- Tenants with credit movement and no number of their own send from the platform number. They are listed under "Tenants sending from the platform number" and their Meta cost is inside the platform number's row.
- Resilience: Meta and subscriptions-api are called on a context detached from the request (60 seconds overall, 20 seconds per Meta call), WABAs in parallel. A WABA Meta refuses (or one with no token) shows Meta's message on its block and the rest of the report still renders; a subscriptions-api failure shows as `credits_error`.
- Cache: Redis key `notifications:whatsapp-costs:v1:{from}:{to}` for one hour, or five minutes when any part failed, so a passing outage is not shown for an hour. `cached: true` marks a saved copy.

---

## Event-Driven Architecture

### Inbound Events (Consumed)

**Event Format**:
```json
{
  "event_id": "uuid",
  "event_type": "treasury.invoice.due",
  "tenant_id": "tenant-uuid",
  "timestamp": "2024-12-05T10:30:00Z",
  "data": {
    "invoice_id": "inv-uuid",
    "customer_email": "customer@example.com",
    "amount": 1000.00,
    "due_date": "2024-12-10"
  }
}
```

**Event Processing Flow**:
1. Consume event from NATS JetStream
2. Map event type to template and channel
3. Fetch recipient data (email/phone) from auth-service or event payload
4. Render template with event data
5. Select provider based on tenant configuration
6. Send notification via provider
7. Log delivery attempt
8. Publish delivery status event

**auth.tenant.merge.requested** (JetStream stream `auth`, durable and queue `notifications-tenant-merge`,
2026-12-24): auth merges a business (S) into another (T) as one of its outlets and asks each service for its
step (auth-api `docs/integrations.md`, "Merge events"). Only a request whose `steps` names `notifications` is
ours (`internal/modules/tenantmerge`). In one transaction:
- always: S's provider settings become settings of the outlet S became (`hq_outlet_id`), S's opt-outs, users
  and push devices move to T;
- with `history: true`: S's broadcasts and their recipients, its delivery log and its WhatsApp inbox move too,
  each broadcast and log row stamped `metadata.outlet_id` and `metadata.merged_from`;
- a row T already holds under the same key (an opt-out, a user's email, a sender key for that outlet) stays T's;
  S's copy is left on S and counted in the answer's `left`;
- S's own settings, roles, occasions, announcements and digests stay on S.

A `service_configs` row (tenant T, key `tenant_merge.<merge_id>`) records what moved, so a redelivered request
is answered again and moves nothing. A request without an outlet is answered failed at once; any other error is
retried and answered failed on the fifth delivery.

### Outbound Events (Published)

**notifications.tenant.merge.completed** and **notifications.tenant.merge.failed** (outbox, aggregate
`notifications.tenant.merge`, aggregate id = merge id, tenant = T): the answer to a merge request, payload
`{merge_id, service: "notifications", rows, moved: {table: n}, left: {table: n}}` or `{merge_id, service,
reason}`.

**notifications.delivery.status** (JetStream): the final outcome of a message whose metadata carries `source_service`, `reference_type` and `reference_id`. Messages without these keys publish nothing.

```json
{
  "event_type": "delivery.status",
  "aggregate_type": "notification",
  "tenant_id": "tenant-uuid",
  "payload": {
    "tenant_id": "tenant-uuid",
    "source_service": "treasury",
    "reference_type": "invoice",
    "reference_id": "INV-1001",
    "channel": "email",
    "template": "invoice_due",
    "recipients": ["customer@example.com"],
    "status": "sent",
    "request_id": "uuid",
    "error": "present only when status is failed"
  }
}
```

---

## Two-Tier Configuration Management

### Tier 1: Developer/Superuser Configuration

**Visibility**: Only developers and superusers

**Configuration Items**:
- Provider API keys and secrets
- SMTP credentials
- Webhook signing secrets
- Encryption keys
- Database credentials

**Storage**:
- Encrypted at rest in database
- K8s secrets for runtime
- Vault for production secrets

**Management**:
- Admin API endpoints (superuser only)
- Encrypted storage with AES-256-GCM
- Key rotation every 90 days

### Tier 2: Business User Configuration

**Visibility**: Normal system users (tenant admins)

**Configuration Items**:
- From email address
- From name
- SMS short code
- Template branding (colors, logos)
- Notification preferences
- Channel enable/disable
- Rate limits

**Storage**:
- Plain text in database (non-sensitive)
- Tenant-specific configuration tables

**Management**:
- Self-service API endpoints
- Tenant admin UI
- Tenant-scoped access control

**Inherited settings (added 2026-11-17)**: a tenant without its own email or SMS account sends with
the platform's (Platform > Providers), as `internal/providers/provider_scope.go` resolves it: an SMTP
account belongs to the tenant once it saves its own host, a Brevo or Africa's Talking account once it
saves its own API key. `GET /api/v1/providers/settings?provider_type=&provider_name=` still returns the
tenant's own values in `settings`, and for such a tenant adds:

```json
{
  "inherited_from": "platform",
  "effective": {"host": "...", "port": "465", "username": "...", "from": "...", "reply_to": "..."},
  "inherited_keys": ["from", "host", "port", "reply_to", "username"]
}
```

For an outlet of a business that has its own account, `inherited_from` is `business` and the values are
that account's.

`effective` never holds a password or API key. The inherited account's host, port and username are
only returned to a platform owner; anyone else gets the sender values (from, reply-to, sender name),
with the scope's own on top. Settings > Providers shows these read only, marked "Inherited from the
business" or "Inherited from Platform > Providers", until the user picks "Use custom settings for this
tenant" ("Give this outlet its own account" for an outlet). Saving the form writes only the rows of the
business or outlet and skips empty values, so the values above it are never changed or blanked by it. WhatsApp never inherits (a tenant without a number of its
own is never sent through the platform's).

---

## Integration Security

### Authentication

**JWT Tokens**:
- Validated via `shared/auth-client` library
- JWKS from auth-service
- Token claims include tenant_id for scoping

**API Keys** (Service-to-Service):
- Stored in K8s secrets
- Rotated quarterly
- Per-tenant API keys for external integrations
- Outbound calls carry `X-API-Key: INTERNAL_SERVICE_KEY`. The worker's plan expiry check
  (`GET {SUBSCRIPTIONS_API}/api/v1/subscriptions/expiring`, every 6 hours) sent none until
  25 December 2026, so it got 401 and no plan expiry warning went out. subscriptions-api now serves
  that list to internal services and platform owners only.

### Authorization

**Tenant Isolation**:
- All requests scoped by tenant_id
- Provider credentials isolated per tenant
- Templates isolated per tenant

**RBAC**:
- Service-level roles (admin, operator, viewer)
- Tenant admin roles (manage templates, preferences)
- Fine-grained permissions per operation

### Secrets Management

**Encryption**:
- Secrets encrypted at rest (AES-256-GCM)
- Decrypted only when used
- Key rotation every 90 days

**Access Control**:
- Tier 1 secrets: Superuser only
- Tier 2 configuration: Tenant admin access
- Audit logging for all secret access

### Webhook Security

**Signature Verification**:
- HMAC-SHA256 signatures
- Secret shared via K8s secret
- Timestamp validation (5-minute window)
- Nonce validation (prevent replay attacks)

---

## Error Handling & Resilience

### Retry Policies

**Exponential Backoff**:
- Initial delay: 1 second
- Max delay: 30 seconds
- Max retries: 3

**Provider Failover**:
- Primary provider failure → Fallback provider
- Health checks every 30 seconds
- Automatic failover on consecutive failures

### Circuit Breaker

**Configuration**:
- Opens after 5 consecutive failures
- Half-open after 60 seconds
- Closes on successful request

**Use Case**: Prevent cascading failures when provider is down

### Dead Letter Queue

**Configuration**:
- Failed events after max retries → DLQ
- Manual reconciliation interface
- Alert on DLQ size threshold

### Monitoring

**Metrics**:
- Delivery success/failure rates
- Provider latency (p50, p95, p99)
- Event processing latency
- Template rendering latency

**Alerts**:
- High failure rate (>5%)
- Provider unavailability
- DLQ size threshold
- Rate limit exceeded

---

## References

- [Brevo API Documentation](https://developers.brevo.com/)
- [Africa's Talking SMS Documentation](https://developers.africastalking.com/docs/sms/overview)
- [WhatsApp Cloud API Documentation](https://developers.facebook.com/docs/whatsapp/cloud-api)
- [Firebase Cloud Messaging Documentation](https://firebase.google.com/docs/cloud-messaging)
- [NATS JetStream Documentation](https://docs.nats.io/nats-concepts/jetstream)

