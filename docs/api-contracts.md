# API & Event Contracts

## REST Endpoints

- `POST /api/v1/notifications/messages`
  - Tenant named in the body (`tenant`, ID or slug). Optional `cc`, `attachments` (base64) and an `Idempotency-Key` header; a repeat returns `{ status: "duplicate", requestId }` with the original id
  - Create notification intent with channel metadata, template reference, personalization data
  - Response: `202 Accepted` with `{ status: "queued", requestId: "..." }`
  - **Rate Limited**: Per-channel daily limits based on subscription plan:
    - `email_notifications_per_day`: Starter=50, Growth=500, Professional=5,000
    - `webhook_calls_per_day`: Starter=100, Growth=1,000, Professional=10,000
  - **Billed per message** (no rate limit): SMS and WhatsApp are charged by subscriptions-api. A tenant needs an active
    subscription with the channel activated by buying credits. SMS is credits only (KES 1 per segment per recipient):
    a send that does not fit the SMS credits is refused with a "buy SMS credits" message, and auto top-up, where the
    tenant switched it on, buys more before that happens. WhatsApp is prepaid credits sold per
    message category, 1 credit per message per recipient, and a send spends only its own category: "Promotions and
    broadcasts" (Meta MARKETING), "Order, payment and account updates" (UTILITY), "Login and verification codes"
    (AUTHENTICATION) and "Replies to customers" (SERVICE: free-form text, including inbox replies). The category comes
    from the message's `metadata.template_name` through `internal/whatsapp/templatesync/templates.json`; no template means
    a reply. The monthly WhatsApp plans were retired on 2026-11-12. The API answers `402` with an `error` of
    `no_subscription`, `service_not_activated`, `insufficient_credits` or `overage_cap` and the `service` it checked.
    The provider Test button consumes no credits. Since 2026-11-16 it sends the UTILITY template
    `notifications_test_message_v2` (params: request time in EAT and a `T-` reference, in every tenant's shared
    template set), which reaches any number and which Meta bills to the tenant's own account. It replaces
    `notifications_test_message_v1`, which Meta approved as MARKETING: billed at the marketing rate, and every test after
    the first to the same person failed with 131049 (Meta's per person marketing limit). Until that template is approved on the account it falls back to a
    free text, which only arrives inside the 24 hour window, and the answer says which one went. The platform tenant, the demo tenant and exempt tenants are
    never charged. `GET /api/v1/settings/whatsapp/credit-categories` lists the categories in plain words with
    the tenant's own messages of the last 90 days in each.
    Event-driven SMS and WhatsApp for a tenant that may not pay are dropped before they are queued and are not logged
    (see `docs/channel-routing.md`, Paid channel gate).
  - Each recipient counts as one unit. Returns `429` with `X-RateLimit-*` headers when exceeded.
  - Sample payloads:

```json
{
  "channel": "email",
  "tenant": "codevertex",
  "template": "invoice_due",
  "to": ["customer@example.com"],
  "data": {
    "name": "Jane",
    "invoice_number": "INV-1001",
    "amount": "KES 1,200",
    "due_date": "2025-11-30",
    "payment_link": "https://pay.example.com/invoices/INV-1001",
    "brand_name": "codevertex",           // optional overrides; if absent, defaults from DB or tenant slug
    "brand_email": "hello@bengobox.com",  // optional
    "brand_phone": "+254700000000",       // optional
    "brand_logo_url": "https://cdn.example.com/logo.png" // optional
  },
  "metadata": {
    "subject": "Invoice INV-1001 is due",
    "provider": "smtp"
  }
}
```

```json
{
  "channel": "sms",
  "tenant": "codevertex",
  "template": "otp",
  "to": ["+254700000000"],
  "data": { "otp": "123456", "ttl_minutes": 5, "brand_name": "codevertex" },
  "metadata": { "provider": "africastalking" }
}
```

  - WhatsApp template send. `template` is the notification id (the body file `templates/whatsapp/<id>.txt`
    must exist; it is rendered from `data` and is what the delivery log and the notification settings use).
    The Meta template and its values go in `metadata`: `template_name` (a name in
    `internal/whatsapp/templatesync/templates.json`, which also decides which WhatsApp credits it spends),
    `template_params` (the body values in `{{1}}`..`{{n}}` order, all strings), `template_button_param` (the
    suffix of the URL button, never a full URL) and optionally `template_language` (default `en_US`). A tenant
    key always sends as its own tenant; `tenant` in the body is ignored for it. Example, The Nook's booking
    confirmation (policy section 5c):

```json
{
  "channel": "whatsapp",
  "tenant": "the-nook",
  "template": "the_nook/booking_confirmed",
  "to": ["+254712345678"],
  "data": {
    "first_name": "Amina",
    "reference": "NK-24817",
    "check_in": "Fri 9 Jan 2027",
    "check_out": "Sun 11 Jan 2027",
    "check_in_time": "2:00 PM"
  },
  "metadata": {
    "template_name": "the_nook_booking_confirmed_v1_btn",
    "template_params": ["Amina", "NK-24817", "Fri 9 Jan 2027", "Sun 11 Jan 2027", "2:00 PM"],
    "template_button_param": "booking/q7Hk2mPx9TdW"
  }
}
```

- `POST /api/v1/notifications/messages/render`
  - Renders one template for the caller's data and sends nothing. Added on 20 December 2026 so a tenant that
    sends from its own mailbox or SMS account (The Nook) still takes its words from here, and the text of every
    message exists in one place.
  - Same credential and permission as `POST /api/v1/notifications/messages`. The tenant comes from the
    credential; `tenant` in the body only counts for platform owners. Nothing is charged, logged or rate
    limited.
  - Body: `{ "template": "the_nook/booking_confirmed", "data": { ... } }`. `template` is an id of lowercase
    letters, digits and `_` with at least one `/`. An optional `outlet` (an outlet id or code of the tenant,
    added 24 December 2026) shows that outlet's brand over the tenant's, as a send naming it does.
  - Answer `200`: `{ "template", "subject", "html", "text", "sms", "whatsapp" }`. `html` is the email in the
    shared layout with the tenant's saved branding applied over the brand keys in `data`, exactly as the worker
    builds it; `subject` comes from the template's own `{{ define "subject" }}` block (empty when it has none);
    `text` is the plain text part. `sms` and `whatsapp` are the rendered `templates/sms/<id>.txt` and
    `templates/whatsapp/<id>.txt`, empty when that file does not exist.
  - Errors: `400` `invalid_body`, `invalid_template` or `tenant required`; `404` `template_not_found` (no
    email, SMS or WhatsApp file for the id); `422` `render_failed`. A caller should treat `5xx`, `429` and no
    answer as worth retrying with growing gaps.
  - Email subjects: when a send names a template with a `subject` block and gives no `metadata.subject`, the
    worker uses the template's subject too.

#### A message for one outlet (`metadata.outlet_id` or `metadata.outlet_code`)

Added on 24 December 2026 for a business that joins another as one of its outlets (auth's tenant merge).
A tenant-scope send may name one of its tenant's outlets in `metadata.outlet_id` (the auth outlet id) or
`metadata.outlet_code`; a platform-scope send ignores both.

- The outlet's effective brand comes from auth-api's public outlet list (`GET /api/v1/tenants/{slug}/outlets`,
  its `effective_brand`) through the shared cache (`github.com/Bengo-Hub/cache` v0.5.12,
  `GetOutletBranding`), kept for `OUTLET_BRAND_TTL` (default `10m`). It is applied over the tenant's brand:
  what the outlet set wins, the rest is the tenant's.
- Email and SMS go out from the outlet's own account when it saved one, else the tenant's, else the
  platform's, in both sender modes (since 26 December 2026; an `own` outlet used to skip the tenant's).
  WhatsApp never falls back for an outlet with sender mode `own`: it sends nothing until the outlet has its
  own number. An `inherit` outlet without a number uses the tenant's.
- The email of an `own` outlet shows the outlet's name and, with no Reply-To of its own, replies go to the
  outlet's contact email.
- Provider settings can belong to one outlet (`provider_settings.outlet_id`, empty for the tenant's own). An
  outlet's settings for a provider are taken as one account and are never mixed key by key with the tenant's;
  without an account it may still set the sender address, sender name, sender ID and Reply-To.
- Messages the worker builds from order, delivery, stock, POS and payment events name the event's
  `outlet_id` (`messaging.EventOutlet`), so they follow the same rules.
- When auth cannot be read, the outlet's last read brand is used; an outlet never read sends as its tenant
  and the worker logs `outlet brand not read`.

#### A key bound to one outlet

Added on 24 December 2026. auth-api binds a merged business's own App keys to the outlet it became (App
`metadata.outlet_id`; key validation and client_credentials tokens return `outlet_id`). Such a key:

- sends as that outlet: `metadata.outlet_id` is set to it and any `metadata.outlet_code` is dropped, whatever
  the caller names. `POST /notifications/messages/render` renders as that outlet too;
- may call only `POST /notifications/messages`, `POST /notifications/messages/render`,
  `GET /notifications/credits` and `GET /sandbox/messages`. Every other tenant route answers 403
  `this key acts for one outlet and may only send`, because delivery logs, the WhatsApp inbox and settings
  belong to the whole business the outlet joined.

A user's outlet claim changes nothing here: it is where they signed in, not a limit on what they send.

#### Who may send for another tenant

Only the signed platform-owner claim: a platform owner's token, or a platform App key (role `superuser`;
the shared internal service key producers send with is one). Such a caller may name a tenant in the body
`tenant` or in `X-Tenant-ID`. Every other caller sends and reads as its own tenant, and a tenant's own App
key is one of them even though it is a service caller. Until 24 December 2026 any App key counted as
privileged, so a tenant's key could send and read for another tenant.

A tenant's App key also needs a notifications scope (`notifications:...` or `*`); a key made for another
service gets 403 `key has no scope for notifications` (auth-client v0.22.1 `ScopeCovers`).

### The Nook messages (`the_nook/*`)

The Nook's site sends every email and SMS by template id and data (20 December 2026). Through Codevertex it
posts `POST /api/v1/notifications/messages` with `template` and `data` and no `metadata.subject`; from its own
mailbox or Africa's Talking it first calls the render endpoint above and sends what comes back. The words are in
`templates/email/the_nook/` and `templates/sms/the_nook/`; WhatsApp uses `templates/whatsapp/the_nook/` as
described in [whatsapp-template-policy.md](whatsapp-template-policy.md) section 5c.

Every value is a string, already formatted by The Nook. A key with no value is left out, and the templates
drop the line that would use it.

| Key | Meaning | Example |
|-----|---------|---------|
| `brand_name`, `brand_primary_color`, `brand_header_bg`, `brand_email`, `brand_phone`, `brand_note` | The shared layout: sender name, olive button and border, cream header, contacts, and the address in the footer. The tenant's saved branding wins over these, as for every tenant. | `The Nook Busia`, `#4A5A2C`, `#F7F3EA` |
| `first_name` | Guest's first name | `Amina` |
| `reference` | Booking reference | `NK-24817` |
| `check_in`, `check_out` | Stay dates, long form | `Fri 9 Jan 2027` |
| `check_in_short`, `check_out_short` | Stay dates for SMS | `Fri 9 Jan` |
| `check_in_time`, `check_out_time` | House times | `2:00 PM`, `10:00 AM` |
| `guests` | Number of guests | `2` |
| `total` | Booking total | `KES 11,000` |
| `booking_url` | Guest's private booking page (guest messages only) | `https://thenookbusia.com/booking/<token>` |
| `guest_name`, `guest_phone`, `panel_url` | Guest contact and the booking in the panel (owner messages only) | `Amina Odhiambo`, `0712 345 678` |
| `refund_note` | Refund line of a cancellation (`booking_cancelled`) | `We are refunding KES 11,000.` |
| `amount` | Refund amount (`refund_sent`) | `KES 11,000` |
| `directions`, `arrival_note` | Directions and arrival notes (`arrival_reminder`) | |
| `review_url` | Review page (`review_request`) | `https://g.page/r/...` |
| `year`, `year_url` | The year and the guest's Year in Review page (`year_in_review`) | `2026`, `https://thenookbusia.com/booking/<token>/year` |
| `channel_name`, `unit_name`, `nights`, `clash_with` | A calendar clash (`calendar_clash`); `panel_url` opens Calendar sync | `Airbnb`, `The Studio` |
| `channel_name`, `unit_name`, `failures`, `last_error` | A calendar that stopped syncing (`calendar_down`) | `5`, `The channel answered 503.` |

| Template | Goes to | Email and SMS |
|----------|---------|---------------|
| `the_nook/booking_confirmed` | guest | both, plus WhatsApp |
| `the_nook/dates_gone` | guest | both |
| `the_nook/booking_cancelled` | guest | both |
| `the_nook/booking_moved` | guest | both |
| `the_nook/refund_sent` | guest | both |
| `the_nook/arrival_reminder` | guest | both, plus WhatsApp |
| `the_nook/review_request` | guest | both, plus WhatsApp |
| `the_nook/year_in_review` | guest who agreed to hear from us, sent by the owner from the panel | both |
| `the_nook/owner_new_booking` | owner | both |
| `the_nook/owner_attention` | owner | both |
| `the_nook/calendar_clash` | owner | both |
| `the_nook/calendar_down` | owner | both |

`the_nook/year_in_review` is marked marketing in the preferences registry (`Marketing: true`), so a send of
it drops every recipient who unsubscribed from or replied STOP to the tenant on that channel, and an email to
one recipient carries its own unsubscribe link (`unsubscribe_url`, shown as "Stop these emails", plus the
List-Unsubscribe headers). When the opt-outs cannot be read the message is held and logged as skipped.

The render tests (`internal/http/handlers/render_test.go`) render all twelve with this data and check the
subject, the layout, and that each SMS stays within two parts.

- `GET /api/v1/notifications/credits`
  - The remaining credits of the caller's own tenant per message kind, read only. Added on 19 December 2026
    for The Nook's panel, which holds a tenant API key.
  - Who may call: a tenant API key (`X-API-Key`, `bng_*`) with the `notifications:read` or
    `notifications:write` scope, or `notifications:*` (write implies the right to see what it spends; any other key gets `403`
    `insufficient_scope`), or a signed-in user with the notifications view permission.
  - The tenant is always the one the credential belongs to. No tenant id is read from the request:
    `X-Tenant-ID` and `?tenantId=` have no effect here, for platform owners too.
  - Balances are owned by subscriptions-api. I forward the caller's own credential to its tenant route
    `GET /api/v1/credits`, which resolves the same tenant from that credential; the platform service key is
    never used for this call. A good answer is cached per tenant for 30 seconds (`cached: true`). When
    subscriptions-api does not answer within 3 seconds, or refuses, the call answers `503`
    `{ "error": "credits_unavailable", "message": "..." }` with `Retry-After: 30`; a failure is never cached.
  - Email is listed first with `metered: false` and `remaining: null`: it is not paid per message, it counts
    against the plan's daily email limit. Every other kind is a credit service the ledger reports (`sms`,
    `whatsapp_marketing`, `whatsapp_utility`, `whatsapp_authentication`, `whatsapp_service`, `ai_credits`, and
    any service added there later). `remaining` is bought units plus the plan allowance, `null` when
    `unlimited`. `gating_exempt` is true when the tenant is exempt from credit gating on every SMS and
    WhatsApp kind (platform, demo or `subscription_exempt` tenants).
  - Response `200`:

```json
{
  "tenant_id": "83b580e7-44e1-471a-9854-7c163022ac4d",
  "gating_exempt": false,
  "kinds": [
    { "kind": "email", "channel": "email", "label": "Email", "metered": false, "remaining": null,
      "unlimited": false, "exempt": false, "covered": true, "available": true,
      "bundle_balance": 0, "quota_balance": 0, "owed_units": 0 },
    { "kind": "sms", "channel": "sms", "label": "SMS", "metered": true, "remaining": 150,
      "unlimited": false, "exempt": false, "covered": true, "available": true,
      "bundle_balance": 120, "quota_balance": 30, "owed_units": 0 },
    { "kind": "whatsapp_utility", "channel": "whatsapp", "label": "Order, payment and account updates",
      "metered": true, "remaining": 837, "unlimited": false, "exempt": false, "covered": true,
      "available": true, "bundle_balance": 837, "quota_balance": 0, "owed_units": 0 }
  ],
  "as_of": "2026-12-19T09:30:00Z",
  "cached": false
}
```

  - `reason` appears on a kind that cannot be spent (`no_subscription`, `service_not_activated`, ...), as
    subscriptions-api reports it.

- `GET /api/v1/templates`
  - List available templates (id, channel, locale)

- `GET /api/v1/templates/{id}?channel=email|sms|push|whatsapp`
  - Fetch raw template content for preview or client-side rendering

- `GET /api/v1/announcements/active?service=pos` (public)
  - The platform's "what's new" banners that app shows now: active, started, not ended, aimed at
    the service or at every app; highest priority first, then newest. Cached 30s per pod,
    `Cache-Control: public, max-age=60`, any origin allowed (no credentials).
  - Response: `{ "announcements": [{ id, title, summary, highlights[], cta_label, cta_url,
    audience: all|admins, tone: feature|info|warning, priority, dismissible, starts_at, ends_at,
    updated_at, variants? }] }`
  - Rendered by shared-ui-lib's `AnnouncementBanner` (`@bengo-hub/shared-ui-lib/announcements`):
    admin-only ones show to admins, `{orgSlug}` in `cta_url` is substituted, and dismissals are kept
    per viewer on the device. Mounted on the pos-ui and treasury-ui dashboards (2026-10-03).
  - `variants` (from `metadata.variants`, keyed by a flag such as `payhero_active`) holds text for
    viewers in another state: `{ title?, summary, highlights[], cta_label?, cta_url? }`. The app
    passes `flags` to the banner (treasury-ui and pos-ui report `payhero_active` from the tenant's
    PayHero status); a true flag swaps in that variant, false keeps the base text, and a flag still
    loading holds the announcement back. Dismissals are per variant (shared-ui-lib v0.1.101).

- `GET|POST /api/v1/platform/announcements`, `PUT|DELETE /api/v1/platform/announcements/{id}`
  (platform super admin; notifications-ui Platform > Announcements)
  - Create or edit: title, summary, highlights, `cta_label` + `cta_url` (https, `mailto:` or an
    app path), `services` (empty = every app), audience, tone, priority, dismissible, is_active,
    starts_at, optional ends_at, and optional `metadata.variants` (validated like the base text;
    an edit without `metadata` keeps the stored variants).
  - Ended announcements are hard deleted on start and hourly (once fleet-wide via the shared
    `RunOnce`); one with no end runs until switched off or deleted.

- `GET /api/v1/whatsapp/conversations?search=&page=&limit=` (inbox read permission)
  - The tenant's conversations, most recently active first. `search` matches the customer's name,
    phone number (digits, so "+254 712" works) or last message preview, case-insensitive.
  - Each row: `id`, `customer_wa_id`, `customer_name`, `last_message_at`, `last_message_preview`,
    `unread_count`, `window_open`, `window_expires_at` (the 24 hour customer service window).

- `GET /api/v1/whatsapp/conversations/{conversationId}` (inbox read permission, December 2026)
  - One conversation, same shape as a list row. 404 for another tenant's conversation.

- `GET /api/v1/whatsapp/conversations/{conversationId}/messages?before=&limit=` (inbox read permission)
  - With `before` the thread pages backwards by cursor: `before=` (empty) is the newest page,
    `before=<message id>` the page older than that message. Answer:
    `{ "data": [...oldest first], "has_more": true, "next_before": "<oldest id on the page>" }`.
    The order is (created_at, id), so messages stored in the same instant never repeat or vanish.
    A cursor that is not a message of the conversation answers 400. `limit` is at most 100.
  - Without `before`, the older offset page (`page`, `limit`, `total`), oldest first.
  - Each message: `id`, `direction` (inbound, outbound), `message_type` (Meta's type: text, image,
    document and so on), `body`, `status` (received for inbound; sent, delivered, read or failed for
    replies, from Meta's status webhooks, never moving backwards when they arrive out of order),
    `created_at`, `sent_by_user_id`.
  - The inbox WebSocket (`/stream`) also pushes on a status change and on mark read, so the UI does
    not poll.

- `GET /api/v1/whatsapp/conversations/ticketing` (inbox read permission)
  - Whether the WhatsApp inbox offers Convert to ticket for this tenant: `{ "available": true }` when
    a ticketing-api URL is configured and the tenant's plan includes the `ticketing` service. The plan
    is read from subscriptions-api through the shared entitlement client (cached for a minute, and
    open when subscriptions-api cannot answer, as on every other service). The platform tenant and
    other exempt tenants always have it.

- `POST /api/v1/whatsapp/conversations/{conversationId}/ticket` (inbox reply permission,
  added 17 November 2026, ticketing Sprint 11)
  - Opens a support ticket in ticketing-api for one customer message, or answers with the ticket it
    already has. Body (optional): `{ "message_id": "<inbox message uuid>" }`. Without a body the
    conversation's latest customer message is used.
  - notifications-api calls ticketing-api's `POST /api/v1/internal/tickets` with `X-API-Key`
    (`INTERNAL_SERVICE_KEY`) and `X-Tenant-ID`: subject from the first line of the message (at most
    120 characters), the message as the description, channel `whatsapp`, the conversation's customer
    name and phone as requester, the tenant number (`phone_number_id`) and the time the message came
    in (`received_at`), `source: "notifications.whatsapp"` and
    `source_ref: { "type": "wa_message", "id": "<WhatsApp message id>" }`.
  - Idempotency: the key is the WhatsApp message id, the same source and ref ticketing-api's own
    WhatsApp ingest gives a ticket opened from that message. Converting twice, converting a message
    the ingest already opened a ticket for, or one the ingest threaded onto an open ticket, all answer
    with that ticket. Nothing about the ticket is stored in notifications-api.
  - Response: `201` for a new ticket, `200` for an existing one:
    `{ "ticket_id", "ticket_number", "status", "created", "url" }`, where `url` is
    `<TICKETING_CONSOLE_URL>/<tenant slug>/tickets/<ticket id>` (omitted when the tenant slug is not
    known here).
  - Errors: `403 ticketing_unavailable` when the tenant's plan has no ticketing, `404` for a message
    outside the conversation, `422` for a staff reply, a conversation with no customer message or a
    message stored without its WhatsApp id, `503` when ticketing-api is not configured, `502` when
    ticketing-api fails.
  - Config: `TICKETING_SERVICE_URL` (default `http://ticketing-api.ticketing.svc.cluster.local:4009`)
    and `TICKETING_CONSOLE_URL` (default `https://ticketing.codevertexafrica.com`).

All responses include `X-Request-ID` header for traceability. Error responses follow RFC 7807.

## Webhooks

Public provider callbacks under `/api/v1/webhooks`:

- `POST /africastalking/dlr`: SMS delivery reports
- `POST /africastalking/inbound`: inbound SMS
- `GET /whatsapp/meta`: Meta webhook verification
- `POST /whatsapp/meta`: WhatsApp message status and inbound messages

### Mail delivery feedback (Stalwart)

The worker marks an email `sent` when the mail server accepts it, which says nothing about the recipient's
server. Stalwart therefore posts a webhook when a delivery fails for good.

- `POST /api/v1/webhooks/stalwart/delivery` is public and authenticated only by the `X-Signature` header, an
  HMAC-SHA256 of the raw body with the shared key, base64 encoded. The current key and the previous one are
  accepted, so a rotation does not drop notices in flight. With no key configured the endpoint answers 503.
- Only `delivery.failed` events are subscribed. A permanent failure (SMTP 5xx or enhanced status 5.x.x) marks
  the delivery log row `bounced`. The row is found by the Message-ID the worker sets (the request id is the
  local part, `<request-id@sending-domain>`); a notice without it marks the newest `sent` email to that
  recipient within 7 days. A failure that says the mailbox or domain does not exist (5.1.x, "user unknown")
  also suppresses the address for 30 days in the Redis list the worker's email guard reads.
- `GET /api/v1/platform/mail-delivery-key` returns `{configured, source, key_fingerprint, updated_at,
  last_event_at, webhook_url}` and never the key. `PUT /api/v1/platform/mail-delivery-key` with
  `{"generate": true}` rotates the key: it is stored (the old one becomes the previous key), pushed to Stalwart
  through email-provisioner (`PUT /internal/delivery-webhook`, which creates or updates the Stalwart webhook,
  only for urls under `DELIVERY_WEBHOOK_URL_PREFIX`) and rolled back if Stalwart does not accept it.
  Platform admins do this from Settings, Security in notifications-ui.
- The key is stored through the same platform key store as the credential encryption key
  (`internal/platformkey`), so both follow one pattern: platform-level service config row, generate, fingerprint,
  no key material in any response.
- Configuration (defaults are the in-cluster addresses): `EMAIL_PROVISIONER_URL`, `MAIL_DELIVERY_WEBHOOK_URL`.

## Events

- **Inbound subjects**: `notifications.events` containing messages from other services (`invoice.due`, `payment.success`)
- **Outbound subjects**: `notifications.delivery.status` (final outcome of a correlated message: sent, failed, skipped or bounced, see event-catalog.md)
- CloudEvents envelope example:

```jsonc
{
  "id": "uuid",
  "source": "treasury/invoice",
  "specversion": "1.0",
  "type": "notifications.message.enqueue",
  "datacontenttype": "application/json",
  "time": "2025-01-02T12:00:00Z",
  "data": {
    "tenantId": "org_123",
    "channel": "email",
    "template": "invoice_due",
    "payload": { "invoiceNumber": "INV-123" }
  }
}
```

## Versioning

- APIs follow `/v1` prefix; breaking changes require new version.
- Event schema evolution uses additive changes; breaking fields require new event type.

## Authentication

- REST endpoints protected with JWT service accounts (Auth Service JWKS). Optional API key fallback.
- Webhooks validated via provider signatures; responses use 2xx for success, 5xx to trigger retries.
