# Notifications Service Delivery Plan

## Vision & Mandate
- Provide a reusable, low-latency communications platform for all Codevertex products (ordering-service, ERP, billing, etc.) handling transactional and marketing messages across email, SMS, and push channels.
- Centralize template management, provider orchestration, compliance logging, and user preference management while exposing simple APIs and event-driven interfaces.
- **Entity Ownership**: This service owns all notification entities: templates, delivery logs, provider settings, tenant branding, user preferences, and campaigns. All other services call notifications-api APIs to send messages but never store notification delivery state. Services emit events (e.g., `invoice_created`, `order.ready`) consumed by notifications-api. See **shared-docs/CROSS-SERVICE-DATA-OWNERSHIP.md** for the canonical ownership matrix.

## Technical Foundations
- **Language & Framework:** Go 1.22, Hexagonal architecture, Gin/Fiber HTTP layer, gRPC gateway for high-throughput integrations.
- **Data Stores:** PostgreSQL (templates, logs, tenant/organisation configs), Redis (rate limiting, short-lived tokens), S3-compatible object storage for rich assets, ClickHouse or BigQuery export for analytics (future).
- **Queue/Eventing:** NATS JetStream or Kafka for inbound events, AWS SQS-compatible adapter for managed deployments.
- **Infrastructure:** Containerized with Docker, Helm charts for k8s, GitHub Actions CI/CD, Terraform modules for cloud provisioning, OpenTelemetry instrumentation, Prometheus metrics.
- **Security:** mTLS between services, JWT-based client auth, secret rotation via Vault, per-tenant API keys, signed webhooks, organisation/branch-aware RBAC.
- **RBAC:** No local roles/permissions store. **Identity and roles are sourced from auth-api** (GET `/api/v1/auth/me`). Frontends (notifications-ui) use TanStack Query with TTL to cache /me; nav and route protection use returned roles/permissions. API authorization: JWT validation via `shared-auth-client`; no per-endpoint role checks in this service.
- **Redis:** Used for rate limiting, idempotency (24h TTL), and short-lived tokens. Health check validates Postgres, Redis, and NATS.
- **Events:** NATS JetStream for queue workers; outbox pattern via `shared-events` for reliable publishing. Subject: `notifications.events`.
- **Auth-Service SSO Integration:** ✅ **COMPLETED** - Integrated `shared/auth-client` v0.1.0 library for production-ready JWT validation using JWKS from auth-service. Replaced custom JWT validator with production-ready JWKS-based validation. All protected `/v1/{tenantId}` routes require valid Bearer tokens. Falls back to API key auth if JWT not configured. Swagger documentation updated with BearerAuth security definition. **Deployment:** Uses monorepo `replace` directives with versioned dependency (`v0.1.0`). Go workspace (`go.work`) handles local development automatically. Each service has independent DevOps workflows and can be deployed separately while sharing the auth library. See `shared/auth-client/DEPLOYMENT.md` and `shared/auth-client/TAGGING.md` for details.

## Runtime Ports
- **Local development:** default HTTP port **4002** to stay distinct from Food Delivery backend (4000) and Treasury service (4001).
- **Cloud deployment:** `NOTIFICATIONS_HTTP_PORT` is set to **4000** via environment variables so all backend workloads expose a unified ingress port.

## Core Feature Pillars
1. **Tenancy & Org Management (Priority 1)**
   - Multi-organisation and multi-branch support with isolated data domains, branding overrides, and onboarding APIs for external apps to create/link tenants.
   - Per-organisation preferences, quota policies, audit trails, and billing metrics.
3. **SMS/WhatsApp Billing (Priority 1)**
   - Owned by **subscriptions-api** (balances and bundles; WhatsApp credits per message category since 2026-11-12, the
     monthly WhatsApp plans retired; SMS credits only, no overage).
   - Follow-ups (2026-11-12): the credit guide (`GET /api/v1/settings/whatsapp/credit-categories`) sorts messages by
     the delivery log's notification id, not the Meta template sent; regenerate Swagger; the rest are listed in
     subscriptions-api `docs/plan.md`. The worker picks the category from
     the message's template (`credits.WhatsAppServiceFor`) and inbox replies spend "Replies to customers" credits.
   - Category audit (2026-11-16): Meta held 9 of our UTILITY templates as MARKETING (billed about five times
     utility; sends after the first to a person fail with 131049). Done: Meta's category is read and audited
     (`GET /platform/whatsapp/templates/categories`), `_v2` utility rewrites with fallback to v1, `meta_category`
     bills the service notice as marketing. Open:
     - [x] Submitted 2026-11-16 to the shared WABA: `notifications_test_message_v2` and `hadia_legal_updated_v2_btn`
       APPROVED as UTILITY; credit balance, registry published, change requested, POS referral v2 and the three
       `projects_task_*` templates PENDING. `projects` added to `selection.json` (it was missing); the platform sync
       takes `tenant_id`. The ISP `_v2` pair is not submitted (nothing sends it).
     - [x] All nine APPROVED as UTILITY (rechecked 2026-11-16 21:54 UTC); every `superseded.go` entry removed.
     - [x] Test result waits up to 6 s for Meta's webhook verdict and names the error (131049, 131026, other).
     - [x] `template_category_update` and `message_template_status_update` webhooks: categories into Redis
       (`internal/whatsapp/templatecat`), ops alert by email and Slack (never WhatsApp), plus a 6-hourly sweep of
       every WABA that alerts on moves the webhook missed.
     - [x] Credits bill each send by Meta's live category (worker cache refreshed every minute), manifest as fallback.
     - [x] `delivery_logs` keeps Meta's message id (`provider_message_id`) and the webhook writes delivered, read
       or failed with `error_code` and `error_detail` (migration `20261116221317`).
     - [x] 131026: the number is suppressed on WhatsApp for that sender for 7 days (`suppressions.expires_at`,
       reason `unreachable`); the worker skips it before charging and uses the backup number when there is one.
     - [x] `template_category_update` and `message_template_status_update` are on in the Meta app (read from Meta on
       28 December 2026). `GET` and `POST /billing/whatsapp/webhook-fields` show them and switch a missing one on.
     - [x] Database tests on the local Postgres (`internal/testdb`: an isolated schema per test, `TEST_POSTGRES_URL`,
       skipped when unreachable): suppression expiry and renewal, delivery-log status order, and the worker's
       unreachable lookup across number forms and senders. The migration was generated with the documented workflow.
     - [x] notifications-ui Monitoring shows Meta's reason on a failed WhatsApp row (`errorCode`, `errorDetail`).
   - This service charges each send through `internal/modules/credits`: consume before sending, refund when the provider
     rejects, early 402 from the HTTP API. Exempt tenants and platform scope sends are never charged.
   - Tenant Admin: balances, plans and bundles are shown in notifications-ui from subscriptions-api.
   - Platform Admin: prices and bundle sizes are set in subscriptions-api, not here.
4. **Template & Content Management (Priority 1)**
   - Versioned templates for email/SMS/push, MJML or Go templating with localization support.
   - Media asset library with CDN links, preview sandbox, approval workflow.
3. **Channel Providers & Routing (Priority 1)**
   - Email: SendGrid primary, SMTP fallback. Platform config at `/api/v1/platform/providers`; credentials encrypted at rest when `NOTIFICATIONS_ENCRYPTION_KEY` is set.
   - SMS: Twilio, Africa’s Talking, configurable custom provider adapters.
   - **Provider test:** `POST /api/v1/platform/providers/{id}/test` with body `{"to": "email or phone"}` sends a test message (SMTP, SendGrid, Africa's Talking).
   - Push: Firebase Cloud Messaging, Apple Push, Web Push.
   - Smart routing with health-based failover, cost-aware routing matrix, provider credential vaulting.
4. **Delivery Orchestration (Priority 2)**
   - Unified message API (REST/gRPC) accepting templated payloads and dynamic data.
   - Bulk campaign support with batching, throttling, personalization tokens, schedule windows.
   - Idempotency handling, per-channel rate limiting, delivery status callbacks.
5. **User Preferences & Compliance (Priority 2)**
   - Subscription center APIs, per-channel opt-in/opt-out, double opt-in for email/SMS.
   - GDPR/Kenya DPA consent recording, audit logs, suppression lists, bounce handling.
6. **Event Ingestion (Priority 3)**
   - Webhooks or event bus consumers for system triggers (order events, payment updates, invoice lifecycle events).
   - Mapping layer (event type → template + channel strategy), dynamic audience segmentation, invoice-specific workflows (send, reminder, receipt).
7. **Observability & Insights (Priority 3)**
   - Real-time dashboards (Grafana) for send volume, success rate, provider latency.
   - Delivery analytics APIs, campaign performance reporting, anomaly detection alerts.
8. **Administration & Self-Service (Priority 4)**
   - Admin UI (optional SPA) for template authoring, provider health checks, key management.
   - Audit trail exports, incident replay tooling, sandbox mode for UAT.

## API & Integration Strategy
- **REST Endpoints:** `/v1/{organisationId}/{branchId}/messages/send`, `/templates`, `/preferences`, `/providers`, `/reports`.
- **gRPC Services:** `NotificationService.Send`, `CampaignService.Schedule`, `PreferenceService`, `TenancyService`.
- **Webhooks:** Delivery receipts, bounce events, provider status updates. Signed with shared secrets.
- **Treasury Integration:** Consume `invoice_created`, `invoice_due`, `payment_link_generated` events to dispatch branded emails/SMS with pay-now links and attachments; publish engagement metrics back to treasury.
- **SDKs:** Provide Go/TypeScript SDKs wrapping authentication, retries, idempotency.
- **Event Contracts:** JSON schema for inbound events (`order_created`, `payment_failed`, `loyalty_awarded`) stored in schema registry.

## Non-Functional Requirements
- P99 send latency < 1s for transactional messages, 99.95% availability target.
- Multi-tenant isolation with organisation and branch scopes, configurable SLAs, rate-limiting per client and channel.
- Disaster recovery with active-active region support, fallback provider strategy.
- Comprehensive testing: unit (Go test), integration (Testcontainers), contract tests, chaos experiments for provider failure.

## Roadmap & Sprints (Priority Order)
1. **Sprint 0 – Foundations (Week 1)**
   - [x] Repository setup
   - [x] CI/CD pipeline with centralized `devops-k8s` workflows
   - [x] Base project structure and observability (health, metrics)
2. **Sprint 1 – Tenancy & Provider Core (Weeks 2-3)**
   - [x] Organisation/branch data model (tenants and outlets are auth-api's; settings and logs carry the outlet)
   - [x] Onboarding: tenants arrive from auth-api events, so there is no onboarding API here
   - [x] Provider credential storage (envconfig)
   - [x] Basic send API (`POST /v1/{tenantId}/notifications/messages`)
   - [x] SendGrid + Twilio provider adapters (initial integration)
   - [x] Filesystem templates with ready-to-use samples (email/sms/push)
   - [x] Template list, edit and test send, with tenant overrides
   - [ ] Template translations
3. **Sprint 2 – Delivery Engine & Idempotency (Weeks 4-5)**
   - [x] NATS JetStream queue workers
   - [x] Idempotency with Redis (24h TTL)
   - [x] Rate limiter (per tenant quota on the API, email guard and broadcast pacing in the worker)
   - [x] Delivery status tracking (`delivery_logs`, Meta and Africa's Talking webhooks)
   - [x] The outcome of a message about a document goes back as `notifications.delivery.status`
   - [ ] Delivery webhooks to outside systems
4. **Sprint 3 – Preferences & Compliance (Weeks 6-7)**
   - [x] Preference APIs: `GET`, `PUT` and `DELETE /notification-preferences` over one catalogue (`internal/modules/preferences`)
   - [x] Suppression lists per sender and channel, as address hashes with reason and source (`internal/modules/suppression`): unsubscribe links, STOP replies, WhatsApp buttons, hard bounces
   - [ ] Double opt-in workflows
   - [x] Consent: MarketFlow owns each contact's consent; an opt-out here is announced so it clears the flag there
5. **Sprint 4 – Multi-Provider & Campaigns (Weeks 8-9)**
   - [x] Africa's Talking behind one SMS interface (`internal/providers/types.go` `SMSProvider`)
   - [x] Email fallback: the outlet's account, the business's, then the platform's (`emailRoutes` in `cmd/worker`), over SMTP or Brevo
   - [x] Broadcast scheduling (`send_at`), pacing per sending account and audience filters (`internal/modules/broadcasts`)
6. **Sprint 5 – Treasury & Invoice Workflows (Weeks 10-11)**
   - [x] Event ingestion for invoice lifecycle
   - [x] Dunning reminders in three tiers (treasury decides when, this service sends)
   - [x] Email attachments (`messaging.Message.Attachments`, from the REST API and `erp.email.requested`)
   - [x] Tenant and outlet branding (read from auth-api)
7. **Sprint 6 – Event Ingestion & Integrations (Weeks 12-13)**
   - [ ] Consumers for broader ecosystem and contract tests
   - [ ] Go/TS SDK updates
8. **Sprint 7 – Observability & Admin (Weeks 14-15)**
   - [x] A failing channel alerts the platform team (`channelhealth`)
   - [ ] Grafana dashboard
   - [x] Platform admin endpoints: list/configure/update/test/deactivate providers at `/api/v1/platform/providers`; test connection per provider via `POST .../providers/{id}/test`
   - [x] Provider secrets encrypted at rest (AES-256-GCM) when `NOTIFICATIONS_ENCRYPTION_KEY` is set; decrypted in provider config loader when building adapters
   - [x] Sandbox mode (`internal/sandbox`)
9. **Sprint 8 – Hardening & Launch (Weeks 16-17)**
   - [ ] Performance tuning, failover drills, security review
   - [ ] Documentation and production readiness review
10. **Sprint 9 – Credit-Based Billing (New)** ✅ Completed 2026-05-22
    - [x] Schema for `TenantCredit` and `CreditTransactions` (Ent + Atlas migration)
    - [x] Treasury integration (create payment intents for credits; `payment.succeeded` consumer credits balance)
    - [x] Pre-send guard: HTTP 402 returned when SMS balance ≤ 0
    - [x] Credit dashboard in notifications-ui (real balance + transaction history via API hooks)
11. **Sprint 10 – WhatsApp Subscription Model + Platform Markup** ✅ Completed 2026-05-22
    - [x] `WhatsAppPlan` + `TenantWhatsAppSubscription` Ent schemas + Atlas migration
    - [x] `PlatformBilling` schema extended: `provider_cost_per_sms`, `provider_cost_per_whatsapp`, `min_markup_percentage`
    - [x] `CreditTransaction` tracks `provider_cost` + `platform_fee` for profit analytics
    - [x] `DeductCredits` now tracks platform profit; markup validation in `UpdatePlatformBilling` handler
    - [x] WhatsApp subscription service: plans, subscribe, activate, cancel, quota check
    - [x] Default plan seeds on startup (historical; WhatsApp plans retired 2026-11-12, credits per category replace them)
    - [x] Treasury consumer handles `reference_type=whatsapp_subscription` → activates subscription
    - [x] Enqueue handler: WhatsApp uses subscription + quota check (HTTP 402); SMS uses credit balance
    - [x] New routes: `GET /api/v1/billing/whatsapp/plans` (public), subscription CRUD (auth required)
    - [x] notifications-ui: WhatsApp subscription page with plan comparison cards + TreasuryPaymentModal

12. **Sprint 11 – Billing moved to subscriptions-api** ✅ 2026-10-19
    - [x] Worker and HTTP API charge SMS and WhatsApp through subscriptions-api (consume, refund, check)
    - [x] Local wallet, WhatsApp plan and subscription services, billing endpoints, top-up and add-on consumers removed
    - [x] `notifications-export-wallets` moves old SMS balances and active WhatsApp plans (dry run by default)
    - [x] notifications-ui billing screens read subscriptions-api; platform margin, SMS rate and WhatsApp subscription pages removed
    - [x] `tenant_credits`, `credit_transactions`, `platform_billings`, `whats_app_plans` and
          `tenant_whats_app_subscriptions` dropped (migration `20261019130000`; checked gone in production 2026-12-27)

13. **Sprint 12 – Outlets, the shared number and push** ✅ 2026-12-27
    - [x] An outlet can have its own WhatsApp number, email account and SMS account; email and SMS fall back outlet,
          business, platform (`internal/providers/outlet_scope.go`)
    - [x] Shared WhatsApp number for Forever businesses (`internal/modules/wapool`)
    - [x] Saving provider settings is all or nothing; a test SMS spends a credit
    - [x] Refund notices can go to a person's devices; one device lookup (`internal/modules/devices`)

14. **Sprint 13: Forever businesses speak as themselves** (2026-12-28)
    - [x] The shared number asks who the person wants and looks the answer up by business name, Accounts name and the
          names of the owner and admins (marketflow-api `internal/modules/whatsapppool`)
    - [x] Greetings, broadcasts and staff replies are signed with the owner's name (`internal/modules/tenant/signer.go`);
          own wording for all occasions and nine WhatsApp templates (`occasion_fbo_*_v2`, `broadcast_fbo_update_v2`)
    - [x] They are introduced as "your authorised Forever Living Products distributor and wellness coach"
          (`occasions.FBOTitle`); v1 of the nine templates goes out until Meta approves v2
    - [x] Greetings already scheduled take the new wording, unless somebody edited them
    - [x] Somebody in a chat on the shared number can ask for another business by name and is moved to it
    - [x] MarketFlow's assistant answers on the shared number, paid from the business's WhatsApp credits
    - [x] A business without WhatsApp credits is told by email and WhatsApp who wrote and where to buy them
    - [x] A business on the shared number no longer reads "WhatsApp is not on yet" or "Not configured"
    - [x] Somebody who wants any distributor goes to the ones with WhatsApp credits, in turn
          (`internal/modules/wapool/turns.go`)
    - [x] A business that links its own number uses it instead of the shared one, and people who
          still write to the shared number are sent to it
    - [x] Businesses missing here, or without a type, are filled in from auth-api every six hours
    - [x] `tenant_inbound` says whose number a message came to (`own_number`), so MarketFlow makes a lead
          only of somebody who shows interest on a business's own number

## Open items (checked against the code and production, 28 December 2026)

SMS stays off for now (owner, 28 December 2026): the platform's Africa's Talking account has no approved sender name, so
it answers `InvalidSenderId` to every send. To start, register one in its dashboard (SMS, Sender IDs) and save it in
Platform, Providers.

Needs the owner:
- Test the shared WhatsApp number again from a phone it does not know (type a distributor's name), and a send with an
  outlet picked. A Forever business needs WhatsApp credits of its own before anything it sends goes out.

Not built, and nobody has asked for them since this plan was written: template translations and version history, double
opt-in, delivery webhooks to outside systems, Go and TypeScript client packages, a Grafana dashboard, failover drills.

## Backlog Ideas
- AI-assisted template writing & subject line scoring, in-app messaging channel, voice/IVR support, sentiment analysis on responses, predictive send-time optimization.

---
**Next Steps:** Align with consuming teams on event schemas (especially treasury invoicing events), finalize provider credentials, and schedule integration testing windows with dependent applications across organisations and branches.

