# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Added
- The Nook's email and SMS words as `the_nook/*` templates, and a render route (2026-12-20). Eleven email templates (`templates/email/the_nook/`, shared layout, The Nook's colours as brand data) and eleven SMS templates (`templates/sms/the_nook/`) with wording moved from The Nook's site. `POST /api/v1/notifications/messages/render` returns `{subject, html, text, sms, whatsapp}` for a template and data without sending, with the same credential as a send, so a tenant sending from its own mailbox or SMS account still takes its words from here. An email template can define its own subject (`{{ define "subject" }}`), used when the send gives none. Rendering moved to `internal/platform/templates/render.go`, shared by the worker and the route. SMS and WhatsApp bodies now render with text/template, so a name like "O'Brien" no longer reaches a phone as "O&#39;Brien". Data contract in `docs/api-contracts.md`, "The Nook messages".
- Meta's verdicts on WhatsApp templates and sends (2026-11-17). `template_category_update` and `message_template_status_update` webhooks record each template's live category in Redis (`internal/whatsapp/templatecat`) and alert ops by email and Slack (never WhatsApp): a move to Marketing says what it costs, what Meta does to delivery and how to fix it; approvals and cheaper moves are Slack news only. A sweep every 6 hours re-reads every WABA and alerts on moves the webhook missed. Credits bill each WhatsApp send by Meta's live category, the manifest only as fallback. `delivery_logs` keeps Meta's message id and the status webhook records delivered, read or failed with Meta's error code and reason. The Test button waits up to 6 seconds for Meta's verdict and says delivered, or names the error. A number Meta cannot deliver to (131026) is skipped on WhatsApp for that sender for 7 days (`suppressions.expires_at`), using the backup number when there is one. Migration `20261116221317`. The six utility rewrites were approved and their `superseded.go` fallbacks removed.

### Fixed
- WhatsApp templates Meta billed as marketing (2026-11-16). Meta had approved 9 of our UTILITY templates as MARKETING, so they were billed at the marketing rate and held to Meta's per person marketing limit: the provider Test button's template reached a phone once and every later test failed with 131049 on Hadia's and Urban Loft's numbers. The template list now reads Meta's `category` and `previous_category`; `GET /api/v1/platform/whatsapp/templates/categories` lists every template on every WABA with ours beside Meta's, and the tenant template view shows `meta_category` and `recategorized`. Rewrites under `_v2` names for the test message, credit balance, Hadia registry published, change requested and legal notices, POS referral points and the two ISP expiry notices; until Meta approves each one, sends fall back to the approved v1 (`internal/providers/whatsapp/superseded.go`). `broadcast_service_notice_v1` stays and is billed as marketing (`meta_category`). Rules in `docs/whatsapp-template-policy.md` section 3b. Submit the `_v2` templates from Templates, Sync.

### Changed
- `maskani_visitor_pass_v4` replaces v3, which Meta refused as INCORRECT_CATEGORY (2026-11-06): the visitor's message now names who booked the visit and the unit (`host_name` and `unit_code` on maskani `pass.created`) and shows the booking number in two groups. Submit it from Templates, Sync.
- SMS and WhatsApp billing moved to subscriptions-api (2026-10-19). The worker consumes units per send under a key of stream sequence and attempt, refunds when the provider rejects the message, and skips with a plain reason when the sender has no subscription, has not activated the channel, or has reached the unpaid overage limit. The HTTP API answers 402 early through the check call. Exempt tenants and platform scope sends are answered as exempt. The local wallet, WhatsApp plan and subscription services, `/billing/*` endpoints, platform billing and margin endpoints, the top-up and add-on consumers and the SMS and push usage events were removed. `notifications-export-wallets` (dry run by default) moves old SMS balances and active WhatsApp plans to subscriptions-api; the old tables stay until that is verified.

### Added
- Mail delivery feedback (2026-10-20): a signed webhook from the mail server (`POST /api/v1/webhooks/stalwart/delivery`) marks the delivery log row of a permanently failed email `bounced` and suppresses addresses that do not exist, so "sent" no longer hides a bounce. The worker now sets the Message-ID to the request id so a bounce matches its row exactly. The signing key is managed from Settings, Security (`GET` and `PUT /api/v1/platform/mail-delivery-key`) and rotating it also updates the mail server through email-provisioner. The key store, generator and fingerprint are shared with the credential encryption key in `internal/platformkey`; the suppression key format moved to `internal/messaging` so the API and the worker share it. See `docs/api-contracts.md`.
- Four WhatsApp templates reworded after Meta rejected them as INCORRECT_CATEGORY (2026-10-20): `ispbilling_subscription_activated_v1`, `maskani_visitor_pass_v2`, `maskani_portal_invite_v2_btn`, `digitika_portal_account_v2_btn`. They must be submitted from Templates, Sync. The unused hotspot and pppoe welcome drafts were removed.
- Maskani consumer (2026-10-08): durable `notifications-maskani` on stream `maskani` (`maskani.>`). Email and WhatsApp (the active channels) for bill issued, payment received, visitor gate code, visitor arrived, walk-in approval, portal invite, sale agreement active and fully paid, to the payload's own email and phone; urgent incidents and work orders past SLA to the tenant contact email and phone; expiring vendor documents by email only. WhatsApp uses ten new UTILITY templates (`maskani_*_v1[_btn]` in `templatesync/templates.json`); links are URL buttons on `https://maskaniapp.codevertexafrica.com/{{1}}` with the suffix `<slug>/<path>`. Email templates in `templates/email/maskani/` (detail table, callout, brand button). Idempotent per event id and channel. Classified under "Property" in the preferences registry. `maskani_consumer_test.go` checks parameter counts against the manifest, button links and template files. Email links use the tenant `service_urls.maskani` or `NOTIFICATIONS_MASKANI_APP_URL`.
- Phone code sign-in (2026-10-08): `auth.user.otp.requested` carrying `phone` and no `email` sends the `auth_otp` AUTHENTICATION template on WhatsApp from the platform number (code as body and copy-code button parameter), so a tenant's WhatsApp plan never blocks sign-in.
- Phone code sign-in, email first (2026-10-08): when the event also carries `login_email` with `channel: "email"`, the code goes by email (`auth/otp_verification`, platform sender, subject "{brand} sign-in code", idempotency keyed on the code so a resend is never swallowed) and WhatsApp is not used. WhatsApp stays the fallback for members with no real email and for an explicit WhatsApp request.
- Maskani bills (2026-10-08) show the breakdown: each charge, with quantity x rate only for metered or rated charges and per-line VAT only on taxed charges; subtotal and VAT rows only when the bill is taxed; the paybill block only when the fund has one. WhatsApp has three bill templates (`maskani_bill_issued_v1_btn` untaxed, `_vat_v1_btn` taxed, `_nopaybill_v1_btn`) because a template cannot hide a line; the charges go on one line (Meta forbids newlines in a parameter), cut with "and N more" past 600 characters.
- After deploy: sync the `maskani_*` templates (notifications-ui Templates > WhatsApp sync, dry run first). Until Meta approves them, WhatsApp is skipped for those messages and email still goes.
- Service-level RBAC: User, Role, Permission Ent schemas with 4 roles (viewer, manager, admin, superuser) and 20 fine-grained permissions
- Identity module with NATS-driven user sync from auth-service and JIT user provisioning from JWT
- Authenticator middleware (RequireAuth, RequireRoles, RequirePermissions) with superuser/admin bypass
- Per-route permission enforcement on all protected endpoints (platform, analytics, templates, billing, settings, notifications)
- Seed command extended to bootstrap roles, permissions, and role-permission mappings
- Atlas versioned migration `add_identity_rbac` for users, roles, permissions, and junction tables
- API Key Authentication fallback when JWT tokens are not provided (via `SECURITY_ENABLE_API_KEY_AUTH`)
- Swagger UI Bearer prefix auto-add for JWT tokens

### Changed
- Bumped shared-auth-client from v0.4.0 to v0.4.1 (adds Permissions field to JWT Claims)
- Migration generator now uses `search_path=ent_dev` for schema isolation (consistent with treasury-api pattern)
- `fix_migration.go` updated to also clear `ent_dev` schema

### Added (previous)
- Initial Go service scaffolding with Gin API, middleware, health endpoints, and documentation
- HTTPS support for local development using mkcert certificates
- Custom Swagger UI handler with protocol-aware URL detection for HTTPS compatibility

### Changed
- Standardized API base path to `/api/v1` (previously `/v1`)
- Standardized Swagger documentation path to `/v1/docs` (previously `/swagger/*`)
- Updated Swagger specifications to support both HTTP and HTTPS schemes
- Swagger UI now automatically detects and uses the correct protocol (HTTP/HTTPS) based on request
- Fixed Swagger UI to correctly load API definition from `/v1/docs/swagger/doc.json`

## [0.2.0] - 2025-11-14

### Added
- Production-ready enqueue endpoint with Redis-backed idempotency
- NATS JetStream publisher and worker consumer
- Filesystem template loader and ready-to-use templates (email/sms/push)
- Initial provider integrations: SendGrid (email), Twilio (sms)
- SSO integration: JWT enforcement via Auth Service (configurable), API key fallback
- Tenant branding support and base email layout (header/footer, CSS)
- Local testing guide and README updates (links to docs, production URL)
- **Auth-Service SSO Integration:** Integrated `shared/auth-client` v0.1.0 library for production-ready JWT validation using JWKS from auth-service. Replaced custom JWT validator with production-ready JWKS-based validation. All protected `/v1/{tenantId}` routes require valid Bearer tokens. Falls back to API key auth if JWT not configured. Swagger documentation updated with BearerAuth security definition. Uses monorepo `replace` directives with versioned dependency. See `shared/auth-client/DEPLOYMENT.md` and `shared/auth-client/TAGGING.md` for details.

### Changed
- Template listing endpoint now reflects actual templates on disk
- Replaced local `replace` directive with Go workspace (`go.work`) for local development; production deployments use private Go module approach.

### DevOps
- Verified centralized `devops-k8s` integration, ingress host set to `notifications.codevertexafrica.com`