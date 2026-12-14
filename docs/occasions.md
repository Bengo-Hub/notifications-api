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

## Wording

- `profiles.json` holds wording per business type (`gift_registry`, `hospitality`, `retail`). A tenant's
  own words win, then its business type's, then the catalogue's.
- The hospitality wording no longer assumes past visits ("spending your evenings with us" is gone).
  Greetings are warmer, three to four sentences, with light Swahili touches (Heri ya Krismasi, Pasaka
  njema, karibu) and an honest soft invitation back. No discounts, deadlines or claims are invented.
- Every SMS fits one 160 character segment including the "Reply STOP to opt out" line the engine adds.
- WhatsApp sends an approved template, not this text. `occasion_christmas_v3`, `occasion_new_year_v3`
  and `occasion_birthday_v1` were added on 14 December 2026. Until Meta approves a v3, its sends fall
  back to the approved v2 (`providers/whatsapp/superseded.go`), so nothing is blocked while it is in
  review. Each template ends with plain text and carries a "Stop promotions" button.

## Platform broadcasts: who is left out

Platform broadcasts never reach the platform tenant, the tenants in `BROADCAST_EXCLUDED_TENANTS`, or
the tenants listed in the platform setting `broadcasts.excluded_tenants` (comma separated slugs or
names, edited on the platform settings page). The setting is seeded with `codevertex-it-solutions`.
