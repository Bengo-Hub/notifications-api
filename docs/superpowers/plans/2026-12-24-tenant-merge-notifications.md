# Tenant merge, step 3: notifications-api outlet sender, outlet brand and merge handler

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** an outlet can send as its own business (its own sender settings and brand), and when auth merges a business (S) into another (T), S's notification records move to T under the outlet S became.

**Architecture:** auth owns the outlet brand and serves its effective public part; the shared cache library reads it the way it reads the tenant brand, so notifications, marketflow and the-nook use one reader. `provider_settings` gains an optional outlet. A message names its outlet; the sender lookup and the email layout then use the outlet. A JetStream consumer runs the `notifications` merge step and answers on `notifications.tenant.merge.completed|failed`.

**Tech Stack:** Go, ent with atlas versioned migrations, NATS JetStream (shared-events), github.com/Bengo-Hub/cache.

**Spec:** auth-api `docs/superpowers/specs/2026-12-19-tenant-merge-design.md` (Goal 8, the notifications row), the event contract in auth-api `docs/integrations.md` ("Merge events").

## Global Constraints

- Only the step named `notifications` in the request's `steps` is ours; history rows move only when that step has `history: true`.
- Answer: aggregate type `notifications.tenant.merge`, aggregate id = merge id, tenant id = T, payload `{merge_id, service: "notifications", rows}` or `{..., reason}`.
- An `own` outlet never sends through its parent tenant's own settings. A merge never makes The Nook send as Urban Loft.
- No hard-coded configuration; outlet brand cache TTL comes from config.
- No AI-style punctuation in comments or docs.

## What production holds (read-only, 24 Dec 2026)

The Nook has no `provider_settings` rows in notifications (its WhatsApp number is MarketFlow's), so it sends email and SMS through the platform tiers today. Urban Loft has its own SMTP (7 keys), one Africa's Talking key and WhatsApp (6 keys). The Nook's other rows: 2 broadcasts, 3 broadcast recipients, 5 delivery logs, 1 user.

## The sender rule for an `own` outlet

The spec says an `own` outlet "stops at the outlet" for WhatsApp and email. Read literally, The Nook would lose email after the merge, because it has no sender of its own and uses the platform's. So the rule is: an `own` outlet skips its parent tenant's tier, and keeps the platform tiers where the channel has them. Email and SMS then go out as they do today (platform sender, The Nook's name and brand), WhatsApp stays outlet-only ("not configured" until The Nook's number is set on the outlet), and nothing ever uses Urban Loft's SMTP, sender id or number. An `inherit` outlet (a branch) uses outlet, then tenant, then platform.

## Review Focus

- A message with an outlet whose brand cannot be read (auth down): it must still send with the tenant brand and the tenant-or-platform sender, never fail outright, and never use the parent's own sender for an outlet known to be `own` from a cached read.
- Two settings rows with the same key, one tenant-wide and one for an outlet: the outlet's wins for that outlet only.
- A redelivered merge request: the same rows answer, nothing moves twice.
- S settings whose key T already has tenant-wide: S's row moves as an outlet row; T's stays.
- A message without an outlet behaves exactly as before.

---

### Task 1: the shared cache reads the outlet brand

**Files:** shared `cache` module `outlet.go`, `outlet_test.go`, README; tag v0.5.12.

auth already serves every outlet's `effective_brand` on its public outlet list (`GET /api/v1/tenants/{slug}/outlets`, `outletToResponse`), so auth needs no new endpoint; the cache reads that list and picks the outlet.

**Interfaces:** `type OutletBranding struct { OutletID, Code, Name, LogoURL, PrimaryColor, SecondaryColor, AccentColor, Website, Email, Phone, Sender string }`, `func GetOutletBranding(ctx context.Context, c *Aside, authBaseURL, slug, outlet string, ttl time.Duration) (OutletBranding, error)` (outlet = id or code, case ignored; ttl 0 = `DefaultOutletTTL` 10 minutes), `func OutletCacheKey(slug, outlet string) string`, `func (b OutletBranding) Own() bool`.

- [x] Tests: `TestFetchOutletBranding` (by id and by code in either case, an unbranded outlet inherits and keeps its own name, an unknown outlet or tenant is an error), `TestOutletCacheKey`.
- [x] Test (build slot), tag v0.5.12. Built 2026-12-24: cache cd6de39, tag v0.5.12.

### Task 2: provider settings per outlet and the sender rule

**Files:** `internal/ent/schema/providersetting.go`, a migration, `internal/providers/config/store.go` and its callers.

**Interfaces:**
- `provider_settings.outlet_id` string, optional, nillable. The unique index becomes two partial ones: `(tenant_id, environment, provider_type, provider_name, key) WHERE outlet_id IS NULL` and `(tenant_id, outlet_id, environment, provider_type, provider_name, key) WHERE outlet_id IS NOT NULL`.
- `type Scope struct { TenantID, OutletID string; OwnSender bool }`; `LoadScopedProviderSettings(ctx, dbCfg, scope Scope, environment, channel, provider string, key []byte, includePlatformTiers bool) (Settings, error)`. Tiers: platform fallback < tenant (skipped when `OwnSender`) < outlet < platform managed. The two existing functions call it with no outlet, so every caller without an outlet is unchanged. The cache key gains the outlet and the flag.

- [x] Tests: outlet row beats tenant row; `OwnSender` skips the tenant row and keeps the platform fallback; WhatsApp (no platform tiers) with `OwnSender` and no outlet row is empty; no outlet is the old result.
- [x] Implement, migration and `atlas migrate hash` over LF copies, test (build slot), commit `feat(outlets): provider settings per outlet and the own-sender rule`.

Built 2026-12-24, with two changes from the interface above:
- `outlet_id` is `NOT NULL DEFAULT ''` (empty = the tenant's own row) with one unique index `(tenant_id, outlet_id, environment, provider_type, provider_name, key)` that keeps the old index's name. Startup runs ent's Create (inspect and diff), which never drops an index; a renamed or partial pair would have left the old unique index in place and refused every outlet row sharing a key with its tenant. Keeping the name makes it a modify, which ent applies. `TestProviderSettingsOutletMigratesInPlace` runs it on a table of the production shape.
- The outlet reaches the provider getters on the send's context (`providers.WithOutlet`), so the nine callers keep their signatures. `ownSettings` takes an outlet's rows as one account (never mixed key by key with the tenant's), and every tenant-level query that reads or deletes rows by tenant (tenant provider handlers, embedded signup, inbox backup, the connected-accounts list) now filters `outlet_id = ''` so a tenant save can never delete an outlet's rows.
- Tests: `store_db_test.go` (six), `outlet_scope_test.go` (an `own` outlet never gets the tenant's server, login, address, Reply-To or WhatsApp number; an `inherit` outlet sends as its tenant).

### Task 3: a message names its outlet

**Files:** the send handlers and the worker's message path (`cmd/worker/main.go` where `ApplyBranding` runs, `internal/http/handlers/render.go`), the provider getters.

**Interfaces:**
- Message requests and event payloads accept an optional `outlet_id` (or `outlet_code`). The worker reads `cache.GetOutletBranding` for it (TTL `OUTLET_BRAND_TTL`, default 10m) and calls `ApplyBranding` twice: tenant, then outlet, so an outlet field set wins and an unset one inherits. The provider lookup gets `Scope{OutletID, OwnSender: brand.Own()}`.
- A failed outlet read logs and sends as before (tenant brand, no outlet scope), unless the outlet's last cached read said `own`.

- [x] Tests: an email for an `own` outlet carries the outlet's name and logo and the platform SMTP, never the tenant's; a message without an outlet is unchanged.
- [x] Implement, test (build slot), commit `feat(outlets): messages carry their outlet's brand and sender`.

Built 2026-12-24 (`cmd/worker/outlet_brand.go`): metadata `outlet_id` or `outlet_code`; the worker keeps each outlet's last good read in process, so an auth outage keeps an `own` outlet on its own sender; an outlet never read sends as its tenant. A platform-scope message ignores the outlet. An `own` outlet's email shows the outlet's name as the From name and, with no Reply-To of its own, replies go to the outlet's contact email. The render endpoint takes an optional `outlet` too, so previews match sends. The cache-to-template mapping lives once in `templates.FromOutlet` and `Branding.Over`.

### Task 4: the merge handler

**Files:** `internal/modules/tenantmerge/` (new), the worker's subscriptions, `docs/integrations.md`.

**Interfaces:** consumer on `auth.tenant.merge.requested` (durable and queue `notifications-tenant-merge`, stream `auth`), the same parse, idempotency and failure rules as subscriptions-api (`ErrCannotMerge` answered at once, other errors retried, last delivery answered failed). In one transaction:
- S's `provider_settings` move to T with `outlet_id` = the request's `hq_outlet_id` (none for The Nook).
- With history: S's broadcasts, broadcast recipients and delivery logs move to T, each stamped `metadata.outlet_id`.
- S's notification users that T has (same auth user id) are dropped from S; the others move.
- Idempotency: a marker row per merge (outbox answer or a `service_configs` key `merge:<merge_id>`) records the rows.

- [x] Tests on the Nook shape (2 broadcasts, 3 recipients, 5 logs, 1 user): all on T after one call, the answer's rows, nothing moved by a redelivery, a request without our step ignored.
- [x] Implement, test (build slot), update docs, push to main, watch CI.

Built 2026-12-24 (`internal/modules/tenantmerge`, wired in `internal/app` next to the tenant purger, so it runs in the API process with its outbox publisher). Beyond the list above: S's opt-outs always move (a guest who said stop stays stopped under T), push devices move with their users, and the WhatsApp inbox moves with history. A row T already holds under the same key is left on S and reported in the answer's `left`. S's `service_configs`, roles, occasions, announcements and digests stay on S. The marker is a `service_configs` row on T, `tenant_merge.<merge_id>`, written in the same transaction as the moves and the outbox answer, under an advisory lock per target.
