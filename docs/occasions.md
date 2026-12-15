# Occasion greetings

Holiday and occasion greetings are broadcasts the planner drafts from the occasion catalogue
(`internal/modules/occasions/catalog.json`). This page records how they are switched on, worded and
sent.

## Who gets what by default (14 December 2026)

- Catalogue rows carry `tenant_default_on`. When it is true, every active tenant that has not saved
  its own choice for that occasion gets it switched on with auto send. The setting is inherited from
  the catalogue row and never copied into a tenant row, so a later platform change reaches every tenant.
- On by default: New Year, Idd-ul-Fitr, Easter, Labour Day, Idd-ul-Azha, Madaraka, Mashujaa, Jamhuri,
  Christmas, Valentine's, Mother's Day and Father's Day. Mazingira Day and Customer Service Week stay
  off until a tenant switches them on.
- A tenant that saves an occasion (on or off) keeps its own choice. A platform admin can switch the
  default off with an explicit `tenant_default_on: false`; an update that leaves the key out keeps it.
- The catalogue's `enabled` flag is the platform's own greeting to its tenants and is separate.
- Existing catalogue rows get the flag once at startup (`backfillTenantDefaults`), only when the key
  has never been set.
- Sends still pass the per channel credit gate (`credits/send_gate.go`) and plan limits, and
  marketing sends keep the daytime window. A tenant without WhatsApp credits still sends by email.

## Who a greeting reaches (15 December 2026)

- A tenant's greeting goes to its CRM contacts of type `customer` by default. Prospects and ad leads
  are left out unless the tenant adds them.
- The occasion settings take `contact_types` (`customer`, `prospect`, `recruit`, `downline`) and
  `segment_id`. A segment chosen without types is used as it is. Both are picked under Wording on the
  occasions page, and saving without them goes back to the default.
- Birthdays follow the same choice, narrowed to the people born that day. The hourly "is anyone born
  today" check asks for the same audience, so no empty broadcast is drafted.
- A greeting set to `tenant_users` reaches the tenant's staff and ignores the CRM choices.

## Dates that follow the moon (15 December 2026)

Idd-ul-Fitr and Idd-ul-Azha are official only once the Kenya Gazette declares them. Until then the
occasions page shows a likely date as "Expected", from `expected_dates` in `catalog.json` (2027:
10 March and 17 May). The planner never reads it, so nothing is drafted or sent on an expected date.
Enter the official date in the ERP public holidays, or on the platform occasion, and greetings go out
on that date. Add the next year's expected dates to the catalogue once a year.

## Wording

- `profiles.json` holds wording per business type (`gift_registry`, `hospitality`, `retail`). A tenant's
  own words win, then its business type's, then the catalogue's.
- The hospitality wording no longer assumes past visits ("spending your evenings with us" is gone).
  Greetings are warmer, three to four sentences, with light Swahili touches (Heri ya Krismasi, Pasaka
  njema, karibu) and an honest soft invitation back. No discounts, deadlines or claims are invented.
- Birthdays have their own wording per business type since 15 December 2026, in email and SMS.
- Every SMS fits one 160 character segment including the "Reply STOP to opt out" line the engine adds.
- WhatsApp sends an approved template, not this text. `occasion_christmas_v3`, `occasion_new_year_v3`
  and `occasion_birthday_v1` were added on 14 December 2026. Until Meta approves a v3, its sends fall
  back to the approved v2 (`providers/whatsapp/superseded.go`), so nothing is blocked while it is in
  review. Each template ends with plain text and carries a "Stop promotions" button.

## Customer birthdays (14 December 2026)

The `birthday` catalogue occasion has rule type `daily`. It is on with auto-send for every tenant
by inheritance and goes out by email and WhatsApp (`occasion_birthday_v1`).

- The hourly planner checks MarketFlow for at least one customer born today (birth month and day,
  `GET /internal/contacts/reach?birth_month=&birth_day=`). It drafts that tenant's birthday
  broadcast only when there is one. A failed check drafts nothing, and the next hour asks again.
- There is one broadcast per tenant per day. Its `occasion_year` holds a day key such as
  20261214, so the usual one-per-occasion-per-year guard becomes one per day. Each contact has one
  birthday a year, so nobody is greeted twice.
- The audience is the tenant's customers narrowed to that month and day. MarketFlow must answer
  `birthday_filter: true`. Without it the broadcast stops rather than greet every contact.
- These are marketing messages, so the usual consent, opt-out, credit and plan checks apply. A
  tenant can switch birthdays off or change the wording on its occasions page. "Prepare now" does
  not apply to birthdays.

## Platform broadcasts: who is left out

Platform broadcasts never reach the platform tenant, the tenants in `BROADCAST_EXCLUDED_TENANTS`, or
the tenants listed in the platform setting `broadcasts.excluded_tenants` (comma separated slugs or
names, edited on the platform settings page). The setting is seeded with `codevertex-it-solutions`.
