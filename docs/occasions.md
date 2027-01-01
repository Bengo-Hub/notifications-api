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
  marketing sends keep the daytime window (08:00 to 20:00 the sender's time). A tenant without WhatsApp
  credits still sends by email.

## Another send time (31 December 2026)

- `POST /broadcasts/{id}/reschedule` (permission: approve) with `{"send_at": "2027-01-01T00:00:00+03:00",
  "any_hour": true}` moves a message that is scheduled and has not started. The planner does not draft it
  again.
- `any_hour` lets a greeting go out at night. It holds for two hours from the send time, and what is left
  waits for 08:00. Offers and other marketing stay in the daytime window and a night time is refused.
- An occasion whose `send_time` lies outside the daytime gets the same treatment when the planner drafts
  it. Until this date such a greeting waited for 08:00 without a word.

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

- `profiles.json` holds wording per business type (`gift_registry`, `hospitality`, `retail`, `fbo`,
  `library`, `axle_load_enforcement`). A tenant's own words win, then its business type's, then the
  catalogue's.
- `platform` in the same file is the platform's own greeting to the businesses it serves. Tenants never
  inherit it, also when a platform admin saved the occasion with it shown.
- Saving an occasion stores the wording the sender was shown. Such a copy is not the sender's own words:
  a saved list equal to one we supply, or ever supplied, follows the current wording. `retired.json`
  keeps the earlier lists. When you reword an occasion, move the list it had into that file. Until
  31 December 2026 a saved copy froze the text, so three tenants never got newer greetings. The same
  rule brings new wording to the catalogue rows, which are seeded once.
- At start the worker refreshes every planned greeting that is not sent yet, the platform's included. A
  broadcast somebody made by hand is never touched.
- The hospitality wording no longer assumes past visits ("spending your evenings with us" is gone).
  Greetings are warmer, three to four sentences, with light Swahili touches (Heri ya Krismasi, Pasaka
  njema, karibu) and an honest soft invitation back. No discounts, deadlines or claims are invented.
- Birthdays have their own wording per business type since 15 December 2026, in email and SMS.
- Every SMS fits one 160 character segment including the "Reply STOP to opt out" line the engine adds.
- WhatsApp sends an approved template, not this text. `occasion_christmas_v3`, `occasion_new_year_v3`
  and `occasion_birthday_v1` were added on 14 December 2026. Until Meta approves a v3, its sends fall
  back to the approved v2 (`providers/whatsapp/superseded.go`), so nothing is blocked while it is in
  review. Each template ends with plain text and carries a "Stop promotions" button.
- New Year has a template per trade since 31 December 2026 (`occasion_hospitality_new_year_v2`,
  `occasion_retail_new_year_v1`, `occasion_gift_registry_new_year_v2`) and one from the platform to
  businesses (`occasion_business_new_year_v2`). They fall back to `occasion_new_year_v3` until approved,
  the gift registry one to its v1. Its v2 says "Thank you for letting us be part of those moments" in
  place of "It is a privilege to help carry that love" (owner, 1 January 2027).

### Words that fit everyone (owner, 1 January 2027)

The platform's New Year greeting said "You opened early, closed late", which is wrong for somebody who
works from home, sells online or has no fixed hours. Every supplied greeting now follows these rules, and
`TestGreetingsFitEveryone` (broadcasts) fails on one that does not:

- No premises, hours or visits: no doors, shop, seat, kitchen, "pass by", "see you". Say what is true for
  a delivery kitchen and a restaurant alike: "we would love to look after you".
- Nothing about the reader's business or team, except in the platform's own greetings. The general wording
  used to serve both, so a retail tenant's shoppers could read "the hard work that keeps businesses going,
  yours included". The platform now has its own list for each of those days.
- Not everybody is a mother or a father. Those days celebrate mothers and fathers, wish a happy day to
  the reader "if you are one of them", and remember readers who have lost theirs. One wording serves
  every business type; only the Forever distributors keep their own voice.
- WhatsApp: `occasion_new_year_v4`, `occasion_christmas_v4`, `occasion_national_day_v3`,
  `occasion_hospitality_new_year_v2` and `occasion_business_new_year_v2` carry the new words, with the
  same values as before. Each falls back to an approved older one until Meta approves it on every account.
  They reach Meta only when the template sync is run. Meta approved these five on the platform's account
  within a few hours of 1 January 2027.

### Who "Dear ..." names, and which year (1 January 2027)

- `{first_name}` is a real name or "esteemed client" (`internal/personname`). Stand-ins such as "Registry",
  "Customer", "Walk-in" and business words in a name field are not greeted as names. A business with no
  person on file is greeted as "Urban Loft team". Receipts, order updates and Hadia messages follow the
  same rule (`clientName` in `cmd/worker`). Product notes typed into a name field ("Bottle Flask") cannot be
  told from a name here: correct those in MarketFlow.
- `{year}` is the occasion's own year. A broadcast made by hand has none, so it takes the year on the
  sender's calendar when it goes out, never the server's: the server runs on UTC, which is still
  31 December at midnight in Nairobi. Hadia's greeting of 1 January 2027 was made by hand and told ten
  people "Whatever 2026 holds". A New Year greeting made by hand for a day in December means the year
  ahead (`yearFor` in `engine.go`).

## Why a customer is left out (1 January 2027)

Customers get holiday and birthday greetings until they turn messages off. News and offers go only to
people who agreed: Kenya's Data Protection (General) Regulations, 2021 (Legal Notice 263), make using
personal data for marketing without consent an offence (regulation 15(4)), and count a message about a
sale as marketing (regulation 14(2)(c)). Source:
[the regulation at the ODPC](https://www.odpc.go.ke/wp-content/uploads/2024/03/THE-DATA-PROTECTION-GENERAL-REGULATIONS-2021-1.pdf),
read on 1 January 2027.

A broadcast is a greeting when its kind is `greeting` and none of its texts sells anything
(`isGreeting` in `greeting.go`: a discount, a price, "order now"). A tenant that adds an offer to its
greeting reaches only the people who agreed to offers.

MarketFlow owns who may get what (setting `contacts.marketing_default_on`). It answers per channel in
`greetings`, and for offers in `subscribed_email` and `subscribed_sms` with the reason in `consent_basis`:

| `consent_basis` | Greeting | News and offers | Reason shown |
|---|---|---|---|
| `agreed` | yes | yes | |
| `unrecorded` (switched on, no record of how) | yes | only when the sender attests they agreed | no recorded marketing consent |
| `default` (never asked) | yes | no | has not agreed to offers |
| `not_agreed` (never asked, greetings by default switched off, or not a customer) | no | no | has not agreed to offers |
| `turned_off` | no | no | opted out of marketing |

A customer who said no to WhatsApp alone (`whatsapp_refused` from MarketFlow) gets no marketing there,
with the reason "said no to WhatsApp", and gets the SMS instead when the broadcast has one. A missing
field means not refused.

Our own list of people who sent STOP or used an unsubscribe link is checked on top, at the send.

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

## Customer Year in Review links (25 December 2026)

MarketFlow sends a tenant's customers their own Year in Review (what they bought from the
business that year, composed from POS and online orders) as a link in an SMS or email.

- The audience is the tenant's customers with `recap_year` (for example 2026), optionally a
  segment. The reach page goes to MarketFlow as `GET /internal/contacts/reach?recap_year=`.
  MarketFlow keeps only the contacts who have a recap for that year and gives each one `link`, a
  signed page of their own. It must answer `recap_filter: true`. Without it the broadcast stops
  rather than message every contact.
- The message uses the `{link}` token. When any channel's text has `{link}`, a recipient without a
  link is skipped. The engine logs one count per page, not a line per person.
- WhatsApp carries no link in its text. It sends `broadcast_year_recap_v1` (first name and the
  business), whose "See your year" URL button takes the link. The content is
  `{"template": "broadcast_year_recap_v1", "params": ["first_name", "sender_name"], "buttons": ["link_path"]}`.
  `link_path` is the link without `https://marketflow.codevertexafrica.com/`, and a button taking
  it counts as using the link, so people without one are skipped here too. The template was added
  on 25 December 2026. It has no fallback, so MarketFlow offers WhatsApp only once Meta has
  approved it on the sending business's WhatsApp account.
- The reach page may take longer here (MarketFlow composes each contact's year), so this audience
  gets a 60 second timeout instead of 20.
- It is marketing, so the usual consent, opt-out, STOP line, credit, pacing and approval checks
  apply unchanged.

## Platform broadcasts: who is left out

Platform broadcasts never reach the platform tenant, the tenants in `BROADCAST_EXCLUDED_TENANTS`, or
the tenants listed in the platform setting `broadcasts.excluded_tenants` (comma separated slugs or
names, edited on the platform settings page). The setting is seeded with `codevertex-it-solutions`.
The review (API) and the sending (worker) read the setting through the same
`broadcasts.ExcludedTenantsSetting`. Until 23 Dec 2026 only the API read it, so a tenant left out
on the settings page still showed as left out in the review but was sent to by the worker.

## Platform broadcasts: where each business's message goes

A platform broadcast sends one message per business on each channel, to the first valid address in
the order auth-api gives (`GET /api/v1/s2s/tenants/reach?purpose=broadcast`); the rest are backups.

- **Who counts as the owner.** The business's owners come first, then its other admins. A tenant
  `superuser` is the owner (the founder's role, which no tenant admin can hand out) unless the
  person is platform staff, meaning a platform owner by their `codevertex` membership. Platform
  staff on a tenant never receive its messages. Before 23 Dec 2026 every superuser was left out,
  so The Nook's owner received nothing.
- **Emails.** Only verified addresses of the owners and admins, then the tenant's and the main
  outlet's contact email when it is a verified address of an account.
- **Phones (WhatsApp, SMS).** In order: the owners' and admins' proven numbers; the tenant's
  contact phone (the column, then `whatsapp_number`, `contact_phone` and `phone` in the tenant's
  metadata); the main outlet's phone; the owners' and admins' numbers that were never proven
  (unverified phones, the profile phone). When auth-api has no number at all, the review and the
  worker both ask MarketFlow for the business WhatsApp number on the tenant's profile
  (`GET /api/v1/internal/tenants/whatsapp-numbers?tenant_ids=`, one call per page, 4 s a call and
  6 s in all, through the shared service client's breaker). If MarketFlow does not answer, those
  businesses get email only for that page and a warning is logged.
- **The greeting.** A business number (the tenant's, the main outlet's or MarketFlow's) has no
  person behind it, so the WhatsApp or SMS greeting uses the name the business's email greets,
  which is the owner when the owner has an email. On Christmas 2026 The Nook's owner got
  "Dear Taka" by email and "The Nook Busia BnB team" on WhatsApp; since 24 Dec both use Taka.
- **The review.** A channel a person does not get says why: "no number on file", "no email on
  file", "sent on WhatsApp instead", or "number already used for another recipient". Before 23 Dec
  2026 it showed a bare "Not used", which read like a fault for owners whose number was on file in
  MarketFlow only.
- **Consent.** Business owners have no per-channel consent in this audience (they accepted the
  platform terms). Customer audiences use MarketFlow's consent flags.
